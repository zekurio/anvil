package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/zekurio/anvil/pkg/config"
	"github.com/zekurio/anvil/pkg/domain"
	"github.com/zekurio/anvil/pkg/sidecar"
)

type scanSourceGroup struct {
	kind        domain.SourceKind
	path        string
	fingerprint domain.FileFingerprint
	entries     map[string]ScanEntry
	persist     bool
}

// rowQuerier is satisfied by both *sql.DB and *sql.Tx.
type rowQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// rowsQuerier is satisfied by both *sql.DB and *sql.Tx.
type rowsQuerier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// BeginLibraryScan issues the token a scan of library applies with. library
// is the snapshot the scan is planned from; a snapshot of a row that has been
// deleted since, also one replaced by a new library of the same name, is
// refused with ErrNotFound.
func (s *SQLiteStore) BeginLibraryScan(ctx context.Context, library config.LibraryConfig) (ScanToken, error) {
	libraryName := domain.LibraryName(library.Name)
	if library.ID <= 0 && strings.TrimSpace(library.Name) == "" {
		return ScanToken{}, errors.New("scan library name is required")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ScanToken{}, fmt.Errorf("begin library scan: %w", err)
	}
	defer rollback(tx)
	stored, err := requireLibraryRowTx(ctx, tx, library.ID, libraryName, library.CreatedAt)
	if err != nil {
		return ScanToken{}, fmt.Errorf("begin library scan: %w", err)
	}
	resolvedName := domain.LibraryName(stored.Name)
	token, err := issueScanToken(ctx, tx, resolvedName)
	if err != nil {
		return ScanToken{}, fmt.Errorf("begin library scan: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return ScanToken{}, fmt.Errorf("begin library scan: %w", err)
	}
	return ScanToken{LibraryID: stored.ID, LibraryName: resolvedName, LibraryCreatedAt: stored.CreatedAt, Sequence: token}, nil
}

// requireLibraryTx refuses to record anything for a library that is not in
// the store, and returns the row otherwise. A scan or requeue can be in
// flight, working from a snapshot of the libraries, at the moment its library
// is deleted; without this check it would write sources and jobs back that
// nothing owns and nothing removes. The same snapshot can carry a priority
// the operator has changed since, which is why a new job takes the priority
// of the row read here, never the caller's.
func requireLibraryTx(ctx context.Context, tx *sql.Tx, libraryID int64, libraryName domain.LibraryName) (Library, error) {
	var (
		library Library
		err     error
	)
	if libraryID > 0 {
		library, err = getLibraryByID(ctx, tx, libraryID)
	} else {
		library, err = getLibrary(ctx, tx, string(libraryName))
	}
	if errors.Is(err, ErrNotFound) {
		return Library{}, fmt.Errorf("library %q: %w", libraryName, ErrNotFound)
	}
	if err != nil {
		return Library{}, fmt.Errorf("look up library %q: %w", libraryName, err)
	}
	return library, nil
}

// requireLibraryRowTx is requireLibraryTx for work planned from one row: a
// library created again under the same name since is a different library,
// planned with other folders and rules, and is reported as not found.
func requireLibraryRowTx(ctx context.Context, tx *sql.Tx, libraryID int64, libraryName domain.LibraryName, createdAt time.Time) (Library, error) {
	library, err := requireLibraryTx(ctx, tx, libraryID, libraryName)
	if err != nil {
		return Library{}, err
	}
	if !library.CreatedAt.Equal(createdAt) {
		return Library{}, fmt.Errorf("library %q was deleted and created again: %w", libraryName, ErrNotFound)
	}
	return library, nil
}

// issueScanToken hands out the next scan sequence for a library. A scan only
// applies to sources no newer token has already applied to.
func issueScanToken(ctx context.Context, q rowQuerier, libraryName domain.LibraryName) (int64, error) {
	var token int64
	err := q.QueryRowContext(ctx, `
INSERT INTO library_scans (library_name, next_token)
VALUES (?, 1)
ON CONFLICT(library_name) DO UPDATE SET next_token = next_token + 1
RETURNING next_token
`, string(libraryName)).Scan(&token)
	return token, err
}

func recordSourceScanTx(ctx context.Context, tx *sql.Tx, libraryName domain.LibraryName, relativePath string, token int64) error {
	_, err := tx.ExecContext(ctx, `
INSERT INTO source_scans VALUES (?, ?, ?)
ON CONFLICT(library_name, relative_path) DO UPDATE SET applied_token = excluded.applied_token
`, string(libraryName), relativePath, token)
	return err
}

func (s *SQLiteStore) ApplyLibraryScan(ctx context.Context, token ScanToken, input ApplyScanInput) (ApplyScanResult, error) {
	if token.Sequence <= 0 {
		return ApplyScanResult{}, errors.New("scan token is required")
	}
	if strings.TrimSpace(string(input.LibraryName)) == "" {
		return ApplyScanResult{}, errors.New("scan library name is required")
	}
	if token.LibraryName != input.LibraryName {
		return ApplyScanResult{}, fmt.Errorf("scan token belongs to library %q, not %q", token.LibraryName, input.LibraryName)
	}
	groups, err := groupScanEntries(input.Entries)
	if err != nil {
		return ApplyScanResult{}, err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ApplyScanResult{}, fmt.Errorf("begin scan application: %w", err)
	}
	defer rollback(tx)

	library, err := requireLibraryTx(ctx, tx, token.LibraryID, input.LibraryName)
	if err != nil {
		if token.LibraryID > 0 && errors.Is(err, ErrNotFound) {
			// The library row this scan was planned from was deleted. If a new
			// library now holds the same name, treat the scan as superseded
			// rather than failing as missing.
			if _, nameErr := getLibrary(ctx, tx, string(input.LibraryName)); nameErr == nil {
				return ApplyScanResult{}, nil
			} else if !errors.Is(nameErr, ErrNotFound) {
				return ApplyScanResult{}, fmt.Errorf("apply library scan: %w", nameErr)
			}
		}
		return ApplyScanResult{}, fmt.Errorf("apply library scan: %w", err)
	}
	// A library created again under the same name has its own sequence,
	// which may already have reached this token's number. The scan was
	// planned with the old library's folders and rules, so it is superseded
	// like one a newer scan overtook. A library disabled while this scan ran
	// also drops the scan so no work sneaks into the queue.
	if !library.CreatedAt.Equal(token.LibraryCreatedAt) || library.Disabled {
		return ApplyScanResult{}, nil
	}
	// Follow a rename that committed while the scan was walking disk.
	token.LibraryName = domain.LibraryName(library.Name)
	input.LibraryName = token.LibraryName
	superseded, err := scanSupersededTx(ctx, tx, token)
	if err != nil {
		return ApplyScanResult{}, err
	}
	if superseded {
		if err := tx.Commit(); err != nil {
			return ApplyScanResult{}, fmt.Errorf("commit superseded scan: %w", err)
		}
		return ApplyScanResult{}, nil
	}

	snapshot, err := readScanSnapshot(ctx, tx, input)
	if err != nil {
		return ApplyScanResult{}, err
	}
	app := &scanApplication{
		tx:       tx,
		input:    input,
		priority: library.Priority,
		token:    token,
		now:      defaultNow(input.CompletedAt),
		snapshot: snapshot,
		result:   ApplyScanResult{Applied: true},
	}
	if err := app.apply(ctx, groups); err != nil {
		return ApplyScanResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return ApplyScanResult{}, fmt.Errorf("commit library scan: %w", err)
	}
	if app.result.EnqueuedJobs > 0 {
		s.notifyWork()
	}
	return app.result, nil
}

// scanSupersededTx reports whether a newer scan of the library already
// applied, in which case this one is dropped without error.
func scanSupersededTx(ctx context.Context, tx *sql.Tx, token ScanToken) (bool, error) {
	var issued, applied int64
	err := tx.QueryRowContext(ctx, `
SELECT next_token, applied_token FROM library_scans WHERE library_name = ?
`, string(token.LibraryName)).Scan(&issued, &applied)
	if errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("apply library scan: %w", ErrNotFound)
	}
	if err != nil {
		return false, fmt.Errorf("read library scan token: %w", err)
	}
	if token.Sequence > issued {
		return false, fmt.Errorf("scan token %d was not issued for library %q", token.Sequence, token.LibraryName)
	}
	return token.Sequence <= applied, nil
}

// scanApplication reconciles one scan's observations with the current
// occurrences inside a single transaction.
type scanApplication struct {
	tx    *sql.Tx
	input ApplyScanInput
	// priority is the library's as stored when the scan applies, not the
	// one the scan was planned with.
	priority int
	token    ScanToken
	now      time.Time
	snapshot scanSnapshot
	result   ApplyScanResult

	touchedSources []int64
	touchedAssets  []int64
}

// eligible reports whether this scan may change a source path. A scoped scan
// with a newer token already owns it.
func (a *scanApplication) eligible(path string) bool {
	return a.snapshot.tokens[path] < a.token.Sequence
}

func (a *scanApplication) apply(ctx context.Context, groups map[string]*scanSourceGroup) error {
	for path := range groups {
		if a.input.SourcePaths != nil && !a.snapshot.scope[path] {
			return fmt.Errorf("scan entry %q is outside source paths", path)
		}
		if !a.eligible(path) {
			delete(groups, path)
		}
	}
	for _, path := range slices.Sorted(maps.Keys(groups)) {
		if err := a.applySource(ctx, groups[path]); err != nil {
			return err
		}
	}
	for path, source := range a.snapshot.sources {
		if _, seen := groups[path]; !seen && a.eligible(path) {
			if err := a.retireSource(ctx, source.ID); err != nil {
				return err
			}
		}
	}
	if err := touchScanRows(ctx, a.tx, "media_sources", a.touchedSources, a.now); err != nil {
		return err
	}
	if err := touchScanRows(ctx, a.tx, "media_assets", a.touchedAssets, a.now); err != nil {
		return err
	}
	return a.recordTokens(ctx)
}

func (a *scanApplication) applySource(ctx context.Context, group *scanSourceGroup) error {
	if err := a.skipDeniedJobs(ctx, group); err != nil {
		return err
	}
	if !group.persist {
		return nil
	}
	a.result.Sources++
	// A new or changed file is queued even at a path the library has seen
	// before. Whether it is anvil's own output is the worker's to decide,
	// from the file itself (worker.alreadyProcessed); anvil's own replace in
	// place is not a change, because completing it records the new
	// fingerprint (CompleteJobOccurrence).
	source, found := a.snapshot.sources[group.path]
	replaced := found && (source.Kind != group.kind || source.Kind == domain.SourceKindFile && !fingerprintsEqual(source.Fingerprint, group.fingerprint))
	if replaced {
		if err := a.retireSource(ctx, source.ID); err != nil {
			return err
		}
		found = false
	}
	switch {
	case !found:
		var err error
		source, err = insertSourceOccurrenceTx(ctx, a.tx, domain.MediaSource{
			LibraryName:  a.input.LibraryName,
			Kind:         group.kind,
			RelativePath: group.path,
			Status:       domain.MediaSourceActive,
			Fingerprint:  group.fingerprint,
			FirstSeenAt:  a.now,
			LastSeenAt:   a.now,
		})
		if err != nil {
			return err
		}
	case !fingerprintsEqual(source.Fingerprint, group.fingerprint):
		if _, err := a.tx.ExecContext(ctx, `
UPDATE media_sources
SET kind = ?, size_bytes = ?, mod_time = ?, hash_algorithm = ?, hash_value = ?,
	last_seen_at = ?, updated_at = ?
WHERE id = ?
`, string(group.kind), group.fingerprint.SizeBytes, encodeTimePtr(group.fingerprint.ModTime),
			group.fingerprint.HashAlgorithm, group.fingerprint.HashValue, encodeTime(a.now), encodeTime(a.now), int64(source.ID)); err != nil {
			return fmt.Errorf("refresh source occurrence: %w", err)
		}
	}
	a.touchedSources = append(a.touchedSources, int64(source.ID))

	assets := a.snapshot.assets[source.ID]
	activeAssets := 0
	for _, path := range slices.Sorted(maps.Keys(group.entries)) {
		entry := group.entries[path]
		if !entry.Persist {
			continue
		}
		active, err := a.applyAsset(ctx, source.ID, assets, path, entry)
		if err != nil {
			return err
		}
		if active {
			activeAssets++
		}
	}
	for path, asset := range assets {
		entry, seen := group.entries[path]
		switch {
		case !seen:
			if err := a.retireAsset(ctx, asset.ID); err != nil {
				return err
			}
		case !entry.Persist && asset.Status == domain.MediaAssetActive:
			// Observed but not persisted this scan: it keeps its previous status.
			activeAssets++
		}
	}

	status := domain.MediaSourceProcessed
	if activeAssets > 0 {
		status = domain.MediaSourceActive
	}
	if source.Status != status {
		if _, err := a.tx.ExecContext(ctx, `UPDATE media_sources SET status = ?, updated_at = ? WHERE id = ?`, string(status), encodeTime(a.now), int64(source.ID)); err != nil {
			return err
		}
	}
	return nil
}

// retireSource retires a source occurrence and keeps the waiting jobs that
// skipped for the caller to reclaim (ApplyScanResult.RetiredJobs).
func (a *scanApplication) retireSource(ctx context.Context, id domain.MediaSourceID) error {
	skipped, err := retireSourceTx(ctx, a.tx, id, a.now)
	a.result.RetiredJobs = append(a.result.RetiredJobs, skipped...)
	return err
}

// retireAsset is retireSource for one asset occurrence.
func (a *scanApplication) retireAsset(ctx context.Context, id domain.MediaAssetID) error {
	skipped, err := retireAssetTx(ctx, a.tx, id, a.now)
	a.result.RetiredJobs = append(a.result.RetiredJobs, skipped...)
	return err
}

// skipDeniedJobs takes files the rules now deny off the queue. A rule change
// only reaches files the library already tracks through here: a denied file
// is not persisted, so without this its job, queued while the rules still
// allowed it, would be leased and its file replaced after the operator said
// to leave it alone.
//
// Every job of the file that only waits is skipped: pending or retrying,
// whatever its attempt count, so also one waiting to retry or one stale-lease
// recovery put back. Two kinds are left alone. A job a worker holds is the
// worker's to finish or fail. A job with an unresolved publish journal has
// already started to replace the file, and only its next attempt can finish
// or undo that safely; stopping it would strand the destination and backup
// the journal names. A skipped job that ran an attempt may have left a part
// file, which is why the ids go back to the caller.
//
// The occurrence itself stays as it is, so the file keeps its place in the
// listing with the rule as the reason, and requeueAllowedJob puts the job
// back once the rules allow the file again.
func (a *scanApplication) skipDeniedJobs(ctx context.Context, group *scanSourceGroup) error {
	source, tracked := a.snapshot.sources[group.path]
	if !tracked {
		return nil
	}
	for _, path := range slices.Sorted(maps.Keys(group.entries)) {
		entry := group.entries[path]
		asset, tracked := a.snapshot.assets[source.ID][path]
		if entry.DeniedReason == "" || !tracked {
			continue
		}
		rows, err := a.tx.QueryContext(ctx, `
UPDATE jobs
SET state = ?, lease_owner = '', lease_deadline = NULL, heartbeat_at = NULL,
	last_error = ?, updated_at = ?, completed_at = COALESCE(completed_at, ?)
WHERE id IN (
	SELECT j.id FROM jobs j WHERE j.asset_id = ? AND j.state IN (?, ?) AND `+noUnresolvedPublishCondition+`
)
RETURNING id
`, string(domain.JobStateSkipped), entry.DeniedReason, encodeTime(a.now), encodeTime(a.now),
			int64(asset.ID), string(domain.JobStatePending), string(domain.JobStateRetrying), committedPublishStage())
		if err != nil {
			return fmt.Errorf("skip jobs of denied file %q: %w", path, err)
		}
		for rows.Next() {
			var id domain.JobID
			if err := rows.Scan(&id); err != nil {
				return errors.Join(fmt.Errorf("skip jobs of denied file %q: %w", path, err), rows.Close())
			}
			a.result.DeniedJobs = append(a.result.DeniedJobs, id)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return fmt.Errorf("skip jobs of denied file %q: %w", path, err)
		}
	}
	return nil
}

// requeueAllowedJob is the reverse of skipDeniedJobs: the rules allow a file
// again whose job they took off the queue, so the job waits in the queue
// again. Without it a rule that was too strict would have to be undone file
// by file, by retrying each job by hand.
//
// It reaches only what skipDeniedJobs left behind: a skipped job whose reason
// is a rule's. A job the flow skipped, one that was canceled, and one whose
// file was already processed all have another state or reason, and stay as
// they are.
func (a *scanApplication) requeueAllowedJob(ctx context.Context, assetID domain.MediaAssetID) (bool, error) {
	var id int64
	var reason string
	err := a.tx.QueryRowContext(ctx, `
SELECT id, last_error FROM jobs WHERE asset_id = ? AND state = ?
`, int64(assetID), string(domain.JobStateSkipped)).Scan(&id, &reason)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("find job of allowed file: %w", err)
	}
	if !config.DeniedByRules(reason) {
		return false, nil
	}
	if _, err := a.tx.ExecContext(ctx, `
UPDATE jobs
SET state = ?, lease_owner = '', lease_deadline = NULL, heartbeat_at = NULL,
	last_error = '', updated_at = ?, completed_at = NULL
WHERE id = ?
`, string(domain.JobStatePending), encodeTime(a.now), id); err != nil {
		return false, fmt.Errorf("requeue job of allowed file: %w", err)
	}
	a.result.EnqueuedJobs++
	return true, nil
}

// applyAsset records one persisted asset observation and reports whether the
// asset is still active afterwards.
func (a *scanApplication) applyAsset(ctx context.Context, sourceID domain.MediaSourceID, assets map[string]domain.MediaAsset, path string, entry ScanEntry) (bool, error) {
	a.result.Assets++
	role := defaultAssetRole(entry.AssetRole)
	asset, found := assets[path]
	if found && !fingerprintsEqual(asset.Fingerprint, entry.AssetFingerprint) {
		if err := a.retireAsset(ctx, asset.ID); err != nil {
			return false, err
		}
		found = false
	}
	if found && entry.SubtitleFilesObserved && entry.SubtitleFiles != asset.SubtitleFiles {
		again, err := a.subtitleFilesChanged(ctx, asset, entry)
		if err != nil {
			return false, err
		}
		if again {
			if err := a.retireAsset(ctx, asset.ID); err != nil {
				return false, err
			}
			found = false
		}
	}
	switch {
	case !found:
		var err error
		asset, err = insertAssetOccurrenceTx(ctx, a.tx, domain.MediaAsset{
			SourceID:      sourceID,
			RelativePath:  path,
			Role:          role,
			Status:        domain.MediaAssetActive,
			Fingerprint:   entry.AssetFingerprint,
			SubtitleFiles: entry.SubtitleFiles,
			FirstSeenAt:   a.now,
			LastSeenAt:    a.now,
		})
		if err != nil {
			return false, err
		}
	case asset.Role != role:
		if _, err := a.tx.ExecContext(ctx, `
UPDATE media_assets
SET role = ?, last_seen_at = ?, updated_at = ?
WHERE id = ?
`, string(role), encodeTime(a.now), encodeTime(a.now), int64(asset.ID)); err != nil {
			return false, fmt.Errorf("refresh asset occurrence: %w", err)
		}
	}
	a.touchedAssets = append(a.touchedAssets, int64(asset.ID))

	if _, queued := a.snapshot.jobs[asset.ID]; found && entry.Enqueue && asset.Status == domain.MediaAssetProcessed && !queued {
		// Before version 10 a scan recorded a file at a path the library had
		// seen before as processed, without a job, whatever the file was.
		// Queued now, it gets the worker's check once: a file anvil produced
		// is skipped with a reason that says so, and anything else is
		// processed, as a download that replaced a file under the same name
		// should have been.
		if _, err := a.tx.ExecContext(ctx, `UPDATE media_assets SET status = ?, updated_at = ? WHERE id = ?`,
			string(domain.MediaAssetActive), encodeTime(a.now), int64(asset.ID)); err != nil {
			return false, fmt.Errorf("activate asset occurrence recorded without a job: %w", err)
		}
		asset.Status = domain.MediaAssetActive
	}
	active := asset.Status == domain.MediaAssetActive
	if !entry.Enqueue || !active {
		return active, nil
	}
	if found {
		// A known path is not queued a second time, but a job the rules took
		// off the queue goes back on it.
		requeued, err := a.requeueAllowedJob(ctx, asset.ID)
		if err != nil || requeued {
			return active, err
		}
	}
	if err := a.enqueue(ctx, sourceID, asset.ID); err != nil {
		return false, err
	}
	return active, nil
}

// subtitleFilesChanged deals with a scan that found other subtitle files
// beside an unchanged video than its occurrence accounts for, and reports
// whether the video is to be queued again as a new occurrence.
//
// That is the case when a file arrived or changed and the occurrence's job is
// done: a completed job did not embed the file, and a skipped one may have
// been skipped for the lack of one. Everything else is settled without a new
// job:
//
//   - A job a worker holds, or one with an unresolved publish journal, is
//     left alone, and so is what the occurrence records. Retiring the
//     occurrence would throw away an encode that is under way. The job
//     records what it saw when it completes, and the scan after that finds
//     the file it missed.
//   - A job that waits reads the files when it runs, so the occurrence just
//     takes the new set.
//   - A failed or canceled job stays as it is. A subtitle file is no reason
//     to run a failed encode again, and a requeue embeds the file.
//   - Files that only went away leave nothing to do.
//   - A video the scan may not queue, such as one a rule denies, keeps what
//     its occurrence records, so the file still counts as new once the scan
//     may queue the video.
func (a *scanApplication) subtitleFilesChanged(ctx context.Context, asset domain.MediaAsset, entry ScanEntry) (bool, error) {
	job, queued := a.snapshot.jobs[asset.ID]
	done := !queued
	switch {
	case queued && job.unresolvedPublish:
		return false, nil
	case queued:
		switch job.state {
		case domain.JobStateLeased, domain.JobStateRunning, domain.JobStateValidating, domain.JobStateReplacing:
			return false, nil
		case domain.JobStateComplete, domain.JobStateSkipped:
			done = true
		}
	}
	if done && sidecar.Added(asset.SubtitleFiles, entry.SubtitleFiles) {
		return entry.Enqueue, nil
	}
	if _, err := a.tx.ExecContext(ctx, `UPDATE media_assets SET subtitle_files = ?, updated_at = ? WHERE id = ?`,
		entry.SubtitleFiles, encodeTime(a.now), int64(asset.ID)); err != nil {
		return false, fmt.Errorf("record subtitle files of asset occurrence: %w", err)
	}
	return false, nil
}

func (a *scanApplication) enqueue(ctx context.Context, sourceID domain.MediaSourceID, assetID domain.MediaAssetID) error {
	if _, queued := a.snapshot.jobs[assetID]; queued {
		a.result.ExistingJobs++
		return nil
	}
	_, inserted, err := enqueueJobTx(ctx, a.tx, EnqueueJobInput{
		SourceID: sourceID, AssetID: assetID, LibraryName: a.input.LibraryName,
		Priority: a.priority, Now: a.now,
	})
	if err != nil {
		return err
	}
	if inserted {
		a.result.EnqueuedJobs++
	} else {
		a.result.ExistingJobs++
	}
	return nil
}

// recordTokens marks what this scan applied to. A scoped scan stamps each
// source it owned; a full scan advances the library and drops the per-source
// stamps it supersedes.
func (a *scanApplication) recordTokens(ctx context.Context) error {
	library := a.input.LibraryName
	if a.input.SourcePaths != nil {
		for path := range a.snapshot.scope {
			if !a.eligible(path) {
				continue
			}
			if err := recordSourceScanTx(ctx, a.tx, library, path, a.token.Sequence); err != nil {
				return err
			}
		}
		return nil
	}
	if _, err := a.tx.ExecContext(ctx, `DELETE FROM source_scans WHERE library_name = ? AND applied_token <= ?`, string(library), a.token.Sequence); err != nil {
		return err
	}
	if _, err := a.tx.ExecContext(ctx, `
UPDATE library_scans SET applied_token = ?, applied_at = ? WHERE library_name = ?
`, a.token.Sequence, encodeTime(a.now), string(library)); err != nil {
		return fmt.Errorf("record applied library scan: %w", err)
	}
	return nil
}

func groupScanEntries(entries []ScanEntry) (map[string]*scanSourceGroup, error) {
	groups := make(map[string]*scanSourceGroup)
	for _, entry := range entries {
		if strings.TrimSpace(entry.SourceRelativePath) == "" || strings.TrimSpace(entry.AssetRelativePath) == "" {
			return nil, errors.New("scan entry requires source and asset paths")
		}
		if entry.SourceKind != domain.SourceKindFile && entry.SourceKind != domain.SourceKindPackage {
			return nil, fmt.Errorf("scan entry has invalid source kind %q", entry.SourceKind)
		}
		group, ok := groups[entry.SourceRelativePath]
		if !ok {
			group = &scanSourceGroup{kind: entry.SourceKind, path: entry.SourceRelativePath, entries: make(map[string]ScanEntry)}
			groups[entry.SourceRelativePath] = group
		}
		if group.kind != entry.SourceKind {
			return nil, fmt.Errorf("scan source %q has conflicting kinds", entry.SourceRelativePath)
		}
		if _, duplicate := group.entries[entry.AssetRelativePath]; duplicate {
			return nil, fmt.Errorf("scan source %q has duplicate asset %q", entry.SourceRelativePath, entry.AssetRelativePath)
		}
		group.entries[entry.AssetRelativePath] = entry
		if entry.Persist {
			group.persist = true
			group.fingerprint = entry.SourceFingerprint
		}
	}
	return groups, nil
}

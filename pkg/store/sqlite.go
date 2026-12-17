package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/zekurio/anvil/pkg/domain"
	_ "modernc.org/sqlite"
)

var (
	ErrNotFound           = errors.New("store: not found")
	ErrIncompatibleSchema = errors.New("store: incompatible database schema; reset the database before starting Anvil")
	// ErrNotMigrated is what a read-only open answers for a store that an
	// older anvil wrote and the daemon has not upgraded yet. Nothing is wrong
	// with such a store: the next daemon start migrates it.
	ErrNotMigrated = errors.New("store: the store has not been migrated yet")
	// ErrJobCanceled reports that a job row is already terminally canceled, so
	// the requested work must not start. It is authoritative even before the
	// worker's own context observes the cancellation.
	ErrJobCanceled = errors.New("store: job is canceled")
	// ErrActiveWork reports an operation refused because its target still has
	// active work. It is a caller-visible refusal an operator can act on, not a
	// daemon failure, so callers can classify it instead of matching text.
	ErrActiveWork = errors.New("store: active work exists for the target")
)

// CancelSkipReason explains why a requested job was not canceled. It is stable
// and machine-readable so operators and clients can act on it.
type CancelSkipReason string

const (
	CancelSkipAlreadyTerminal CancelSkipReason = "already_terminal"
	CancelSkipPublishInFlight CancelSkipReason = "publish_in_progress"
	CancelSkipStateChanged    CancelSkipReason = "state_changed"
	CancelSkipMissing         CancelSkipReason = "not_found"
)

type CancelJobsInput struct {
	IDs []domain.JobID
	// States, when set, re-checks the selector's state filter inside the cancel
	// transaction so a job that changed state after it was listed is reported
	// instead of canceled.
	States []domain.JobState
	Reason string
	Now    time.Time
}

// CancelJobResult reports one requested cancellation. Canceled is false when
// the job could not be canceled, which keeps cancellation idempotent; SkipReason
// then says why.
type CancelJobResult struct {
	JobID         domain.JobID
	Slug          string
	LibraryName   domain.LibraryName
	PreviousState domain.JobState
	State         domain.JobState
	Canceled      bool
	SkipReason    CancelSkipReason
}

type SQLiteStore struct {
	db            *sql.DB
	workAvailable chan struct{}
}

type EnqueueJobInput struct {
	SourceID    domain.MediaSourceID
	AssetID     domain.MediaAssetID
	LibraryName domain.LibraryName
	Priority    int
	// Forced marks a job an operator asked for (domain.Job.Forced).
	Forced bool
	Now    time.Time
}

// ScanToken is what BeginLibraryScan hands out: the library row the scan was
// planned against and the scan's place in that row's sequence.
type ScanToken struct {
	LibraryID   int64
	LibraryName domain.LibraryName
	// LibraryCreatedAt is the identity of the row (see
	// config.LibraryConfig.CreatedAt). Together with LibraryID it tells a scan
	// of an old library apart from one of a library recreated later.
	LibraryCreatedAt time.Time
	Sequence         int64
}

type ScanEntry struct {
	SourceKind         domain.SourceKind
	SourceRelativePath string
	SourceFingerprint  domain.FileFingerprint
	AssetRelativePath  string
	AssetRole          domain.MediaAssetRole
	AssetFingerprint   domain.FileFingerprint
	Persist            bool
	Enqueue            bool
	// DeniedReason is set when the library's rules keep the file out, and
	// says which rule did. Such an entry is not persisted; if the file is
	// already tracked, its jobs that only wait are skipped with this reason
	// (see scanApplication.skipDeniedJobs).
	DeniedReason string
	// SubtitleFilesObserved says the scan looked for subtitle files beside
	// the asset, which it does for a library whose flow embeds them, and
	// SubtitleFiles is what it found (sidecar.Digest). A file the asset's
	// occurrence does not account for queues the asset again; see
	// scanApplication.subtitleFilesChanged. An entry that did not look leaves
	// what the occurrence records as it is.
	SubtitleFilesObserved bool
	SubtitleFiles         string
}

type ApplyScanInput struct {
	// SourcePaths limits replacement to these exact paths. Nil selects the full library.
	SourcePaths []string
	LibraryName domain.LibraryName
	Entries     []ScanEntry
	CompletedAt time.Time
}

type ApplyScanResult struct {
	Applied bool
	Sources int
	Assets  int
	// EnqueuedJobs counts new jobs and jobs put back on the queue because
	// the rules allow their files again.
	EnqueuedJobs int
	ExistingJobs int
	// DeniedJobs lists the waiting jobs this scan skipped because the rules
	// now deny their files. A job that already ran an attempt can have left
	// a part file, and no attempt will reclaim it now, so the caller has to
	// (controlapi.Service.ReclaimEndedJobs).
	DeniedJobs []domain.JobID
	// RetiredJobs lists the waiting jobs this scan skipped because their
	// file is gone or changed. Like a denied job, one that already ran an
	// attempt can have left a part file for the caller to reclaim. A job
	// that owns an unresolved publish journal is never among them: it keeps
	// waiting for its recovery.
	RetiredJobs []domain.JobID
}

type ForceOccurrenceInput struct {
	LibraryID   int64
	LibraryName domain.LibraryName
	// LibraryCreatedAt is the identity of the library row the path was
	// planned against (config.LibraryConfig.CreatedAt). A library deleted and
	// created again since is not that library.
	LibraryCreatedAt   time.Time
	SourceKind         domain.SourceKind
	SourceRelativePath string
	SourceFingerprint  domain.FileFingerprint
	AssetRelativePath  string
	AssetRole          domain.MediaAssetRole
	AssetFingerprint   domain.FileFingerprint
	Now                time.Time
}

type ForceOccurrenceResult struct {
	Source domain.MediaSource
	Asset  domain.MediaAsset
	Job    domain.Job
	// Superseded are the earlier jobs of the path that had ended without a
	// result and were deleted in favor of Job. The caller reclaims what they
	// left on disk.
	Superseded []DeletedJob
}

type CompleteJobOccurrenceInput struct {
	JobID                 domain.JobID
	AttemptID             domain.AttemptID
	InputSizeBytes        int64
	OutputSizeBytes       int64
	SourceMediaRemoved    bool
	FinalInputFingerprint *domain.FileFingerprint
	// SubtitleFiles is the digest (sidecar.Digest) of the subtitle files the
	// job leaves beside its input and accounts for: nil leaves what the
	// occurrence records as it is.
	SubtitleFiles *string
	// VideoResult is what the encode did with the video; empty when the
	// attempt that completed the job did not plan the encode, as one that
	// only finished an interrupted publish.
	VideoResult domain.VideoResult
	CompletedAt time.Time
}

type JobListFilter struct {
	LibraryName domain.LibraryName
	States      []domain.JobState
	// Query keeps jobs whose source or asset path contains it, ignoring
	// ASCII case.
	Query string
	// NewestActivityFirst orders by the last update instead of by creation.
	NewestActivityFirst bool
	Limit               int
	// Offset skips that many jobs of the ordered result; it needs a Limit.
	Offset int
}

type LibraryStatsFilter struct {
	LibraryName domain.LibraryName
}

type LibraryStats struct {
	LibraryName     domain.LibraryName `json:"library_name"`
	Jobs            int64              `json:"jobs"`
	InputSizeBytes  int64              `json:"input_size_bytes"`
	OutputSizeBytes int64              `json:"output_size_bytes"`
	SavedBytes      int64              `json:"saved_bytes"`
	SavedPercent    float64            `json:"saved_percent"`
}

type JobSummary struct {
	Job        domain.Job
	SourceKind domain.SourceKind
	SourcePath string
	AssetPath  string
	AssetRole  domain.MediaAssetRole
}

func Open(ctx context.Context, path string) (*SQLiteStore, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("store path is required")
	}
	if err := ensureParentDir(path); err != nil {
		return nil, err
	}

	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("open sqlite store: %w", err)
	}
	db.SetMaxOpenConns(1)

	store := &SQLiteStore{db: db, workAvailable: make(chan struct{}, 1)}
	if err := db.PingContext(ctx); err != nil {
		return nil, closeDBOnError(db, fmt.Errorf("connect sqlite store: %w", err))
	}
	if err := secureStoreFiles(path); err != nil {
		return nil, closeDBOnError(db, err)
	}
	if err := store.configure(ctx); err != nil {
		return nil, closeDBOnError(db, err)
	}
	if err := secureStoreFiles(path); err != nil {
		return nil, closeDBOnError(db, err)
	}
	if err := store.migrate(ctx); err != nil {
		return nil, closeDBOnError(db, err)
	}
	if err := store.seedDefaultFlow(ctx); err != nil {
		return nil, closeDBOnError(db, err)
	}
	if err := secureStoreFiles(path); err != nil {
		return nil, closeDBOnError(db, err)
	}

	return store, nil
}

func OpenReadOnly(ctx context.Context, path string) (*SQLiteStore, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("store path is required")
	}
	file, ok, err := storeFile(path)
	if err != nil {
		return nil, err
	}
	// An in-memory database opened read-only is a new, empty one: there is
	// no store to read.
	if !ok {
		return nil, ErrNotFound
	}
	if _, err := os.Stat(file); errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotFound
	} else if err != nil {
		return nil, fmt.Errorf("stat sqlite store %q: %w", file, err)
	}

	db, err := sql.Open("sqlite", readOnlyDSN(path))
	if err != nil {
		return nil, fmt.Errorf("open read-only sqlite store: %w", err)
	}
	db.SetMaxOpenConns(1)

	store := &SQLiteStore{db: db, workAvailable: make(chan struct{}, 1)}
	if err := store.configureReadOnly(ctx); err != nil {
		return nil, closeDBOnError(db, err)
	}
	// A read-only handle cannot migrate, so it accepts any schema version whose
	// readable surface still matches what queries expect. Bump
	// minReadOnlySchemaVersion in the same commit as any migration that changes
	// a table or column this package reads.
	version, exists, err := store.schemaVersion(ctx)
	if err != nil {
		return nil, closeDBOnError(db, err)
	}
	switch {
	case exists && version >= minUpgradableSchemaVersion && version < minReadOnlySchemaVersion:
		// The daemon would upgrade this store in place. Telling the operator
		// to reset it, as ErrIncompatibleSchema does, would cost them their
		// job history for nothing.
		return nil, closeDBOnError(db, fmt.Errorf("%w: %q is at schema version %d and this anvil reads version %d; start anvild once to migrate it, then run the command again", ErrNotMigrated, path, version, currentSchemaVersion))
	case exists && version > currentSchemaVersion:
		return nil, closeDBOnError(db, fmt.Errorf("%w: schema version %d was written by a newer anvil than this one, which reads version %d", ErrIncompatibleSchema, version, currentSchemaVersion))
	case !exists || version < minReadOnlySchemaVersion:
		return nil, closeDBOnError(db, fmt.Errorf("%w: read-only schema version %d is outside the supported range %d-%d", ErrIncompatibleSchema, version, minReadOnlySchemaVersion, currentSchemaVersion))
	}
	if err := store.requireCoreTables(ctx); err != nil {
		return nil, closeDBOnError(db, err)
	}
	return store, nil
}

func (s *SQLiteStore) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

func closeDBOnError(db *sql.DB, cause error) error {
	if closeErr := db.Close(); closeErr != nil {
		return errors.Join(cause, fmt.Errorf("close sqlite store after error: %w", closeErr))
	}
	return cause
}

// WorkAvailable signals that the queue can contain new runnable work.
// Signals are coalesced. Callers must also check the queue at startup.
func (s *SQLiteStore) WorkAvailable() <-chan struct{} { return s.workAvailable }

func (s *SQLiteStore) notifyWork() {
	select {
	case s.workAvailable <- struct{}{}:
	default:
	}
}

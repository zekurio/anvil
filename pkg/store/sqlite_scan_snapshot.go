package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/zekurio/anvil/pkg/domain"
)

type scanSnapshot struct {
	sources map[string]domain.MediaSource
	assets  map[domain.MediaSourceID]map[string]domain.MediaAsset
	// jobs holds the job of every asset occurrence that has one.
	jobs   map[domain.MediaAssetID]occurrenceJob
	tokens map[string]int64
	scope  map[string]bool
}

// occurrenceJob is what a scan needs to know of an occurrence's job.
type occurrenceJob struct {
	state domain.JobState
	// unresolvedPublish says the job owns a publish journal that is not
	// committed.
	unresolvedPublish bool
}

// Read each current occurrence once. Scope stays in one JSON parameter, so
// library size cannot exceed SQLite's bound parameter limit.
func readScanSnapshot(ctx context.Context, tx *sql.Tx, input ApplyScanInput) (scanSnapshot, error) {
	result := scanSnapshot{
		sources: make(map[string]domain.MediaSource), assets: make(map[domain.MediaSourceID]map[string]domain.MediaAsset),
		jobs: make(map[domain.MediaAssetID]occurrenceJob), tokens: make(map[string]int64), scope: make(map[string]bool),
	}
	for _, path := range input.SourcePaths {
		result.scope[path] = true
	}
	predicate := `library_name = ?`
	args := []any{string(input.LibraryName)}
	if input.SourcePaths != nil {
		paths, err := json.Marshal(input.SourcePaths)
		if err != nil {
			return result, fmt.Errorf("encode scan scope: %w", err)
		}
		predicate += ` AND relative_path IN (SELECT value FROM json_each(?))`
		args = append(args, string(paths))
	}

	read := func(query string, args []any, scan func(*sql.Rows) error) (err error) {
		rows, err := tx.QueryContext(ctx, query, args...)
		if err != nil {
			return err
		}
		defer closeRows(rows, &err, "close scan snapshot")
		for rows.Next() {
			if err := scan(rows); err != nil {
				return err
			}
		}
		return rows.Err()
	}
	if err := read(`SELECT `+mediaSourceColumns+` FROM media_sources WHERE is_current = 1 AND `+predicate, args, func(rows *sql.Rows) error {
		source, err := scanMediaSource(rows)
		if err == nil {
			result.sources[source.RelativePath] = source
		}
		return err
	}); err != nil {
		return result, fmt.Errorf("read scan sources: %w", err)
	}
	sourceIDs := `SELECT id FROM media_sources WHERE is_current = 1 AND ` + predicate
	if err := read(`SELECT `+mediaAssetColumns+` FROM media_assets WHERE is_current = 1 AND source_id IN (`+sourceIDs+`)`, args, func(rows *sql.Rows) error {
		asset, err := scanMediaAsset(rows)
		if err == nil {
			if result.assets[asset.SourceID] == nil {
				result.assets[asset.SourceID] = make(map[string]domain.MediaAsset)
			}
			result.assets[asset.SourceID][asset.RelativePath] = asset
		}
		return err
	}); err != nil {
		return result, fmt.Errorf("read scan assets: %w", err)
	}
	// An occurrence has at most one job (jobs_target_idx).
	if err := read(`SELECT j.asset_id, j.state, `+unresolvedPublishCondition+`
FROM jobs j WHERE j.asset_id IS NOT NULL AND j.source_id IN (`+sourceIDs+`)`, append([]any{committedPublishStage()}, args...), func(rows *sql.Rows) error {
		var id domain.MediaAssetID
		var job occurrenceJob
		if err := rows.Scan(&id, &job.state, &job.unresolvedPublish); err != nil {
			return err
		}
		result.jobs[id] = job
		return nil
	}); err != nil {
		return result, fmt.Errorf("read scan jobs: %w", err)
	}
	if err := read(`SELECT relative_path, applied_token FROM source_scans WHERE `+predicate, args, func(rows *sql.Rows) error {
		var path string
		var token int64
		if err := rows.Scan(&path, &token); err != nil {
			return err
		}
		result.tokens[path] = token
		return nil
	}); err != nil {
		return result, fmt.Errorf("read source scan tokens: %w", err)
	}
	return result, nil
}

func touchScanRows(ctx context.Context, tx *sql.Tx, table string, ids []int64, now time.Time) error {
	for len(ids) > 0 {
		n := min(len(ids), 500)
		args := []any{encodeTime(now), encodeTime(now)}
		for _, id := range ids[:n] {
			args = append(args, id)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE `+table+` SET last_seen_at = ?, updated_at = ? WHERE id IN (`+placeholders(n)+`)`, args...); err != nil {
			return fmt.Errorf("refresh scan timestamps: %w", err)
		}
		ids = ids[n:]
	}
	return nil
}

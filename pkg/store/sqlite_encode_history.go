package store

import (
	"context"
	"fmt"

	"github.com/zekurio/anvil/pkg/domain"
	"github.com/zekurio/anvil/pkg/mediapath"
)

// maxEncodeHistory bounds how many jobs one RecentEncodes call returns.
const maxEncodeHistory = 200

// RecentEncodes returns the most recently completed jobs of a library that
// encoded a source with the query's video codec and frame size, newest first,
// each with the resolved profile and the named artifact payload of its latest
// succeeded attempt. A job with no succeeded attempt is left out.
//
// The query walks the library's jobs by update time and stops at Limit
// matches, reads the probe columns rather than pipeline_context_json, and
// leaves what the payload and the profile mean to the caller.
func (s *SQLiteStore) RecentEncodes(ctx context.Context, query domain.EncodeHistoryQuery) (entries []domain.EncodeHistoryEntry, err error) {
	limit := min(max(query.Limit, 0), maxEncodeHistory)
	if limit == 0 {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT j.id, ms.kind, ms.relative_path, ifnull(ma.relative_path, ''), a.resolved_profile_json,
	(SELECT e.payload FROM attempt_events e
	 WHERE e.attempt_id = a.id AND e.type = ? AND e.name = ?
	 ORDER BY e.id DESC LIMIT 1)
FROM jobs j
JOIN media_sources ms ON ms.id = j.source_id
LEFT JOIN media_assets ma ON ma.id = j.asset_id
JOIN attempts a ON a.id = (
	SELECT id FROM attempts
	WHERE job_id = j.id AND state = ?
	ORDER BY number DESC LIMIT 1)
WHERE j.library_name = ? AND j.state = ? AND j.video_result = ?
	AND j.probe_video_codec = ? AND j.probe_width = ? AND j.probe_height = ?
ORDER BY j.updated_at DESC, j.id DESC
LIMIT ?
`, string(domain.AttemptEventArtifact), query.Artifact, string(domain.AttemptStateSucceeded),
		string(query.Library), string(domain.JobStateComplete), string(domain.VideoResultEncoded),
		query.VideoCodec, query.Width, query.Height, limit)
	if err != nil {
		return nil, fmt.Errorf("list recent encodes: %w", err)
	}
	defer closeRows(rows, &err, "close recent encodes")
	for rows.Next() {
		var (
			entry      domain.EncodeHistoryEntry
			id         int64
			source     domain.MediaSource
			asset      domain.MediaAsset
			sourceKind string
		)
		if err := rows.Scan(&id, &sourceKind, &source.RelativePath, &asset.RelativePath, &entry.ResolvedProfile, &entry.ArtifactPayload); err != nil {
			return nil, fmt.Errorf("scan recent encode: %w", err)
		}
		source.Kind = domain.SourceKind(sourceKind)
		entry.JobID = domain.JobID(id)
		entry.RelativePath = mediapath.Relative(source, asset)
		entries = append(entries, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate recent encodes: %w", err)
	}
	return entries, nil
}

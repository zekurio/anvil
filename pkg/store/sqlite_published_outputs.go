package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/zekurio/anvil/pkg/domain"
	"github.com/zekurio/anvil/pkg/marker"
	replacepkg "github.com/zekurio/anvil/pkg/replace"
)

// PublishedOutput is one row of the published outputs ledger: a file a job
// published, identified by its content sample.
type PublishedOutput struct {
	JobID       domain.JobID
	LibraryName domain.LibraryName
	// Path is where the job published the file, absolute. The file may have
	// been renamed, moved, or imported elsewhere since.
	Path        string
	Sample      marker.Sample
	PublishedAt time.Time
}

// recordPublishedOutputTx adds what job published to the ledger, from the
// sample its committed publish journal took of the artifact. A job without a
// journal, or with one from before samples were taken, adds nothing. A job
// completes once, so a second row for it is never written.
func recordPublishedOutputTx(ctx context.Context, tx *sql.Tx, job domain.Job, now time.Time) error {
	operation, found, err := getPublishOperation(ctx, tx, job.ID)
	if err != nil {
		return err
	}
	if !found || operation.Stage != replacepkg.PublishStageCommitted || operation.ContentSample == "" {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `
INSERT OR IGNORE INTO published_outputs (job_id, library_name, path, size_bytes, content_sample, published_at)
VALUES (?, ?, ?, ?, ?, ?)
`, int64(job.ID), string(job.LibraryName), operation.DestinationPath, operation.ArtifactIdentity.SizeBytes,
		operation.ContentSample, encodeTime(now)); err != nil {
		return fmt.Errorf("record published output of job %d: %w", job.ID, err)
	}
	return nil
}

// FindPublishedOutput looks a file up in the published outputs ledger by its
// sample. When several jobs published the same content, the latest is
// returned.
func (s *SQLiteStore) FindPublishedOutput(ctx context.Context, sample marker.Sample) (PublishedOutput, bool, error) {
	output := PublishedOutput{Sample: sample}
	var publishedAt string
	err := s.db.QueryRowContext(ctx, `
SELECT job_id, library_name, path, published_at
FROM published_outputs
WHERE size_bytes = ? AND content_sample = ?
ORDER BY job_id DESC
LIMIT 1
`, sample.SizeBytes, sample.Hash).Scan(&output.JobID, &output.LibraryName, &output.Path, &publishedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return PublishedOutput{}, false, nil
	}
	if err != nil {
		return PublishedOutput{}, false, fmt.Errorf("find published output: %w", err)
	}
	output.PublishedAt = parseTime(publishedAt)
	return output, true, nil
}

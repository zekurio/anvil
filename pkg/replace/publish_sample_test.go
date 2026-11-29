package replace

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/zekurio/anvil/pkg/domain"
	"github.com/zekurio/anvil/pkg/marker"
	"github.com/zekurio/anvil/pkg/pipeline"
)

// memoryJournal keeps publish operations in memory.
type memoryJournal map[domain.JobID]PublishOperation

func (j memoryJournal) GetPublishOperation(_ context.Context, id domain.JobID) (PublishOperation, bool, error) {
	op, ok := j[id]
	return op, ok, nil
}

func (j memoryJournal) CreatePublishOperation(_ context.Context, op PublishOperation) error {
	j[op.JobID] = op
	return nil
}

func (j memoryJournal) UpdatePublishOperation(_ context.Context, op PublishOperation, _ PublishStage) error {
	j[op.JobID] = op
	return nil
}

// The journal records the sample of what it publishes, so the completed job
// can enter the file in the published outputs ledger.
func TestReplaceJournalsTheArtifactSample(t *testing.T) {
	dir := t.TempDir()
	input := filepath.Join(dir, "film.mkv")
	artifact := PartPath(input, "job-7")
	if err := os.WriteFile(input, []byte("source"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(artifact, []byte("encoded output"), 0o644); err != nil {
		t.Fatal(err)
	}
	journal := memoryJournal{}
	job := &pipeline.JobContext{Job: domain.Job{ID: 7}, InputPath: input, OutputPath: artifact, DestinationPath: input}
	final, err := Manager{Journal: journal}.Replace(context.Background(), job)
	if err != nil {
		t.Fatal(err)
	}
	published, err := marker.SampleFile(final)
	if err != nil {
		t.Fatal(err)
	}
	op := journal[7]
	if op.Stage != PublishStageCommitted || op.ContentSample != published.Hash || op.ArtifactIdentity.SizeBytes != published.SizeBytes {
		t.Fatalf("journal = %+v, want it committed with the sample %+v of the published file", op, published)
	}
}

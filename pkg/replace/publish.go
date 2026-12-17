package replace

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/zekurio/anvil/pkg/domain"
	"github.com/zekurio/anvil/pkg/marker"
	"github.com/zekurio/anvil/pkg/pipeline"
	"github.com/zekurio/anvil/pkg/sidecar"
)

type PublishStage string

const (
	PublishStagePrepared      PublishStage = "prepared"
	PublishStagePublished     PublishStage = "published"
	PublishStageSourceCleaned PublishStage = "source_cleaned"
	PublishStageCommitted     PublishStage = "committed"
	PublishStageConflict      PublishStage = "conflict"
)

const (
	publishKindReplacement = "replacement"
	publishKindHandoff     = "handoff"
	digestAlgorithmSHA256  = "sha256"
)

var (
	ErrPublishConflict = errors.New("publish destination conflict")
	ErrPublishPending  = errors.New("publish recovery pending")
)

type FileIdentity struct {
	SizeBytes int64  `json:"size_bytes"`
	Device    uint64 `json:"device"`
	Inode     uint64 `json:"inode"`
}

type CleanupEntry struct {
	Path     string       `json:"path"`
	Identity FileIdentity `json:"identity"`
}

// SubtitleFileEntry is a subtitle file the artifact holds as a track, which
// the operation deletes once the artifact is published. Hash is the SHA-256
// of the content the track was made from.
type SubtitleFileEntry struct {
	Path string `json:"path"`
	Hash string `json:"hash"`
}

type PublishOperation struct {
	JobID              domain.JobID   `json:"job_id"`
	Kind               string         `json:"kind"`
	Mode               string         `json:"mode"`
	Stage              PublishStage   `json:"stage"`
	ArtifactPath       string         `json:"artifact_path"`
	ArtifactStagingDir string         `json:"artifact_staging_dir,omitempty"`
	DestinationPath    string         `json:"destination_path"`
	BackupPath         string         `json:"backup_path,omitempty"`
	CleanupSourcePath  string         `json:"cleanup_source_path,omitempty"`
	PruneRoot          string         `json:"prune_root,omitempty"`
	PruneStart         string         `json:"prune_start,omitempty"`
	IgnorableGlobs     []string       `json:"ignorable_globs,omitempty"`
	CleanupEntries     []CleanupEntry `json:"cleanup_entries,omitempty"`
	CleanupDirectories []CleanupEntry `json:"cleanup_directories,omitempty"`
	// CleanupSubtitleFiles are deleted after the source is dealt with and
	// before any directory is pruned. Unlike every other recorded path, one
	// that changed is no conflict: it is left where it is.
	CleanupSubtitleFiles []SubtitleFileEntry `json:"cleanup_subtitle_files,omitempty"`
	ArtifactIdentity     FileIdentity        `json:"artifact_identity"`
	CleanupIdentity      *FileIdentity       `json:"cleanup_identity,omitempty"`
	DigestAlgorithm      string              `json:"digest_algorithm,omitempty"`
	DigestValue          string              `json:"digest_value,omitempty"`
	// ContentSample is the marker.Sample hash of the artifact, taken when
	// the operation is prepared; its size is ArtifactIdentity.SizeBytes.
	// The completed job copies it into the published outputs ledger, which
	// is how anvil recognizes the file wherever it turns up later. It is
	// taken from the artifact rather than the destination because an
	// importer may take a handed-off file before the job completes. A
	// journal written before it existed has none.
	ContentSample       string    `json:"content_sample,omitempty"`
	CleanupArtifact     bool      `json:"cleanup_artifact"`
	CleanupSource       bool      `json:"cleanup_source"`
	CleanupBackup       bool      `json:"cleanup_backup"`
	PruneEmptyDirs      bool      `json:"prune_empty_dirs"`
	SetHandoffModes     bool      `json:"set_handoff_modes"`
	HandoffRoot         string    `json:"handoff_root,omitempty"`
	ConflictDescription string    `json:"conflict_description,omitempty"`
	CreatedAt           time.Time `json:"created_at"`
	UpdatedAt           time.Time `json:"updated_at"`
}

type PublishJournal interface {
	GetPublishOperation(context.Context, domain.JobID) (PublishOperation, bool, error)
	CreatePublishOperation(context.Context, PublishOperation) error
	UpdatePublishOperation(context.Context, PublishOperation, PublishStage) error
}

type PublishBoundary string

const (
	BoundaryPrepared           PublishBoundary = "prepared"
	BoundaryBackupLinked       PublishBoundary = "backup_linked"
	BoundaryOriginalBackedUp   PublishBoundary = "original_backed_up"
	BoundaryDestinationCreated PublishBoundary = "destination_created"
	BoundaryPublished          PublishBoundary = "published"
	BoundaryDestinationMode    PublishBoundary = "destination_mode"
	BoundaryArtifactRemoved    PublishBoundary = "artifact_removed"
	BoundarySourceRemoved      PublishBoundary = "source_removed"
	BoundarySubtitleFiles      PublishBoundary = "subtitle_files_removed"
	BoundaryDirectoriesPruned  PublishBoundary = "directories_pruned"
	BoundaryBackupRemoved      PublishBoundary = "backup_removed"
	BoundarySourceCleaned      PublishBoundary = "source_cleaned"
	BoundaryCommitted          PublishBoundary = "committed"
)

type Manager struct {
	Journal      PublishJournal
	Now          func() time.Time
	Hook         func(PublishBoundary) error
	LinkArtifact func(string, string) error
	DigestFile   func(context.Context, string) (string, error)
}

type ConflictError struct {
	Destination string
	Reason      string
}

func (e *ConflictError) Error() string {
	return fmt.Sprintf("publish conflict at %q: %s", e.Destination, e.Reason)
}

func (e *ConflictError) Is(target error) bool {
	return target == ErrPublishConflict || target == ErrPublishPending
}

type pendingError struct {
	err error
}

func (e *pendingError) Error() string {
	return fmt.Sprintf("publish recovery pending: %v", e.err)
}

func (e *pendingError) Unwrap() error {
	return e.err
}

func (e *pendingError) Is(target error) bool {
	return target == ErrPublishPending
}

func (m Manager) Replace(ctx context.Context, job *pipeline.JobContext) (string, error) {
	op, err := m.replacementOperation(job)
	if err != nil {
		return "", err
	}
	return m.execute(ctx, job, op)
}

func (m Manager) Handoff(ctx context.Context, job *pipeline.JobContext) (string, error) {
	// The journal is authoritative after preparation. In particular, cleanup
	// may already have removed the source or some residue before a retry.
	recovered, err := m.Recover(ctx, job)
	if err != nil {
		return "", err
	}
	if recovered {
		return job.FinalPath, nil
	}
	op, err := m.handoffOperation(job)
	if err != nil {
		return "", err
	}
	return m.execute(ctx, job, op)
}

// Recover resumes a journaled operation before the pipeline touches an input or
// attempt-local staging path that may already have been removed. What the job
// context learns from it, the final path and whether the source media is
// gone, comes from the journaled operation: the library may have been edited
// since the operation was prepared.
func (m Manager) Recover(ctx context.Context, job *pipeline.JobContext) (bool, error) {
	if m.Journal == nil || job == nil || job.Job.ID == 0 {
		return false, nil
	}
	op, ok, err := m.Journal.GetPublishOperation(ctx, job.Job.ID)
	if err != nil {
		return false, fmt.Errorf("load publish operation: %w", err)
	}
	if !ok {
		return false, nil
	}
	finalPath, err := m.resume(ctx, job, op)
	if err != nil {
		return true, err
	}
	job.FinalPath = finalPath
	return true, nil
}

func (m Manager) execute(ctx context.Context, job *pipeline.JobContext, intended PublishOperation) (string, error) {
	if m.Journal == nil {
		return "", errors.New("publish journal is required")
	}
	if intended.JobID == 0 {
		return "", errors.New("publish job ID is required")
	}

	op, ok, err := m.Journal.GetPublishOperation(ctx, intended.JobID)
	if err != nil {
		return "", fmt.Errorf("load publish operation: %w", err)
	}
	if ok {
		if !samePublishIntent(op, intended) {
			return "", &ConflictError{Destination: op.DestinationPath, Reason: "journaled operation does not match the resolved publish plan"}
		}
		return m.resume(ctx, job, op)
	}

	sample, err := marker.SampleFile(intended.ArtifactPath)
	if err != nil {
		return "", fmt.Errorf("sample publish artifact: %w", err)
	}
	intended.ContentSample = sample.Hash
	now := m.now()
	intended.Stage = PublishStagePrepared
	intended.CreatedAt = now
	intended.UpdatedAt = now
	if err := m.Journal.CreatePublishOperation(ctx, intended); err != nil {
		return "", fmt.Errorf("prepare publish operation: %w", err)
	}
	if err := m.boundary(BoundaryPrepared); err != nil {
		return "", pending(err)
	}
	return m.resume(ctx, job, intended)
}

// resume carries an operation from the stage the journal holds to committed
// and records on the job what the operation did.
func (m Manager) resume(ctx context.Context, job *pipeline.JobContext, op PublishOperation) (string, error) {
	if op.Stage == PublishStageConflict {
		return "", &ConflictError{Destination: op.DestinationPath, Reason: op.ConflictDescription}
	}
	if op.Stage == PublishStagePrepared {
		if err := m.publish(ctx, &op); err != nil {
			return "", pendingUnlessConflict(err)
		}
	}
	if op.Stage == PublishStagePublished {
		if err := m.cleanup(ctx, job, &op); err != nil {
			return "", pendingUnlessConflict(err)
		}
	}
	if op.Stage == PublishStageSourceCleaned {
		if err := m.advance(ctx, &op, PublishStageCommitted); err != nil {
			return "", pending(err)
		}
		if err := m.boundary(BoundaryCommitted); err != nil {
			return "", pending(err)
		}
	}
	if op.Stage != PublishStageCommitted {
		return "", pending(fmt.Errorf("unexpected publish stage %q", op.Stage))
	}
	job.SourceMediaRemoved = op.Kind == publishKindHandoff && op.CleanupSource
	return op.DestinationPath, nil
}

func (m Manager) publish(ctx context.Context, op *PublishOperation) error {
	if op.Kind == publishKindReplacement && op.Mode == replacementActionReplace {
		published, err := m.prepareReplacement(ctx, op)
		if err != nil {
			return err
		}
		if published {
			return m.markPublished(ctx, op)
		}
	}
	if op.SetHandoffModes {
		if err := prepareHandoffDestination(op.HandoffRoot, filepath.Dir(op.DestinationPath)); err != nil {
			return err
		}
	}

	if _, err := os.Lstat(op.DestinationPath); err == nil {
		if err := m.adoptDestination(ctx, op, "destination exists with different artifact content"); err != nil {
			return err
		}
		return m.markPublished(ctx, op)
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect publish destination: %w", err)
	}

	if err := verifyRecordedIdentity(op.ArtifactPath, op.ArtifactIdentity); err != nil {
		return m.conflict(ctx, op, fmt.Sprintf("artifact identity changed: %v", err))
	}
	if op.SetHandoffModes {
		// Mode lives on the inode the link will share, so the destination is
		// importable the instant it appears, even if the importer takes it
		// before cleanup can revisit it.
		if err := os.Chmod(op.ArtifactPath, handoffFileMode); err != nil {
			return fmt.Errorf("set handoff artifact mode: %w", err)
		}
	}
	if err := m.publishArtifact(op); err != nil {
		if !errors.Is(err, os.ErrExist) {
			return err
		}
		if err := m.adoptDestination(ctx, op, "destination appeared with different artifact content"); err != nil {
			return err
		}
	}
	if err := m.boundary(BoundaryDestinationCreated); err != nil {
		return err
	}
	return m.markPublished(ctx, op)
}

func (m Manager) markPublished(ctx context.Context, op *PublishOperation) error {
	if err := m.advance(ctx, op, PublishStagePublished); err != nil {
		return err
	}
	return m.boundary(BoundaryPublished)
}

func (m Manager) prepareReplacement(ctx context.Context, op *PublishOperation) (bool, error) {
	targetExists := pathExists(op.DestinationPath)
	backupExists := pathExists(op.BackupPath)

	// On a case-insensitive filesystem Movie.mkv and Movie.MKV are one file:
	// the target that exists is the source itself, which is replaced in place
	// like a target of the same name.
	inPlace := op.DestinationPath == op.CleanupSourcePath || sameFilePath(op.DestinationPath, op.CleanupSourcePath)

	if targetExists && backupExists {
		if inPlace && op.CleanupIdentity != nil {
			targetOriginalErr := verifyRecordedIdentity(op.DestinationPath, *op.CleanupIdentity)
			backupOriginalErr := verifyRecordedIdentity(op.BackupPath, *op.CleanupIdentity)
			if targetOriginalErr == nil && backupOriginalErr == nil {
				if err := removeAndSync(op.CleanupSourcePath); err != nil {
					return false, fmt.Errorf("finish backing up replacement source: %w", err)
				}
				return false, nil
			}
		}
		if err := m.adoptDestination(ctx, op, "replacement target exists with different artifact content"); err != nil {
			return false, err
		}
		return true, nil
	}
	if targetExists && !inPlace {
		return false, m.conflict(ctx, op, "replacement target already exists")
	}
	if backupExists {
		if op.CleanupIdentity == nil {
			return false, errors.New("replacement source identity is missing")
		}
		if err := verifyRecordedIdentity(op.BackupPath, *op.CleanupIdentity); err != nil {
			return false, m.conflict(ctx, op, fmt.Sprintf("replacement backup identity mismatch: %v", err))
		}
		if pathExists(op.CleanupSourcePath) {
			if err := verifyRecordedIdentity(op.CleanupSourcePath, *op.CleanupIdentity); err != nil {
				return false, m.conflict(ctx, op, fmt.Sprintf("replacement source identity changed: %v", err))
			}
			if err := removeAndSync(op.CleanupSourcePath); err != nil {
				return false, fmt.Errorf("finish backing up replacement source: %w", err)
			}
		}
		return false, nil
	}
	if op.CleanupIdentity == nil {
		return false, errors.New("replacement source identity is missing")
	}
	if err := verifyRecordedIdentity(op.CleanupSourcePath, *op.CleanupIdentity); err != nil {
		return false, m.conflict(ctx, op, fmt.Sprintf("replacement source identity changed: %v", err))
	}
	if err := linkAndSync(op.CleanupSourcePath, op.BackupPath); err != nil {
		return false, fmt.Errorf("backup original before replace: %w", err)
	}
	if err := m.boundary(BoundaryBackupLinked); err != nil {
		return false, err
	}
	if err := removeAndSync(op.CleanupSourcePath); err != nil {
		return false, fmt.Errorf("remove original after backup: %w", err)
	}
	if err := m.boundary(BoundaryOriginalBackedUp); err != nil {
		return false, err
	}
	return false, nil
}

func (m Manager) cleanup(ctx context.Context, job *pipeline.JobContext, op *PublishOperation) error {
	if op.SetHandoffModes {
		// The importer may already have taken the published file: a
		// download destination is handed off precisely so that it moves on.
		// That consumes the publication rather than failing it, so a missing
		// destination here must not pin the journal at published forever.
		if err := setHandoffFileMode(op.DestinationPath); err != nil {
			return err
		}
		if err := m.boundary(BoundaryDestinationMode); err != nil {
			return err
		}
	}
	if op.CleanupArtifact && pathExists(op.ArtifactPath) {
		if err := m.removeRecorded(ctx, op, op.ArtifactPath, op.ArtifactIdentity,
			"artifact changed before cleanup", "remove published artifact source", BoundaryArtifactRemoved); err != nil {
			return err
		}
	}
	if op.ArtifactStagingDir != "" {
		if err := os.Remove(op.ArtifactStagingDir); err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ENOTEMPTY) {
			return fmt.Errorf("remove empty artifact staging dir: %w", err)
		}
	}
	if op.CleanupSource && pathExists(op.CleanupSourcePath) {
		if op.CleanupIdentity == nil {
			return errors.New("cleanup source identity is missing")
		}
		if err := m.removeRecorded(ctx, op, op.CleanupSourcePath, *op.CleanupIdentity,
			"cleanup source identity changed", "remove source media after handoff", BoundarySourceRemoved); err != nil {
			return err
		}
	}
	if len(op.CleanupSubtitleFiles) > 0 {
		outcome, err := m.cleanupSubtitleFiles(ctx, op)
		if job != nil {
			job.SubtitleFileCleanup = outcome
		}
		if err != nil {
			return err
		}
		if err := m.boundary(BoundarySubtitleFiles); err != nil {
			return err
		}
	}
	if err := m.cleanupEntries(ctx, op); err != nil {
		return err
	}
	if op.PruneEmptyDirs {
		if err := m.cleanupDirectories(ctx, op); err != nil {
			return err
		}
		if err := m.boundary(BoundaryDirectoriesPruned); err != nil {
			return err
		}
	}
	if op.CleanupBackup && pathExists(op.BackupPath) {
		if op.CleanupIdentity == nil {
			return errors.New("replacement backup identity is missing")
		}
		if err := m.removeRecorded(ctx, op, op.BackupPath, *op.CleanupIdentity,
			"replacement backup identity changed", "remove replacement backup", BoundaryBackupRemoved); err != nil {
			return err
		}
	}
	if err := m.advance(ctx, op, PublishStageSourceCleaned); err != nil {
		return err
	}
	return m.boundary(BoundarySourceCleaned)
}

// adoptDestination accepts a destination that already holds the artifact's
// content, as after a crash between linking and journaling, and keeps the
// digest that proved it. Any other content is a conflict.
func (m Manager) adoptDestination(ctx context.Context, op *PublishOperation, conflictReason string) error {
	matches, digest, err := m.destinationMatches(ctx, *op)
	if err != nil {
		return err
	}
	if !matches {
		return m.conflict(ctx, op, conflictReason)
	}
	if digest != "" {
		op.DigestAlgorithm = digestAlgorithmSHA256
		op.DigestValue = digest
	}
	return nil
}

// removeRecorded deletes a file the journal recorded, but only while it is
// still that file. Anything else at the path is a conflict and stays put.
func (m Manager) removeRecorded(ctx context.Context, op *PublishOperation, path string, identity FileIdentity, conflictReason, removeContext string, boundary PublishBoundary) error {
	if err := verifyRecordedIdentity(path, identity); err != nil {
		return m.conflict(ctx, op, fmt.Sprintf("%s: %v", conflictReason, err))
	}
	if err := removeAndSync(path); err != nil {
		return fmt.Errorf("%s: %w", removeContext, err)
	}
	return m.boundary(boundary)
}

func (m Manager) replacementOperation(job *pipeline.JobContext) (PublishOperation, error) {
	if job == nil {
		return PublishOperation{}, errors.New("replacement job context is required")
	}
	destination := strings.TrimSpace(job.DestinationPath)
	if destination == "" {
		return PublishOperation{}, errors.New("replacement destination is required; the stage step must plan it first")
	}
	plan, err := PlanReplacement(job.InputPath, filepath.Ext(destination))
	if err != nil {
		return PublishOperation{}, err
	}
	identity, err := StatFileIdentity(job.OutputPath)
	if err != nil {
		return PublishOperation{}, fmt.Errorf("identify replacement artifact: %w", err)
	}
	op := PublishOperation{
		JobID:            job.Job.ID,
		Kind:             publishKindReplacement,
		ArtifactPath:     job.OutputPath,
		ArtifactIdentity: identity,
		DestinationPath:  destination,
		CleanupArtifact:  true,
	}
	originalIdentity, err := StatFileIdentity(job.InputPath)
	if err != nil {
		return PublishOperation{}, fmt.Errorf("identify replacement source: %w", err)
	}
	op.Mode = replacementActionReplace
	op.BackupPath = plan.BackupPath
	op.CleanupSourcePath = job.InputPath
	op.CleanupIdentity = &originalIdentity
	op.CleanupBackup = true
	op.CleanupSubtitleFiles = subtitleFileEntries(job)
	return op, nil
}

// subtitleFileEntries lists the subtitle files a publish deletes: the ones
// the job embedded, unless the flow keeps them, and of those only the ones
// the validation found in the artifact as tracks. A file is never deleted
// on the strength of a plan alone.
func subtitleFileEntries(job *pipeline.JobContext) []SubtitleFileEntry {
	if job.Subtitles == nil || job.Validation == nil || job.Profile.Subtitles.Files.KeepFiles {
		return nil
	}
	var entries []SubtitleFileEntry
	for _, file := range job.Subtitles.Files {
		if slices.Contains(job.Validation.EmbeddedSubtitleFiles, marker.SubtitleFileMark(file.Slot, file.Hash)) {
			entries = append(entries, SubtitleFileEntry{Path: file.Path, Hash: file.Hash})
		}
	}
	return entries
}

// cleanupSubtitleFiles deletes the subtitle files the published artifact
// holds as tracks, each only while its content is still what was embedded.
//
// A file that changed, went away, or cannot be deleted stays where it is and
// is no conflict, unlike every other path the journal records. The published
// file is complete without it, and a subtitle manager may rewrite its file
// at any moment. The next scan sees what is left and queues the video again.
func (m Manager) cleanupSubtitleFiles(ctx context.Context, op *PublishOperation) ([]domain.SubtitleFileCleanup, error) {
	outcome := make([]domain.SubtitleFileCleanup, 0, len(op.CleanupSubtitleFiles))
	for _, entry := range op.CleanupSubtitleFiles {
		// The files of a video lie beside it. Any other path is not one this
		// package wrote into the journal.
		if !filepath.IsAbs(entry.Path) || filepath.Dir(filepath.Clean(entry.Path)) != filepath.Dir(filepath.Clean(op.CleanupSourcePath)) {
			return outcome, m.conflict(ctx, op, fmt.Sprintf("subtitle file %q is not beside the source", entry.Path))
		}
		result := domain.SubtitleFileCleanup{Name: filepath.Base(entry.Path)}
		hash, err := sidecar.ContentHash(entry.Path)
		switch {
		case errors.Is(err, os.ErrNotExist):
			result.Reason = "it is no longer there"
		case err != nil:
			result.Reason = fmt.Sprintf("it cannot be read: %v", err)
		case hash != entry.Hash:
			result.Reason = "its content changed after it was embedded"
		default:
			if err := os.Remove(entry.Path); err != nil && !errors.Is(err, os.ErrNotExist) {
				result.Reason = fmt.Sprintf("it cannot be deleted: %v", err)
				break
			}
			if err := syncDir(filepath.Dir(entry.Path)); err != nil {
				return outcome, fmt.Errorf("sync directory after removing subtitle file %q: %w", entry.Path, err)
			}
			result.Deleted = true
		}
		outcome = append(outcome, result)
	}
	return outcome, nil
}

func (m Manager) handoffOperation(job *pipeline.JobContext) (PublishOperation, error) {
	plan, err := PlanHandoff(job)
	if err != nil {
		return PublishOperation{}, err
	}
	identity, err := StatFileIdentity(job.OutputPath)
	if err != nil {
		return PublishOperation{}, fmt.Errorf("identify handoff artifact: %w", err)
	}
	op := PublishOperation{
		JobID:             job.Job.ID,
		Kind:              publishKindHandoff,
		Mode:              plan.Action,
		ArtifactPath:      job.OutputPath,
		DestinationPath:   plan.Destination,
		CleanupSourcePath: plan.SourceMediaPath,
		PruneRoot:         job.Library.Path,
		PruneStart:        plan.PruneStart,
		IgnorableGlobs:    append([]string(nil), job.Library.IgnorableGlobs...),
		ArtifactIdentity:  identity,
		CleanupArtifact:   true,
		CleanupSource:     plan.CleanupSourceMedia,
		PruneEmptyDirs:    plan.CleanupSourceMedia && plan.PruneEmptyDirs,
		SetHandoffModes:   true,
		HandoffRoot:       job.Profile.Publish.Destination,
	}
	if op.CleanupSource {
		sourceIdentity, err := StatFileIdentity(plan.SourceMediaPath)
		if err != nil {
			return PublishOperation{}, fmt.Errorf("identify handoff cleanup source: %w", err)
		}
		op.CleanupIdentity = &sourceIdentity
	}
	if op.CleanupSource {
		// A kept source keeps its subtitle files: whoever still needs the
		// one needs the others.
		op.CleanupSubtitleFiles = subtitleFileEntries(job)
	}
	if op.PruneEmptyDirs {
		// The subtitle files go before the folders are pruned, so they are
		// no residue that would keep the folders.
		embedded := make([]string, 0, len(op.CleanupSubtitleFiles))
		for _, entry := range op.CleanupSubtitleFiles {
			embedded = append(embedded, filepath.Base(entry.Path))
		}
		cleanupPlan, err := PlanResidueCleanup(op.PruneRoot, op.CleanupSourcePath, op.IgnorableGlobs, embedded...)
		if err != nil {
			return PublishOperation{}, fmt.Errorf("plan handoff residue cleanup: %w", err)
		}
		op.PruneRoot = cleanupPlan.Root
		op.PruneStart = cleanupPlan.Start
		if len(cleanupPlan.Blockers) > 0 {
			// A blocker means no package residue, including empty directories,
			// is scheduled for deletion.
			op.PruneEmptyDirs = false
			return op, nil
		}
		op.CleanupEntries = append([]CleanupEntry(nil), cleanupPlan.Entries...)
		op.CleanupDirectories = append([]CleanupEntry(nil), cleanupPlan.Directories...)
	}
	return op, nil
}

func (m Manager) publishArtifact(op *PublishOperation) error {
	if err := os.MkdirAll(filepath.Dir(op.DestinationPath), 0o750); err != nil {
		return fmt.Errorf("create destination dir: %w", err)
	}
	// The encode never fsyncs its output; make the artifact durable before it
	// gains its published name.
	if err := syncFile(op.ArtifactPath); err != nil {
		return fmt.Errorf("sync artifact before publish: %w", err)
	}
	// The artifact is written on the destination filesystem (see
	// ArtifactPath), so the link is a metadata operation and never a bulk
	// copy. The copy fallback only serves journals written before that layout,
	// whose artifact can still live on a different filesystem.
	link := m.LinkArtifact
	if link == nil {
		link = os.Link
	}
	if err := link(op.ArtifactPath, op.DestinationPath); err == nil {
		return syncDir(filepath.Dir(op.DestinationPath))
	} else if errors.Is(err, os.ErrExist) {
		return os.ErrExist
	} else if !errors.Is(err, syscall.EXDEV) && !errors.Is(err, syscall.EPERM) && !errors.Is(err, syscall.ENOTSUP) {
		return fmt.Errorf("publish artifact link: %w", err)
	}
	return copyFileExclusive(op.ArtifactPath, op.DestinationPath)
}

func (m Manager) destinationMatches(ctx context.Context, op PublishOperation) (bool, string, error) {
	destinationIdentity, err := StatFileIdentity(op.DestinationPath)
	if err != nil {
		return false, "", fmt.Errorf("identify existing destination: %w", err)
	}
	// Only a regular file can be the published artifact: a symlink, even one
	// to the artifact, is not adopted (the digest below would follow it).
	if info, err := os.Lstat(op.DestinationPath); err != nil {
		return false, "", fmt.Errorf("identify existing destination: %w", err)
	} else if !info.Mode().IsRegular() {
		return false, "", nil
	}
	if destinationIdentity.SizeBytes != op.ArtifactIdentity.SizeBytes {
		return false, "", nil
	}
	if SameFileIdentity(destinationIdentity, op.ArtifactIdentity) {
		return true, op.DigestValue, nil
	}
	if op.DigestValue != "" {
		digest, err := m.digest(ctx, op.DestinationPath)
		if err != nil {
			return false, "", err
		}
		return digest == op.DigestValue, op.DigestValue, nil
	}
	if err := verifyRecordedIdentity(op.ArtifactPath, op.ArtifactIdentity); err != nil {
		return false, "", fmt.Errorf("cannot compare existing destination because artifact is unavailable: %w", err)
	}
	expectedDigest, err := m.digest(ctx, op.ArtifactPath)
	if err != nil {
		return false, "", err
	}
	destinationDigest, err := m.digest(ctx, op.DestinationPath)
	if err != nil {
		return false, "", err
	}
	return expectedDigest == destinationDigest, expectedDigest, nil
}

func (m Manager) digest(ctx context.Context, path string) (digest string, err error) {
	if m.DigestFile != nil {
		return m.DigestFile(ctx, path)
	}
	file, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("open %q for digest: %w", path, err)
	}
	defer closeFile(file, "digest source", &err)
	hash := sha256.New()
	buffer := make([]byte, 1024*1024)
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		n, readErr := file.Read(buffer)
		if n > 0 {
			if _, err := hash.Write(buffer[:n]); err != nil {
				return "", fmt.Errorf("hash %q: %w", path, err)
			}
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return "", fmt.Errorf("read %q for digest: %w", path, readErr)
		}
	}
	return fmt.Sprintf("%x", hash.Sum(nil)), nil
}

func (m Manager) conflict(ctx context.Context, op *PublishOperation, reason string) error {
	previous := op.Stage
	op.Stage = PublishStageConflict
	op.ConflictDescription = reason
	op.UpdatedAt = m.now()
	if err := m.Journal.UpdatePublishOperation(ctx, *op, previous); err != nil {
		return errors.Join(&ConflictError{Destination: op.DestinationPath, Reason: reason}, fmt.Errorf("record publish conflict: %w", err))
	}
	return &ConflictError{Destination: op.DestinationPath, Reason: reason}
}

func (m Manager) advance(ctx context.Context, op *PublishOperation, stage PublishStage) error {
	previous := op.Stage
	op.Stage = stage
	op.UpdatedAt = m.now()
	if err := m.Journal.UpdatePublishOperation(ctx, *op, previous); err != nil {
		op.Stage = previous
		return fmt.Errorf("advance publish operation from %q to %q: %w", previous, stage, err)
	}
	return nil
}

func (m Manager) boundary(boundary PublishBoundary) error {
	if m.Hook == nil {
		return nil
	}
	if err := m.Hook(boundary); err != nil {
		return fmt.Errorf("after publish boundary %q: %w", boundary, err)
	}
	return nil
}

func (m Manager) now() time.Time {
	if m.Now != nil {
		return m.Now().UTC()
	}
	return time.Now().UTC()
}

func samePublishIntent(existing, intended PublishOperation) bool {
	existing.Stage = ""
	intended.Stage = ""
	existing.ArtifactPath = ""
	intended.ArtifactPath = ""
	existing.ArtifactStagingDir = ""
	intended.ArtifactStagingDir = ""
	existing.ArtifactIdentity = FileIdentity{}
	intended.ArtifactIdentity = FileIdentity{}
	existing.DigestAlgorithm = ""
	intended.DigestAlgorithm = ""
	existing.DigestValue = ""
	intended.DigestValue = ""
	existing.ContentSample = ""
	intended.ContentSample = ""
	existing.ConflictDescription = ""
	intended.ConflictDescription = ""
	existing.CreatedAt = time.Time{}
	intended.CreatedAt = time.Time{}
	existing.UpdatedAt = time.Time{}
	intended.UpdatedAt = time.Time{}
	// Which subtitle files go follows from the journaled artifact, like its
	// identity: they are the ones it holds as tracks, whatever lies beside
	// the source by now.
	existing.CleanupSubtitleFiles = nil
	intended.CleanupSubtitleFiles = nil
	return reflect.DeepEqual(existing, intended)
}

// StatFileIdentity records the durable filesystem identity used by publish
// recovery and artifact-protection checks. It does not follow a symlink: a
// destination that is a link to the artifact is a different file, and taken
// for the published artifact it would dangle once the artifact is removed.
func StatFileIdentity(path string) (FileIdentity, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return FileIdentity{}, err
	}
	identity := FileIdentity{SizeBytes: info.Size()}
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		identity.Device = uint64(stat.Dev)
		identity.Inode = uint64(stat.Ino)
	}
	return identity, nil
}

// SameFileObject reports whether two identities name the same inode. It is
// intentionally independent of size so ownership survives content changes;
// publish recovery validates the recorded size separately.
func SameFileObject(left, right FileIdentity) bool {
	return left.Device != 0 && left.Inode != 0 && left.Device == right.Device && left.Inode == right.Inode
}

// SameFileIdentity reports whether two identities name the same inode and
// observed size.
func SameFileIdentity(left, right FileIdentity) bool {
	return SameFileObject(left, right) && left.SizeBytes == right.SizeBytes
}

// sameFilePath reports whether two different paths name one existing file, as
// two spellings of a name do on a case-insensitive filesystem.
func sameFilePath(left, right string) bool {
	if strings.TrimSpace(left) == "" || strings.TrimSpace(right) == "" {
		return false
	}
	leftIdentity, err := StatFileIdentity(left)
	if err != nil {
		return false
	}
	rightIdentity, err := StatFileIdentity(right)
	if err != nil {
		return false
	}
	return SameFileIdentity(leftIdentity, rightIdentity)
}

func verifyRecordedIdentity(path string, expected FileIdentity) error {
	actual, err := StatFileIdentity(path)
	if err != nil {
		return err
	}
	if actual.SizeBytes != expected.SizeBytes || !SameFileIdentity(actual, expected) {
		return fmt.Errorf("identity for %q is size=%d device=%d inode=%d, want size=%d device=%d inode=%d", path, actual.SizeBytes, actual.Device, actual.Inode, expected.SizeBytes, expected.Device, expected.Inode)
	}
	return nil
}

func pathExists(path string) bool {
	if strings.TrimSpace(path) == "" {
		return false
	}
	_, err := os.Lstat(path)
	return err == nil
}

// linkCopy gives a finished copy its published name. Tests replace it to
// stand in for a mount that refuses hardlinks.
var linkCopy = os.Link

func copyFileExclusive(src, dst string) (err error) {
	info, err := os.Stat(src)
	if err != nil {
		return fmt.Errorf("stat source %q: %w", src, err)
	}
	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("open source %q: %w", src, err)
	}
	defer closeFile(in, "source", &err)

	tmp, err := os.CreateTemp(filepath.Dir(dst), "."+filepath.Base(dst)+".tmp-*")
	if err != nil {
		return fmt.Errorf("create temporary destination for %q: %w", dst, err)
	}
	tmpPath := tmp.Name()
	defer removeTempFile(tmpPath, &err)

	_, copyErr := io.Copy(tmp, in)
	chmodErr := tmp.Chmod(info.Mode().Perm())
	syncErr := tmp.Sync()
	closeErr := tmp.Close()
	if copyErr != nil {
		return fmt.Errorf("copy %q to temporary destination: %w", src, copyErr)
	}
	if chmodErr != nil {
		return fmt.Errorf("set temporary destination mode: %w", chmodErr)
	}
	if syncErr != nil {
		return fmt.Errorf("sync temporary destination: %w", syncErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close temporary destination for %q: %w", dst, closeErr)
	}
	if err := linkCopy(tmpPath, dst); err != nil {
		if errors.Is(err, os.ErrExist) {
			return os.ErrExist
		}
		if !errors.Is(err, syscall.EPERM) && !errors.Is(err, syscall.ENOTSUP) {
			return fmt.Errorf("publish temporary destination %q: %w", dst, err)
		}
		// The mount refuses hardlinks altogether, which is likely why the
		// copy runs at all. A rename replaces an existing destination, so it
		// only goes ahead once nothing is there.
		if _, statErr := os.Lstat(dst); statErr == nil {
			return os.ErrExist
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return fmt.Errorf("check destination %q before rename: %w", dst, statErr)
		}
		if err := os.Rename(tmpPath, dst); err != nil {
			return fmt.Errorf("publish temporary destination %q: %w", dst, err)
		}
	}
	return syncDir(filepath.Dir(dst))
}

func linkAndSync(src, dst string) error {
	if err := os.Link(src, dst); err != nil {
		return err
	}
	return syncDir(filepath.Dir(dst))
}

func removeAndSync(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return syncDir(filepath.Dir(path))
}

func syncFile(path string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	syncErr := file.Sync()
	closeErr := file.Close()
	return errors.Join(syncErr, closeErr)
}

func syncDir(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	syncErr := dir.Sync()
	if errors.Is(syncErr, syscall.EINVAL) || errors.Is(syncErr, syscall.ENOTSUP) {
		syncErr = nil
	}
	closeErr := dir.Close()
	return errors.Join(syncErr, closeErr)
}

func pending(err error) error {
	if err == nil {
		return nil
	}
	return &pendingError{err: err}
}

func pendingUnlessConflict(err error) error {
	if errors.Is(err, ErrPublishConflict) || errors.Is(err, ErrPublishPending) {
		return err
	}
	return pending(err)
}

// setHandoffFileMode applies the handoff file mode to a published destination.
// A destination that no longer exists was consumed by the importer, which is
// the intended end state, so it is not an error.
func setHandoffFileMode(path string) error {
	err := os.Chmod(path, handoffFileMode)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("set handoff destination mode: %w", err)
	}
	if err := syncFile(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("sync handoff destination mode: %w", err)
	}
	return nil
}

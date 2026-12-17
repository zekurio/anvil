package replace

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/zekurio/anvil/pkg/domain"
	"github.com/zekurio/anvil/pkg/marker"
	"github.com/zekurio/anvil/pkg/pipeline"
)

func contentHash(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

// subtitleJob is a job that replaces dir/film.mkv and embedded the subtitle
// files named, each with the content given. The validation found every one
// of them in the artifact, except those in unproven.
func subtitleJob(t *testing.T, dir string, files map[string]string, unproven ...string) *pipeline.JobContext {
	t.Helper()
	input := filepath.Join(dir, "film.mkv")
	artifact := PartPath(input, "job-7")
	for path, content := range map[string]string{input: "source", artifact: "encoded output"} {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	job := &pipeline.JobContext{
		Job: domain.Job{ID: 7}, InputPath: input, OutputPath: artifact, DestinationPath: input,
		Subtitles: &domain.SubtitleSelection{}, Validation: &domain.ValidationResult{},
	}
	for _, name := range []string{"film.de.srt", "film.en.srt", "film.fr.srt"} {
		content, ok := files[name]
		if !ok {
			continue
		}
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		slot := strings.TrimPrefix(name, "film.")
		file := domain.SubtitleFile{Path: path, Name: name, Slot: slot, Hash: contentHash(content)}
		job.Subtitles.Files = append(job.Subtitles.Files, file)
		job.Subtitles.SeenFiles = append(job.Subtitles.SeenFiles, file)
		proven := true
		for _, other := range unproven {
			proven = proven && other != name
		}
		if proven {
			job.Validation.EmbeddedSubtitleFiles = append(job.Validation.EmbeddedSubtitleFiles, marker.SubtitleFileMark(slot, file.Hash))
		}
	}
	return job
}

func exists(t *testing.T, path string) bool {
	t.Helper()
	_, err := os.Lstat(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return err == nil
}

func TestReplaceDeletesTheSubtitleFilesTheArtifactHolds(t *testing.T) {
	dir := t.TempDir()
	// The validation did not find the French file in the artifact.
	job := subtitleJob(t, dir, map[string]string{"film.de.srt": "de", "film.en.srt": "en", "film.fr.srt": "fr"}, "film.fr.srt")
	other := filepath.Join(dir, "film.es.srt")
	if err := os.WriteFile(other, []byte("es"), 0o644); err != nil {
		t.Fatal(err)
	}
	journal := memoryJournal{}
	var boundaries []PublishBoundary
	manager := Manager{Journal: journal, Hook: func(boundary PublishBoundary) error {
		boundaries = append(boundaries, boundary)
		return nil
	}}
	if _, err := manager.Replace(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	op := journal[7]
	want := []SubtitleFileEntry{
		{Path: filepath.Join(dir, "film.de.srt"), Hash: contentHash("de")},
		{Path: filepath.Join(dir, "film.en.srt"), Hash: contentHash("en")},
	}
	if op.Stage != PublishStageCommitted || !reflect.DeepEqual(op.CleanupSubtitleFiles, want) {
		t.Fatalf("journal = %+v, want it committed with the two proven files", op)
	}
	for name, kept := range map[string]bool{"film.de.srt": false, "film.en.srt": false, "film.fr.srt": true, "film.es.srt": true, "film.mkv": true} {
		if exists(t, filepath.Join(dir, name)) != kept {
			t.Errorf("%s exists = %t, want %t", name, !kept, kept)
		}
	}
	wantOutcome := []domain.SubtitleFileCleanup{{Name: "film.de.srt", Deleted: true}, {Name: "film.en.srt", Deleted: true}}
	if !reflect.DeepEqual(job.SubtitleFileCleanup, wantOutcome) {
		t.Errorf("outcome = %+v, want %+v", job.SubtitleFileCleanup, wantOutcome)
	}
	// The files go once the result is in place, and before the journal says
	// the source is cleaned.
	published, removed, cleaned := -1, -1, -1
	for i, boundary := range boundaries {
		switch boundary {
		case BoundaryPublished:
			published = i
		case BoundarySubtitleFiles:
			removed = i
		case BoundarySourceCleaned:
			cleaned = i
		}
	}
	if published < 0 || removed < published || cleaned < removed {
		t.Errorf("boundaries = %v, want the subtitle files removed between published and source_cleaned", boundaries)
	}
	report, ok := PublishBlock{}.Artifact(job)
	if !ok || report.Name != SubtitleFileCleanupArtifact || report.Message != "deleted film.de.srt; deleted film.en.srt" {
		t.Errorf("artifact = %+v, %t", report, ok)
	}
}

func TestReplaceKeepsSubtitleFilesTheFlowKeeps(t *testing.T) {
	dir := t.TempDir()
	job := subtitleJob(t, dir, map[string]string{"film.en.srt": "en"})
	job.Profile.Subtitles.Files = domain.SubtitleFilePolicy{Embed: true, KeepFiles: true}
	journal := memoryJournal{}
	if _, err := (Manager{Journal: journal}).Replace(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	if len(journal[7].CleanupSubtitleFiles) != 0 || !exists(t, filepath.Join(dir, "film.en.srt")) {
		t.Fatalf("journal = %+v; want the file kept and not scheduled", journal[7])
	}
	if _, ok := (PublishBlock{}).Artifact(job); ok {
		t.Error("an artifact was recorded for a publish that deletes no file")
	}
}

func TestReplaceNeverDeletesOnThePlanAlone(t *testing.T) {
	for name, strip := range map[string]func(*pipeline.JobContext){
		"no validation":           func(job *pipeline.JobContext) { job.Validation = nil },
		"nothing found in output": func(job *pipeline.JobContext) { job.Validation.EmbeddedSubtitleFiles = nil },
	} {
		dir := t.TempDir()
		job := subtitleJob(t, dir, map[string]string{"film.en.srt": "en"})
		strip(job)
		journal := memoryJournal{}
		if _, err := (Manager{Journal: journal}).Replace(context.Background(), job); err != nil {
			t.Fatal(err)
		}
		if len(journal[7].CleanupSubtitleFiles) != 0 || !exists(t, filepath.Join(dir, "film.en.srt")) {
			t.Errorf("%s: journal = %+v; want the file kept", name, journal[7])
		}
	}
}

// A subtitle manager may rewrite or remove its file at any moment. The
// publish must then leave the file and still finish: the result is complete
// without it.
func TestChangedSubtitleFilesAreLeftWithoutAConflict(t *testing.T) {
	dir := t.TempDir()
	job := subtitleJob(t, dir, map[string]string{"film.de.srt": "de", "film.en.srt": "en", "film.fr.srt": "fr"})
	rewritten := filepath.Join(dir, "film.de.srt")
	linked := filepath.Join(dir, "film.fr.srt")
	journal := memoryJournal{}
	manager := Manager{Journal: journal, Hook: func(boundary PublishBoundary) error {
		if boundary != BoundaryPublished {
			return nil
		}
		// Between the publish and the cleanup: one file gets new content,
		// one goes away, one becomes a link.
		if err := os.WriteFile(rewritten, []byte("de, upgraded"), 0o644); err != nil {
			return err
		}
		if err := os.Remove(filepath.Join(dir, "film.en.srt")); err != nil {
			return err
		}
		if err := os.Remove(linked); err != nil {
			return err
		}
		return os.Symlink(rewritten, linked)
	}}
	if _, err := manager.Replace(context.Background(), job); err != nil {
		t.Fatalf("Replace = %v, want the publish to finish", err)
	}
	if journal[7].Stage != PublishStageCommitted {
		t.Fatalf("stage = %q, want committed", journal[7].Stage)
	}
	if data, err := os.ReadFile(rewritten); err != nil || string(data) != "de, upgraded" {
		t.Errorf("rewritten file = %q, %v; want it left as rewritten", data, err)
	}
	if info, err := os.Lstat(linked); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Errorf("link = %v, %v; want it left", info, err)
	}
	if len(job.SubtitleFileCleanup) != 3 {
		t.Fatalf("outcome = %+v, want three files", job.SubtitleFileCleanup)
	}
	for i, wantReason := range []string{"its content changed after it was embedded", "it is no longer there", "it cannot be read"} {
		got := job.SubtitleFileCleanup[i]
		if got.Deleted || !strings.HasPrefix(got.Reason, wantReason) {
			t.Errorf("outcome of %s = %+v, want it left because %q", got.Name, got, wantReason)
		}
	}
	report, ok := PublishBlock{}.Artifact(job)
	if !ok || !strings.Contains(report.Message, "left film.de.srt, its content changed after it was embedded") {
		t.Errorf("artifact = %+v, %t", report, ok)
	}
}

func TestSubtitleFileOutsideTheSourceFolderIsAConflict(t *testing.T) {
	dir := t.TempDir()
	job := subtitleJob(t, dir, map[string]string{"film.en.srt": "en"})
	elsewhere := filepath.Join(t.TempDir(), "film.en.srt")
	if err := os.WriteFile(elsewhere, []byte("en"), 0o644); err != nil {
		t.Fatal(err)
	}
	journal := memoryJournal{}
	manager := Manager{Journal: journal, Hook: func(boundary PublishBoundary) error {
		if boundary == BoundaryPrepared {
			// A journal row that names a file this package would not record.
			op := journal[7]
			op.CleanupSubtitleFiles = []SubtitleFileEntry{{Path: elsewhere, Hash: contentHash("en")}}
			journal[7] = op
			return errors.New("stop after preparing")
		}
		return nil
	}}
	if _, err := manager.Replace(context.Background(), job); err == nil {
		t.Fatal("the first attempt was to stop after preparing")
	}
	recovered, err := (Manager{Journal: journal}).Recover(context.Background(), &pipeline.JobContext{Job: domain.Job{ID: 7}})
	if !recovered || !errors.Is(err, ErrPublishConflict) {
		t.Fatalf("Recover = %t, %v; want a conflict", recovered, err)
	}
	if !exists(t, elsewhere) || journal[7].Stage != PublishStageConflict {
		t.Fatalf("file exists = %t, stage = %q; want the file kept and the journal in conflict", exists(t, elsewhere), journal[7].Stage)
	}
}

// A retried attempt may find other subtitle files than the one that
// prepared the journal. The journal decides, and the difference is no
// conflict.
func TestJournaledSubtitleFilesWinOverTheResolvedPlan(t *testing.T) {
	dir := t.TempDir()
	job := subtitleJob(t, dir, map[string]string{"film.en.srt": "en"})
	journal := memoryJournal{}
	stop := Manager{Journal: journal, Hook: func(boundary PublishBoundary) error {
		if boundary == BoundaryPrepared {
			return errors.New("stop after preparing")
		}
		return nil
	}}
	if _, err := stop.Replace(context.Background(), job); err == nil {
		t.Fatal("the first attempt was to stop after preparing")
	}
	job.Validation.EmbeddedSubtitleFiles = nil
	if _, err := (Manager{Journal: journal}).Replace(context.Background(), job); err != nil {
		t.Fatalf("Replace = %v, want the journaled operation resumed", err)
	}
	if exists(t, filepath.Join(dir, "film.en.srt")) {
		t.Error("the file the journal names was not deleted")
	}
}

func handoffJob(t *testing.T, root, folder string, publish domain.PublishPolicy) *pipeline.JobContext {
	t.Helper()
	pkg := filepath.Join(root, "Film (2020)")
	if err := os.MkdirAll(pkg, 0o755); err != nil {
		t.Fatal(err)
	}
	job := subtitleJob(t, pkg, map[string]string{"film.en.srt": "en"})
	if err := os.WriteFile(filepath.Join(pkg, "film.nfo"), []byte("nfo"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A move stages on the destination's filesystem, out of the source
	// folder.
	staged := filepath.Join(folder, ".anvil-work", "film.job-7.anvil-part")
	if err := os.MkdirAll(filepath.Dir(staged), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(job.OutputPath, staged); err != nil {
		t.Fatal(err)
	}
	job.OutputPath = staged
	publish.Mode, publish.Destination = domain.PublishMove, folder
	job.Profile.Publish = publish
	job.Library = domain.Library{Name: "downloads", Path: root, IgnorableGlobs: []string{"**/*.nfo"}}
	job.DestinationPath = filepath.Join(folder, "film.mkv")
	return job
}

func TestMoveDeletesSubtitleFilesWithTheSource(t *testing.T) {
	root, folder := t.TempDir(), t.TempDir()
	job := handoffJob(t, root, folder, domain.PublishPolicy{PruneEmptyDirs: true})
	pkg := filepath.Dir(job.InputPath)
	journal := memoryJournal{}
	if _, err := (Manager{Journal: journal}).Handoff(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	op := journal[7]
	if len(op.CleanupSubtitleFiles) != 1 || !op.PruneEmptyDirs || len(op.CleanupEntries) != 1 {
		t.Fatalf("journal = %+v; want the subtitle file and the residue scheduled", op)
	}
	// The embedded file is no residue that would keep the folder.
	if exists(t, pkg) {
		entries, err := os.ReadDir(pkg)
		t.Fatalf("the source folder still holds %v (%v)", entries, err)
	}
	if !exists(t, filepath.Join(folder, "film.mkv")) {
		t.Fatal("the result is not at the destination")
	}
}

func TestMoveThatKeepsTheSourceKeepsItsSubtitleFiles(t *testing.T) {
	root, folder := t.TempDir(), t.TempDir()
	job := handoffJob(t, root, folder, domain.PublishPolicy{KeepSource: true})
	journal := memoryJournal{}
	if _, err := (Manager{Journal: journal}).Handoff(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	if len(journal[7].CleanupSubtitleFiles) != 0 || !exists(t, filepath.Join(filepath.Dir(job.InputPath), "film.en.srt")) || !exists(t, job.InputPath) {
		t.Fatalf("journal = %+v; want the source and its subtitle file kept", journal[7])
	}
}

func TestResidueCleanupCountsNamedFilesAsGone(t *testing.T) {
	root := t.TempDir()
	pkg := filepath.Join(root, "Film (2020)")
	if err := os.Mkdir(pkg, 0o755); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(pkg, "film.mkv")
	for _, name := range []string{"film.mkv", "film.en.srt", "film.de.srt", "film.nfo"} {
		if err := os.WriteFile(filepath.Join(pkg, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	plan, err := PlanResidueCleanup(root, source, []string{"**/*.nfo"})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Blockers) != 2 || len(plan.Entries) != 0 {
		t.Fatalf("plan = %+v, want both subtitle files to block the cleanup", plan)
	}
	plan, err = PlanResidueCleanup(root, source, []string{"**/*.nfo"}, "film.en.srt")
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Blockers) != 1 || filepath.Base(plan.Blockers[0].Path) != "film.de.srt" {
		t.Fatalf("plan = %+v, want only the file that stays to block", plan)
	}
	plan, err = PlanResidueCleanup(root, source, []string{"**/*.nfo"}, "film.en.srt", "film.de.srt")
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Blockers) != 0 || len(plan.Entries) != 1 || len(plan.Directories) != 1 {
		t.Fatalf("plan = %+v, want the residue and the folder scheduled", plan)
	}
}

package replace

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// A file directly in the library root is not a package: its siblings and
// the other folders of the library are never residue.
func TestResidueCleanupOfAFileInTheLibraryRootPlansNothing(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "film.mkv")
	for _, path := range []string{source, filepath.Join(root, "film.nfo"), filepath.Join(root, "other", "show.nfo")} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	plan, err := PlanResidueCleanup(root, source, []string{"**/*.nfo"})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Entries) != 0 || len(plan.Directories) != 0 || len(plan.Blockers) != 0 {
		t.Fatalf("plan for a file in the root = %+v, want nothing to prune", plan)
	}
}

func TestHandoffDestinationLeavesTheModeOfAnotherUsersFolder(t *testing.T) {
	root := t.TempDir()
	shared := filepath.Join(root, "shared")
	if err := os.Mkdir(shared, 0o775); err != nil {
		t.Fatal(err)
	}
	created := filepath.Join(shared, "Film (2020)")
	restore := chmodDir
	t.Cleanup(func() { chmodDir = restore })
	chmodDir = func(path string, mode os.FileMode) error {
		if path == shared || path == root {
			return &os.PathError{Op: "chmod", Path: path, Err: syscall.EPERM}
		}
		return os.Chmod(path, mode)
	}
	if err := prepareHandoffDestination(root, created); err != nil {
		t.Fatalf("prepareHandoffDestination = %v, want existing folders left as they are", err)
	}
	info, err := os.Stat(created)
	mask := os.ModePerm | os.ModeSetgid
	if err != nil || info.Mode()&mask != handoffDirMode&mask {
		t.Fatalf("created folder = %v, %v; want mode %o", info, err, handoffDirMode)
	}

	// A folder anvil created itself must get the mode.
	chmodDir = func(path string, _ os.FileMode) error {
		return &os.PathError{Op: "chmod", Path: path, Err: syscall.EPERM}
	}
	if err := prepareHandoffDestination(root, filepath.Join(shared, "new")); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("prepareHandoffDestination with a created folder refused = %v, want the error", err)
	}
}

func TestCopyFallsBackToRenameWhenTheMountRefusesHardlinks(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "artifact")
	dst := filepath.Join(dir, "published.mkv")
	if err := os.WriteFile(src, []byte("the encode"), 0o640); err != nil {
		t.Fatal(err)
	}
	restore := linkCopy
	t.Cleanup(func() { linkCopy = restore })
	linkCopy = func(oldname, newname string) error {
		return &os.LinkError{Op: "link", Old: oldname, New: newname, Err: syscall.EPERM}
	}
	if err := copyFileExclusive(src, dst); err != nil {
		t.Fatalf("copyFileExclusive = %v", err)
	}
	if data, err := os.ReadFile(dst); err != nil || string(data) != "the encode" {
		t.Fatalf("published = %q, %v", data, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 2 {
		t.Fatalf("directory holds %v, %v; want only the source and the copy", entries, err)
	}
	// An existing destination is never replaced by the rename.
	if err := copyFileExclusive(src, dst); !errors.Is(err, os.ErrExist) {
		t.Fatalf("copyFileExclusive over an existing destination = %v, want ErrExist", err)
	}
}

// On a case-insensitive mount Movie.MKV and Movie.mkv name one file. Here a
// hardlink stands in for the second spelling.
func TestReplacementOfAnotherSpellingOfTheSourceIsNotAConflict(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "Movie.MKV")
	destination := filepath.Join(dir, "Movie.mkv")
	if err := os.WriteFile(source, []byte("source"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(source, destination); err != nil {
		t.Fatal(err)
	}
	identity, err := StatFileIdentity(source)
	if err != nil {
		t.Fatal(err)
	}
	op := &PublishOperation{
		JobID: 1, Stage: PublishStagePrepared, DestinationPath: destination,
		CleanupSourcePath: source, BackupPath: source + ".anvil-backup", CleanupIdentity: &identity,
	}
	journal := memoryJournal{1: *op}
	adopted, err := Manager{Journal: journal}.prepareReplacement(context.Background(), op)
	if err != nil || adopted {
		t.Fatalf("prepareReplacement = %t, %v; want the source backed up", adopted, err)
	}
	if op.Stage == PublishStageConflict || journal[1].Stage == PublishStageConflict {
		t.Fatal("the source under another spelling was taken for a conflicting target")
	}
	if !pathExists(op.BackupPath) || pathExists(source) {
		t.Fatalf("backup exists %t, source exists %t; want the source moved to the backup", pathExists(op.BackupPath), pathExists(source))
	}
}

func TestFileIdentityDoesNotFollowSymlinks(t *testing.T) {
	dir := t.TempDir()
	artifact := filepath.Join(dir, "artifact")
	link := filepath.Join(dir, "published.mkv")
	if err := os.WriteFile(artifact, []byte("the encode"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(artifact, link); err != nil {
		t.Fatal(err)
	}
	artifactIdentity, err := StatFileIdentity(artifact)
	if err != nil {
		t.Fatal(err)
	}
	linkIdentity, err := StatFileIdentity(link)
	if err != nil {
		t.Fatal(err)
	}
	if SameFileObject(artifactIdentity, linkIdentity) {
		t.Fatal("a symlink to the artifact has the artifact's identity")
	}
	op := PublishOperation{JobID: 1, ArtifactPath: artifact, DestinationPath: link, ArtifactIdentity: artifactIdentity}
	matches, _, err := (Manager{Journal: memoryJournal{}}).destinationMatches(context.Background(), op)
	if err != nil || matches {
		t.Fatalf("destinationMatches for a symlink to the artifact = %t, %v; want no match", matches, err)
	}
}

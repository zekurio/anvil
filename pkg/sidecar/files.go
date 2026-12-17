package sidecar

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Entry is one subtitle file as a directory listing shows it.
type Entry struct {
	Name      string
	SizeBytes int64
	ModTime   time.Time
}

// ReadDir lists the subtitle files of a directory by the video each belongs
// to, keyed by the video's base name, every list in name order. Only regular
// files count: a link is never followed, embedded, or deleted. A directory
// without a video reads no further than its names.
func ReadDir(dir string) (map[string][]Entry, error) {
	listing, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("list %q for subtitle files: %w", dir, err)
	}
	names := make([]string, 0, len(listing))
	for _, entry := range listing {
		if entry.Type().IsRegular() {
			names = append(names, entry.Name())
		}
	}
	videos := Videos(names)
	if len(videos) == 0 {
		return nil, nil
	}
	found := make(map[string][]Entry)
	// os.ReadDir sorts by name, so every list comes out sorted.
	for _, entry := range listing {
		if !entry.Type().IsRegular() || !IsSubtitleFile(entry.Name()) {
			continue
		}
		video, ok := Owner(videos, entry.Name())
		if !ok {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			// The file went away between the listing and now.
			if os.IsNotExist(err) {
				continue
			}
			return nil, fmt.Errorf("inspect subtitle file %q: %w", filepath.Join(dir, entry.Name()), err)
		}
		if !info.Mode().IsRegular() {
			continue
		}
		found[video] = append(found[video], entryOf(info))
	}
	return found, nil
}

func entryOf(info fs.FileInfo) Entry {
	return Entry{Name: info.Name(), SizeBytes: info.Size(), ModTime: info.ModTime().UTC()}
}

// Files lists the subtitle files of the video at path, in name order.
func Files(videoPath string) ([]Entry, error) {
	found, err := ReadDir(filepath.Dir(videoPath))
	if err != nil {
		return nil, err
	}
	return found[filepath.Base(videoPath)], nil
}

// Digest describes a set of subtitle files in one line: a short fingerprint
// of each file's name, size, and modification time, sorted and separated by
// spaces. A scan compares it with the digest the occurrence of the video
// accounts for (Added). It is empty for no files, and does not depend on the
// order of entries.
func Digest(entries []Entry) string {
	fingerprints := make([]string, 0, len(entries))
	for _, entry := range entries {
		// A name cannot hold a NUL, so the fields cannot run into each other.
		described := append([]byte(entry.Name), 0)
		described = strconv.AppendInt(described, entry.SizeBytes, 10)
		described = append(described, 0)
		described = strconv.AppendInt(described, entry.ModTime.UnixNano(), 10)
		sum := sha256.Sum256(described)
		fingerprints = append(fingerprints, hex.EncodeToString(sum[:8]))
	}
	slices.Sort(fingerprints)
	return strings.Join(fingerprints, " ")
}

// Added reports whether the set of subtitle files seen describes a file that
// the set known does not: one that arrived, or one that changed. Both are
// digests. A file that only went away adds nothing.
func Added(known, seen string) bool {
	accounted := strings.Fields(known)
	return slices.ContainsFunc(strings.Fields(seen), func(fingerprint string) bool {
		return !slices.Contains(accounted, fingerprint)
	})
}

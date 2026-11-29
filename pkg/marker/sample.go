package marker

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
)

// sampleWindow is how much of the file each of the three sampled places
// contributes. Three mebibytes read per file keep sampling cheap next to the
// probe that follows it, and far beyond what two different encodes of the
// same size could share.
const sampleWindow = 1 << 20

// Sample identifies a file's content without reading all of it: its size and
// a SHA-256 over the size and the first, middle, and last mebibyte. It is
// the key of the published outputs ledger. A false match needs two files of
// the exact same size that also agree in all three windows, and its only
// consequence is a skipped job, never a changed file.
type Sample struct {
	SizeBytes int64
	Hash      string
}

// SampleFile reads the sample of the regular file at path.
func SampleFile(path string) (sample Sample, err error) {
	file, err := os.Open(path)
	if err != nil {
		return Sample{}, fmt.Errorf("open %q for sampling: %w", path, err)
	}
	defer func() {
		if closeErr := file.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("close %q after sampling: %w", path, closeErr))
		}
	}()
	info, err := file.Stat()
	if err != nil {
		return Sample{}, fmt.Errorf("stat %q for sampling: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return Sample{}, fmt.Errorf("sample %q: not a regular file", path)
	}
	sample, err = sampleWindows(file, info.Size())
	if err != nil {
		return Sample{}, fmt.Errorf("sample %q: %w", path, err)
	}
	return sample, nil
}

// sampleWindows hashes the windows of content holding size bytes. Content
// that ends before size is an error, not a shorter hash.
func sampleWindows(content io.ReaderAt, size int64) (Sample, error) {
	hash := sha256.New()
	if err := binary.Write(hash, binary.BigEndian, size); err != nil {
		return Sample{}, err
	}
	// The windows never overlap, so a file of up to three windows is read
	// once, whole.
	offsets := []int64{0, size/2 - sampleWindow/2, size - sampleWindow}
	next := int64(0)
	for _, offset := range offsets {
		offset = max(offset, next)
		length := min(int64(sampleWindow), size-offset)
		if length <= 0 {
			continue
		}
		// CopyN fails on a short read: a file truncated after the stat would
		// otherwise hash fewer bytes under the size it had before.
		if _, err := io.CopyN(hash, io.NewSectionReader(content, offset, length), length); err != nil {
			return Sample{}, fmt.Errorf("read %d bytes at %d: %w", length, offset, err)
		}
		next = offset + length
	}
	return Sample{SizeBytes: size, Hash: hex.EncodeToString(hash.Sum(nil))}, nil
}

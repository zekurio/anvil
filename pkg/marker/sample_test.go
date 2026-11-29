package marker

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
)

func writeFile(t *testing.T, name string, data []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func patterned(size int) []byte {
	data := make([]byte, size)
	for i := range data {
		data[i] = byte(i*7 + i/4096)
	}
	return data
}

func TestSampleFileOfSmallFileHashesItWhole(t *testing.T) {
	data := patterned(2*sampleWindow + sampleWindow/2)
	sample, err := SampleFile(writeFile(t, "small.mkv", data))
	if err != nil {
		t.Fatal(err)
	}
	var want bytes.Buffer
	if err := binary.Write(&want, binary.BigEndian, int64(len(data))); err != nil {
		t.Fatal(err)
	}
	want.Write(data)
	sum := sha256.Sum256(want.Bytes())
	if sample.SizeBytes != int64(len(data)) || sample.Hash != hex.EncodeToString(sum[:]) {
		t.Fatalf("sample = %+v, want the whole file hashed once", sample)
	}
}

func TestSampleFileFollowsContentNotName(t *testing.T) {
	data := patterned(8 * sampleWindow)
	original, err := SampleFile(writeFile(t, "Movie (2020) - [DTS-HD MA 5.1].mkv", data))
	if err != nil {
		t.Fatal(err)
	}
	renamed, err := SampleFile(writeFile(t, "Movie (2020) - [EAC3 5.1].mkv", data))
	if err != nil {
		t.Fatal(err)
	}
	if original != renamed {
		t.Fatalf("renamed copy sampled %+v, want %+v", renamed, original)
	}
	for _, offset := range []int{0, 4 * sampleWindow, 8*sampleWindow - 1} {
		changed := bytes.Clone(data)
		changed[offset] ^= 0xff
		sample, err := SampleFile(writeFile(t, "changed.mkv", changed))
		if err != nil {
			t.Fatal(err)
		}
		if sample == original {
			t.Fatalf("a byte changed at %d did not change the sample", offset)
		}
	}
	if sample, err := SampleFile(writeFile(t, "longer.mkv", append(bytes.Clone(data), 0))); err != nil || sample.Hash == original.Hash {
		t.Fatalf("a longer file sampled %+v, %v; want a different hash", sample, err)
	}
}

func TestSampleFileRefusesDirectory(t *testing.T) {
	if _, err := SampleFile(t.TempDir()); err == nil {
		t.Fatal("SampleFile accepted a directory")
	}
}

// A file truncated between the stat and the read must not yield a hash of
// fewer bytes under the size it had.
func TestSampleWindowsRefusesShortContent(t *testing.T) {
	data := patterned(4 * sampleWindow)
	if _, err := sampleWindows(bytes.NewReader(data), int64(len(data))); err != nil {
		t.Fatal(err)
	}
	for _, kept := range []int{len(data) - 1, len(data) / 2, sampleWindow / 2, 0} {
		if sample, err := sampleWindows(bytes.NewReader(data[:kept]), int64(len(data))); err == nil {
			t.Errorf("content cut to %d of %d bytes sampled as %+v", kept, len(data), sample)
		}
	}
}

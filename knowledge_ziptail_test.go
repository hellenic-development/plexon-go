package plexon

import (
	"archive/zip"
	"bytes"
	"errors"
	"testing"
)

// The end of an archive reaches the client in reads of any size, the last
// few bytes alone included, and long after the first byte. Whatever the
// pieces, the kept tail is the archive's last bytes and nothing else.
func TestZipTailKeepsTheEndAcrossWrites(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.CreateHeader(&zip.FileHeader{Name: "scan.pdf", Method: zip.Store})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(make([]byte, 300_000)); err != nil {
		t.Fatal(err)
	}
	if err := zw.SetComment("kayak club"); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	archive := buf.Bytes()

	// Each split is the sizes of the writes, the last one repeated to the end.
	splits := map[string][]int{
		"4 KB pieces":                  {4096},
		"32 KB pieces, as io.Copy":     {32 << 10},
		"one byte under the kept tail": {zipTailSize - 1},
		"the kept tail exactly":        {zipTailSize},
		"one byte over the kept tail":  {zipTailSize + 1},
		"all at once":                  {len(archive)},
		"the last 30 bytes one by one": {len(archive) - 30, 1},
		"the end record cut in two":    {len(archive) - 11, 11},
		"a large write, then a small":  {len(archive) - 5, 5},
		"a small write, then a large":  {5, len(archive) - 5},
	}
	for name, sizes := range splits {
		var out bytes.Buffer
		z := &zipTail{w: &out}
		for rest, i := archive, 0; len(rest) > 0; i++ {
			n := min(sizes[min(i, len(sizes)-1)], len(rest))
			if wrote, err := z.Write(rest[:n]); wrote != n || err != nil {
				t.Fatalf("%s: Write = %d, %v", name, wrote, err)
			}
			rest = rest[n:]
		}
		if z.n != int64(len(archive)) || !bytes.Equal(out.Bytes(), archive) {
			t.Errorf("%s: %d bytes counted, %d handed on, %d given", name, z.n, out.Len(), len(archive))
		}
		if want := archive[len(archive)-zipTailSize:]; !bytes.Equal(z.tail, want) {
			t.Errorf("%s: the kept tail is %d bytes and not the archive's last %d", name, len(z.tail), len(want))
		}
		if !z.whole() {
			t.Errorf("%s: a whole archive read as cut", name)
		}
	}
}

// threeBytes takes three bytes of every write and then fails.
type threeBytes struct{ err error }

func (w threeBytes) Write(p []byte) (int, error) { return min(3, len(p)), w.err }

// A writer that took part of a piece has only that part counted and kept.
func TestZipTailCountsOnlyWhatWasWritten(t *testing.T) {
	full := errors.New("no space left on device")
	z := &zipTail{w: threeBytes{full}}
	n, err := z.Write([]byte("PK\x05\x06 and more"))
	if n != 3 || !errors.Is(err, full) {
		t.Fatalf("Write = %d, %v", n, err)
	}
	if z.n != 3 || string(z.tail) != "PK\x05" {
		t.Errorf("%d bytes counted, tail %q", z.n, z.tail)
	}
	if z.whole() {
		t.Error("three bytes read as a whole archive")
	}
}

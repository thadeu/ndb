package segment_test

import (
	"fmt"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/thadeu/ndb/internal/fs"
	"github.com/thadeu/ndb/internal/segment"
)

// countFS counts the reads of the files it opens.
type countFS struct {
	fs.OS
	reads *atomic.Int64
}

type countFile struct {
	fs.File
	reads *atomic.Int64
}

func (c countFS) Open(path string) (fs.File, error) {
	f, err := c.OS.Open(path)
	if err != nil {
		return nil, err
	}

	return countFile{f, c.reads}, nil
}

func (f countFile) ReadAt(p []byte, off int64) (int, error) {
	f.reads.Add(1)

	return f.File.ReadAt(p, off)
}

// An insert asks every segment if it has the new id. An id of an SDK grows
// with time, so it is after the last id of every sealed segment: the file
// answers from its first and last key, with no read of the disk, also when
// the bloom filter gives a false positive.
func TestKeysFindOutsideTheKeysReadsNothing(t *testing.T) {
	var entries []segment.KeyEntry

	for i := 1000; i < 6000; i++ {
		entries = append(entries, segment.KeyEntry{Key: fmt.Appendf(nil, "id-%06d", i), Row: i, V: 1, Seq: uint64(i), Tx: uint64(i)})
	}

	path := filepath.Join(t.TempDir(), "k")

	if err := segment.WriteKeys(fs.OS{}, path, entries, true, true); err != nil {
		t.Fatal(err)
	}

	var reads atomic.Int64

	k, err := segment.OpenKeys(countFS{reads: &reads}, path)
	if err != nil {
		t.Fatal(err)
	}

	defer k.Close()

	reads.Store(0)

	for i := range 20_000 {
		for _, key := range [][]byte{fmt.Appendf(nil, "id-%06d", 6000+i), fmt.Appendf(nil, "id-%06d", i%1000), []byte("a"), []byte("z")} {
			if _, ok, err := k.Find(key); err != nil || ok {
				t.Fatalf("find %s: %v %v, want absent", key, ok, err)
			}
		}
	}

	if n := reads.Load(); n != 0 {
		t.Fatalf("%d reads of the file for keys before the first or after the last key, want 0", n)
	}

	for _, i := range []int{1000, 3456, 5999} {
		if e, ok, err := k.Find(fmt.Appendf(nil, "id-%06d", i)); err != nil || !ok || e.Row != i {
			t.Fatalf("find id-%06d: %+v %v %v", i, e, ok, err)
		}
	}
}

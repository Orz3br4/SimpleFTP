package storage

import (
	"bytes"
	"errors"
	"hash/crc32"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
)

func testData(n int) []byte {
	b := make([]byte, n)
	r := rand.NewChaCha8([32]byte{1})
	r.Read(b)
	return b
}

func chunkOf(data []byte, i int) []byte {
	start := i * ChunkSize
	return data[start:min(start+ChunkSize, len(data))]
}

func writeChunk(t *testing.T, s *Store, id string, data []byte, i int) {
	t.Helper()
	c := chunkOf(data, i)
	sum := crc32.ChecksumIEEE(c)
	if err := s.WriteChunk(id, i, bytes.NewReader(c), &sum); err != nil {
		t.Fatalf("chunk %d: %v", i, err)
	}
}

func TestChunkedUploadOutOfOrderAndParallel(t *testing.T) {
	s := newStore(t)
	data := testData(3*ChunkSize + 12345)
	st, err := s.StartUpload(".", "大檔.bin", int64(len(data)), 1700000000000, nil)
	if err != nil {
		t.Fatal(err)
	}
	if st.TotalChunks != 4 || !slices.Equal(st.Missing, []int{0, 1, 2, 3}) || st.Resumed {
		t.Fatalf("start = %+v", st)
	}

	var wg sync.WaitGroup
	for _, i := range []int{3, 1, 0, 2} {
		wg.Add(1)
		go func() { defer wg.Done(); writeChunk(t, s, st.ID, data, i) }()
	}
	wg.Wait()

	done, err := s.CompleteUpload(st.ID)
	if err != nil {
		t.Fatal(err)
	}
	if done.Name != "大檔.bin" || done.Size != int64(len(data)) {
		t.Fatalf("completed = %+v", done)
	}
	got, _ := os.ReadFile(filepath.Join(s.Dir(), "大檔.bin"))
	if !bytes.Equal(got, data) {
		t.Fatal("content differs")
	}
	tmp, _ := os.ReadDir(filepath.Join(s.Dir(), tmpDirName))
	if len(tmp) != 0 {
		t.Errorf("temp files left: %d", len(tmp))
	}
	if _, err := s.UploadState(st.ID); !errors.Is(err, ErrUploadNotFound) {
		t.Errorf("finished upload still known: %v", err)
	}
}

func TestChunkedResumeSameFile(t *testing.T) {
	s := newStore(t)
	data := testData(2*ChunkSize + 1)
	st, _ := s.StartUpload(".", "a.bin", int64(len(data)), 42, nil)
	writeChunk(t, s, st.ID, data, 1)

	// Same file again (e.g. after the page reloaded): same upload, only the rest missing.
	again, err := s.StartUpload(".", "a.bin", int64(len(data)), 42, func() error { t.Fatal("beforeCreate on resume"); return nil })
	if err != nil {
		t.Fatal(err)
	}
	if again.ID != st.ID || !again.Resumed || !slices.Equal(again.Missing, []int{0, 2}) || again.ReceivedBytes != ChunkSize {
		t.Fatalf("resume = %+v", again)
	}

	// A different file with the same name is a separate upload.
	other, _ := s.StartUpload(".", "a.bin", int64(len(data)), 43, nil)
	if other.ID == st.ID {
		t.Fatal("different mtime reused upload")
	}
	s.CancelUpload(other.ID)
}

func TestChunkedResumeAfterRestart(t *testing.T) {
	dir := t.TempDir()
	s1, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	data := testData(2*ChunkSize + 7)
	st, _ := s1.StartUpload(".", "r.bin", int64(len(data)), 1, nil)
	writeChunk(t, s1, st.ID, data, 0)
	s1.Close()

	s2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	again, err := s2.StartUpload(".", "r.bin", int64(len(data)), 1, nil)
	if err != nil || again.ID != st.ID || !slices.Equal(again.Missing, []int{1, 2}) {
		t.Fatalf("after restart = %+v, %v", again, err)
	}
	writeChunk(t, s2, st.ID, data, 1)
	writeChunk(t, s2, st.ID, data, 2)
	if _, err := s2.CompleteUpload(st.ID); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(filepath.Join(dir, "r.bin"))
	if !bytes.Equal(got, data) {
		t.Fatal("content differs after restart")
	}
}

func TestChunkValidation(t *testing.T) {
	s := newStore(t)
	data := testData(ChunkSize + 10)
	st, _ := s.StartUpload(".", "v.bin", int64(len(data)), 0, nil)

	bad := crc32.ChecksumIEEE([]byte("nope"))
	if err := s.WriteChunk(st.ID, 0, bytes.NewReader(chunkOf(data, 0)), &bad); !errors.Is(err, ErrChecksum) {
		t.Errorf("bad crc: %v", err)
	}
	if err := s.WriteChunk(st.ID, 1, bytes.NewReader(data[:5]), nil); !errors.Is(err, ErrBadChunk) {
		t.Errorf("short chunk: %v", err)
	}
	if err := s.WriteChunk(st.ID, 1, bytes.NewReader(data[:11]), nil); !errors.Is(err, ErrBadChunk) {
		t.Errorf("long chunk: %v", err)
	}
	for _, i := range []int{-1, 2} {
		if err := s.WriteChunk(st.ID, i, bytes.NewReader(nil), nil); !errors.Is(err, ErrBadChunk) {
			t.Errorf("index %d: %v", i, err)
		}
	}
	if err := s.WriteChunk("0123456789abcdef0123456789abcdef", 0, bytes.NewReader(nil), nil); !errors.Is(err, ErrUploadNotFound) {
		t.Errorf("unknown id: %v", err)
	}
	if err := s.WriteChunk("../../x", 0, bytes.NewReader(nil), nil); !errors.Is(err, ErrUploadNotFound) {
		t.Errorf("bad id: %v", err)
	}

	writeChunk(t, s, st.ID, data, 0)
	if _, err := s.CompleteUpload(st.ID); !errors.Is(err, ErrIncomplete) {
		t.Errorf("complete with missing chunk: %v", err)
	}
	writeChunk(t, s, st.ID, data, 1)
	writeChunk(t, s, st.ID, data, 1) // duplicate is fine
	if _, err := s.CompleteUpload(st.ID); err != nil {
		t.Errorf("complete: %v", err)
	}
}

func TestChunkedNameCollisionAndEmptyFile(t *testing.T) {
	s := newStore(t)
	s.Save(".", "e.txt", bytes.NewReader([]byte("old")))
	st, _ := s.StartUpload(".", "e.txt", 0, 0, nil)
	if st.TotalChunks != 0 || len(st.Missing) != 0 {
		t.Fatalf("empty = %+v", st)
	}
	done, err := s.CompleteUpload(st.ID)
	if err != nil || done.Name != "e (1).txt" {
		t.Fatalf("complete = %+v, %v", done, err)
	}
	if fi, _ := os.Stat(filepath.Join(s.Dir(), "e (1).txt")); fi == nil || fi.Size() != 0 {
		t.Fatal("empty file missing")
	}
}

func TestCancelUpload(t *testing.T) {
	s := newStore(t)
	st, _ := s.StartUpload(".", "c.bin", 100, 0, nil)
	if err := s.CancelUpload(st.ID); err != nil {
		t.Fatal(err)
	}
	tmp, _ := os.ReadDir(filepath.Join(s.Dir(), tmpDirName))
	if len(tmp) != 0 {
		t.Errorf("temp files left after cancel: %d", len(tmp))
	}
	if err := s.WriteChunk(st.ID, 0, bytes.NewReader(make([]byte, 100)), nil); !errors.Is(err, ErrUploadNotFound) {
		t.Errorf("write after cancel: %v", err)
	}
}

func TestStartUploadChecks(t *testing.T) {
	s := newStore(t)
	if _, err := s.StartUpload("missing", "x", 1, 0, nil); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing dir: %v", err)
	}
	if _, err := s.StartUpload(".", "x", -1, 0, nil); !errors.Is(err, ErrInvalidSize) {
		t.Errorf("negative size: %v", err)
	}
	full := errors.New("full")
	if _, err := s.StartUpload(".", "x", 1, 0, func() error { return full }); !errors.Is(err, full) {
		t.Errorf("beforeCreate error not returned: %v", err)
	}
}

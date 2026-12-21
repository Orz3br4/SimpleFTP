package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"simpleftp/internal/auth"
	"simpleftp/internal/storage"
)

type startResp struct {
	storage.UploadStatus
	Error string `json:"error"`
}

func startUpload(t *testing.T, ts *httptest.Server, name string, size, mtime int64) (int, startResp) {
	t.Helper()
	body := fmt.Sprintf(`{"path":"","name":%q,"size":%d,"lastModified":%d}`, name, size, mtime)
	resp, err := http.Post(ts.URL+"/api/uploads", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out startResp
	json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func putChunk(t *testing.T, ts *httptest.Server, id string, i int, data []byte, crc string) int {
	t.Helper()
	req, _ := http.NewRequest("PUT", fmt.Sprintf("%s/api/uploads/%s/chunks/%d", ts.URL, id, i), bytes.NewReader(data))
	if crc != "" {
		req.Header.Set("X-Chunk-CRC32", crc)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func crcHex(b []byte) string { return fmt.Sprintf("%08x", crc32.ChecksumIEEE(b)) }

func TestChunkedUploadAPI(t *testing.T) {
	ts := newTestServer(t, Options{})
	data := bytes.Repeat([]byte("0123456789abcdef"), (storage.ChunkSize+1000)/16)
	chunks := [][]byte{data[:storage.ChunkSize], data[storage.ChunkSize:]}

	code, st := startUpload(t, ts, "影片.mov", int64(len(data)), 99)
	if code != http.StatusCreated || st.TotalChunks != 2 || st.ChunkSize != storage.ChunkSize {
		t.Fatalf("start: %d %+v", code, st)
	}

	// Corrupted chunk is rejected, good one accepted.
	if c := putChunk(t, ts, st.ID, 1, chunks[1], "deadbeef"); c != http.StatusUnprocessableEntity {
		t.Errorf("bad crc = %d", c)
	}
	if c := putChunk(t, ts, st.ID, 1, chunks[1], crcHex(chunks[1])); c != http.StatusNoContent {
		t.Fatalf("chunk 1 = %d", c)
	}

	// Completing early reports what is missing.
	resp, _ := http.Post(ts.URL+"/api/uploads/"+st.ID+"/complete", "application/json", nil)
	var inc map[string]any
	json.NewDecoder(resp.Body).Decode(&inc)
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict || fmt.Sprint(inc["missing"]) != "[0]" {
		t.Errorf("early complete = %d %v", resp.StatusCode, inc)
	}

	// Starting the same file again resumes it.
	code, again := startUpload(t, ts, "影片.mov", int64(len(data)), 99)
	if code != http.StatusOK || again.ID != st.ID || !again.Resumed || fmt.Sprint(again.Missing) != "[0]" {
		t.Fatalf("resume: %d %+v", code, again)
	}

	if c := putChunk(t, ts, st.ID, 0, chunks[0], ""); c != http.StatusNoContent {
		t.Fatalf("chunk 0 = %d", c)
	}
	resp, _ = http.Post(ts.URL+"/api/uploads/"+st.ID+"/complete", "application/json", nil)
	var done map[string]any
	json.NewDecoder(resp.Body).Decode(&done)
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated || done["name"] != "影片.mov" {
		t.Fatalf("complete = %d %v", resp.StatusCode, done)
	}

	r, _ := http.Get(ts.URL + "/api/download/" + url.PathEscape("影片.mov"))
	got, _ := io.ReadAll(r.Body)
	r.Body.Close()
	if !bytes.Equal(got, data) {
		t.Fatalf("downloaded %d bytes, want %d", len(got), len(data))
	}

	// The upload is gone now.
	r, _ = http.Get(ts.URL + "/api/uploads/" + st.ID)
	r.Body.Close()
	if r.StatusCode != http.StatusNotFound {
		t.Errorf("state after complete = %d", r.StatusCode)
	}
}

func TestChunkedUploadLimits(t *testing.T) {
	ts := newTestServer(t, Options{
		MaxUploadBytes: 1 << 30,
		MinFreeBytes:   100,
		FreeSpace:      func() (uint64, error) { return 1000, nil },
	})
	if code, _ := startUpload(t, ts, "huge", 2<<30, 0); code != http.StatusRequestEntityTooLarge {
		t.Errorf("over max = %d", code)
	}
	if code, out := startUpload(t, ts, "big", 901, 0); code != http.StatusInsufficientStorage {
		t.Errorf("over free space = %d %+v", code, out)
	}
	code, st := startUpload(t, ts, "ok", 900, 0)
	if code != http.StatusCreated {
		t.Fatalf("fits = %d", code)
	}
	if c := putChunk(t, ts, st.ID, 0, make([]byte, 899), ""); c != http.StatusBadRequest {
		t.Errorf("short chunk = %d", c)
	}
	if c := putChunk(t, ts, st.ID, 5, make([]byte, 1), ""); c != http.StatusBadRequest {
		t.Errorf("bad index = %d", c)
	}
	if c := putChunk(t, ts, "zz", 0, nil, ""); c != http.StatusNotFound {
		t.Errorf("bad id = %d", c)
	}

	req, _ := http.NewRequest("DELETE", ts.URL+"/api/uploads/"+st.ID, nil)
	if c := status(t, http.DefaultClient, req); c != http.StatusNoContent {
		t.Errorf("cancel = %d", c)
	}
	if c := putChunk(t, ts, st.ID, 0, make([]byte, 900), ""); c != http.StatusNotFound {
		t.Errorf("chunk after cancel = %d", c)
	}
}

func TestChunkedRequiresAuth(t *testing.T) {
	ts := newTestServer(t, Options{Auth: auth.New("123456")})
	if code, _ := startUpload(t, ts, "x", 1, 0); code != http.StatusUnauthorized {
		t.Errorf("start without login = %d", code)
	}
	if c := putChunk(t, ts, "0123456789abcdef0123456789abcdef", 0, []byte("x"), ""); c != http.StatusUnauthorized {
		t.Errorf("chunk without login = %d", c)
	}
}

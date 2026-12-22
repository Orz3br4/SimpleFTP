package server

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"simpleftp/internal/storage"
)

func newTestServer(t *testing.T, opts Options) *httptest.Server {
	t.Helper()
	store, err := storage.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	if opts.Links == nil {
		opts.Links = func() []Link { return []Link{{"http://192.168.1.10:8000", "Wi-Fi"}} }
	}
	ts := httptest.NewServer(New(store, opts))
	t.Cleanup(ts.Close)
	return ts
}

func upload(t *testing.T, ts *httptest.Server, dir, name string, data []byte) (*http.Response, map[string]any) {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, _ := mw.CreateFormFile("file", name)
	fw.Write(data)
	mw.Close()
	resp, err := http.Post(ts.URL+"/api/upload?path="+url.QueryEscape(dir), mw.FormDataContentType(), &body)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	json.NewDecoder(resp.Body).Decode(&out)
	return resp, out
}

func TestUploadListDownload(t *testing.T) {
	ts := newTestServer(t, Options{})
	content := []byte(strings.Repeat("0123456789", 1000))
	name := "測試 檔案.txt"

	resp, out := upload(t, ts, "", name, content)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("upload status %d: %v", resp.StatusCode, out)
	}
	files := out["files"].([]any)
	if got := files[0].(map[string]any)["name"]; got != name {
		t.Errorf("saved as %v", got)
	}

	// list
	r, err := http.Get(ts.URL + "/api/files")
	if err != nil {
		t.Fatal(err)
	}
	var listing struct {
		Entries []storage.Entry `json:"entries"`
	}
	json.NewDecoder(r.Body).Decode(&listing)
	r.Body.Close()
	if len(listing.Entries) != 1 || listing.Entries[0].Name != name || listing.Entries[0].Size != int64(len(content)) {
		t.Fatalf("listing = %+v", listing.Entries)
	}

	// download (path segments URL-encoded, as the web UI does)
	dl := ts.URL + "/api/download/" + url.PathEscape(name)
	r, err = http.Get(dl)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(r.Body)
	r.Body.Close()
	if r.StatusCode != 200 || !bytes.Equal(got, content) {
		t.Fatalf("download status %d, %d bytes", r.StatusCode, len(got))
	}
	cd := r.Header.Get("Content-Disposition")
	if !strings.Contains(cd, "filename*=UTF-8''%E6%B8%AC%E8%A9%A6%20%E6%AA%94%E6%A1%88.txt") {
		t.Errorf("Content-Disposition = %q", cd)
	}

	// resumable download via Range
	req, _ := http.NewRequest("GET", dl, nil)
	req.Header.Set("Range", "bytes=10-19")
	r, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	part, _ := io.ReadAll(r.Body)
	r.Body.Close()
	if r.StatusCode != http.StatusPartialContent || string(part) != "0123456789" {
		t.Errorf("range: status %d body %q", r.StatusCode, part)
	}
}

func TestUploadDuplicateGetsNewName(t *testing.T) {
	ts := newTestServer(t, Options{})
	upload(t, ts, "", "a.txt", []byte("1"))
	_, out := upload(t, ts, "", "a.txt", []byte("2"))
	if got := out["files"].([]any)[0].(map[string]any)["name"]; got != "a (1).txt" {
		t.Errorf("second upload saved as %v", got)
	}
}

func TestUploadTooLarge(t *testing.T) {
	ts := newTestServer(t, Options{MaxUploadBytes: 100})
	resp, _ := upload(t, ts, "", "ok.bin", make([]byte, 100))
	if resp.StatusCode != http.StatusCreated {
		t.Errorf("file at the limit rejected: %d", resp.StatusCode)
	}
	resp, _ = upload(t, ts, "", "big.bin", make([]byte, 101))
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Errorf("status = %d; want 413", resp.StatusCode)
	}
}

func TestPathTraversalRejected(t *testing.T) {
	ts := newTestServer(t, Options{})
	for _, u := range []string{
		"/api/files?path=..",
		"/api/files?path=" + url.QueryEscape("../../"),
		"/api/files?path=.simpleftp-tmp",
		"/api/download/..%2F..%2Fwindows%2Fwin.ini",
		"/api/download/.simpleftp-tmp/x",
		"/api/download/C:%2FWindows%2Fwin.ini",
	} {
		r, err := http.Get(ts.URL + u)
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		if r.StatusCode == 200 {
			t.Errorf("%s returned 200", u)
		}
	}
	resp, _ := upload(t, ts, "../", "x.txt", []byte("x"))
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("upload to ../ status = %d", resp.StatusCode)
	}
}

func TestStaticAndQR(t *testing.T) {
	ts := newTestServer(t, Options{})
	for path, ctype := range map[string]string{"/": "text/html", "/app.js": "javascript", "/style.css": "text/css", "/api/qr.png?url=http://192.168.1.10:8000": "image/png"} {
		r, err := http.Get(ts.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		if r.StatusCode != 200 || !strings.Contains(r.Header.Get("Content-Type"), ctype) {
			t.Errorf("%s: status %d type %q", path, r.StatusCode, r.Header.Get("Content-Type"))
		}
	}
	r, _ := http.Get(ts.URL + "/api/qr.png?url=http://evil.example")
	r.Body.Close()
	if r.StatusCode != 404 {
		t.Errorf("qr for a foreign address: status %d", r.StatusCode)
	}
}

func TestContentDisposition(t *testing.T) {
	got := contentDisposition(`a "b".txt`)
	want := `attachment; filename="a _b_.txt"; filename*=UTF-8''a%20%22b%22.txt`
	if got != want {
		t.Errorf("got %s", got)
	}
}

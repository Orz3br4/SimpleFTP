package client

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"simpleftp/internal/auth"
	"simpleftp/internal/server"
	"simpleftp/internal/storage"
)

const testPIN = "246810"

// newHost runs the real server; wrap may interfere with requests.
func newHost(t *testing.T, wrap func(http.Handler) http.Handler) (dir string, ts *httptest.Server) {
	t.Helper()
	dir = t.TempDir()
	store, err := storage.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	h := server.New(store, server.Options{Auth: auth.New(testPIN)})
	if wrap != nil {
		h = wrap(h)
	}
	ts = httptest.NewServer(h)
	t.Cleanup(ts.Close)
	return dir, ts
}

func login(t *testing.T, base string) *Client {
	t.Helper()
	c := New(base, "")
	c.retryBase = time.Millisecond
	t.Cleanup(c.hc.CloseIdleConnections)
	if need, err := c.AuthRequired(t.Context()); err != nil || !need {
		t.Fatalf("AuthRequired = %v, %v", need, err)
	}
	if err := c.Login(t.Context(), testPIN); err != nil {
		t.Fatal(err)
	}
	return c
}

func randomFile(t *testing.T, name string, size int) (string, []byte) {
	t.Helper()
	b := make([]byte, size)
	rand.Read(b)
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return p, b
}

func TestUploadListDownload(t *testing.T) {
	dir, ts := newHost(t, nil)
	os.Mkdir(filepath.Join(dir, "子 資料夾"), 0o755)
	c := login(t, ts.URL)
	for _, size := range []int{0, 10, storage.ChunkSize, 3*storage.ChunkSize + 5} {
		src, want := randomFile(t, "照片 #1 100%.bin", size)
		var last int64
		res, err := c.Upload(t.Context(), src, `\子 資料夾\`, func(done, _ int64) { last = done })
		if err != nil {
			t.Fatalf("size %d: %v", size, err)
		}
		if last != int64(size) {
			t.Errorf("size %d: progress ended at %d", size, last)
		}
		target := filepath.Join(t.TempDir(), "out")
		if _, err := c.Download(t.Context(), "/子 資料夾/"+res.Name, target, nil); err != nil {
			t.Fatal(err)
		}
		if got, _ := os.ReadFile(target); !bytes.Equal(got, want) {
			t.Errorf("size %d: content differs", size)
		}
		if _, err := c.Download(t.Context(), "子 資料夾/"+res.Name, target, nil); err == nil {
			t.Error("overwrote an existing file")
		}
	}
	entries, err := c.List(t.Context(), "子 資料夾")
	if err != nil || len(entries) != 4 {
		t.Errorf("entries %v, %v", entries, err)
	}
}

func TestDownloadMissingLeavesNothing(t *testing.T) {
	_, ts := newHost(t, nil)
	c := login(t, ts.URL)
	dir := t.TempDir()
	_, err := c.Download(t.Context(), "nope.txt", filepath.Join(dir, "x"), nil)
	var api *APIError
	if !errors.As(err, &api) || api.Status != 404 {
		t.Errorf("err %v", err)
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Errorf("left %v", left)
	}
}

func TestUploadRetriesAndResumes(t *testing.T) {
	var chunks, mode atomic.Int32
	dir, ts := newHost(t, func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "PUT" {
				n := chunks.Add(1)
				if mode.Load() == 0 && n%2 == 1 || mode.Load() == 1 && n > 2 {
					panic(http.ErrAbortHandler) // connection drops
				}
			}
			h.ServeHTTP(w, r)
		})
	})
	c := login(t, ts.URL)

	// Every other request fails: the upload still gets through.
	src, want := randomFile(t, "a.bin", 4*storage.ChunkSize+1)
	if _, err := c.Upload(t.Context(), src, "", nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "a.bin")); !bytes.Equal(got, want) {
		t.Error("content differs")
	}

	// The network goes away for good after two chunks; later, with a new
	// session, only the rest is sent.
	mode.Store(1)
	chunks.Store(0)
	src, want = randomFile(t, "b.bin", 4*storage.ChunkSize)
	if _, err := c.Upload(t.Context(), src, "", nil); err == nil {
		t.Fatal("upload should have failed")
	}
	mode.Store(2)
	chunks.Store(0)
	res, err := login(t, ts.URL).Upload(t.Context(), src, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Resumed != 2*storage.ChunkSize || chunks.Load() != 2 {
		t.Errorf("resumed %d bytes, sent %d chunks", res.Resumed, chunks.Load())
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "b.bin")); !bytes.Equal(got, want) {
		t.Error("content differs after resuming")
	}
}

func TestUploadCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	_, ts := newHost(t, func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "PUT" {
				cancel()
			}
			h.ServeHTTP(w, r)
		})
	})
	src, _ := randomFile(t, "a.bin", 100)
	if _, err := login(t, ts.URL).Upload(ctx, src, "", nil); !errors.Is(err, context.Canceled) {
		t.Errorf("err %v", err)
	}
}

func TestWrongPIN(t *testing.T) {
	_, ts := newHost(t, nil)
	err := New(ts.URL, "").Login(t.Context(), "000000")
	var api *APIError
	if !errors.As(err, &api) || api.Status != 401 || !strings.Contains(api.Message, "PIN") {
		t.Errorf("err %v", err)
	}
}

func TestIgnoresProxy(t *testing.T) {
	if New("http://192.168.1.10:8000", "").hc.Transport.(*http.Transport).Proxy != nil {
		t.Error("the PIN must not go through a proxy")
	}
}

func TestNotSimpleFTP(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("<html>")) }))
	defer ts.Close()
	if _, err := New(ts.URL, "").AuthRequired(t.Context()); err == nil || !strings.Contains(err.Error(), "不是 SimpleFTP") {
		t.Errorf("err %v", err)
	}
}

func TestCertificatePinning(t *testing.T) {
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"authRequired":false}`))
	}))
	defer ts.Close()
	ts.Config.ErrorLog = nil

	_, err := New(ts.URL, "").AuthRequired(t.Context())
	var ce *CertError
	if !errors.As(err, &ce) {
		t.Fatalf("self-signed certificate accepted: %v", err)
	}
	if _, err := New(ts.URL, strings.Repeat("00", 32)).AuthRequired(t.Context()); !errors.As(err, new(*CertError)) {
		t.Errorf("wrong fingerprint accepted: %v", err)
	}
	// As the host prints it: lower or upper case, with colons.
	var colons []string
	for i := 0; i < len(ce.Fingerprint); i += 2 {
		colons = append(colons, ce.Fingerprint[i:i+2])
	}
	if _, err := New(ts.URL, strings.ToLower(strings.Join(colons, ":"))).AuthRequired(t.Context()); err != nil {
		t.Errorf("confirmed fingerprint refused: %v", err)
	}
}

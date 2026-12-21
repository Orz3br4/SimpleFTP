package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"simpleftp/internal/auth"
	"simpleftp/internal/hub"
	"simpleftp/internal/storage"
)

type wsPeer struct {
	t    *testing.T
	conn *websocket.Conn
	key  string
	me   hub.Device
}

func dialPeer(t *testing.T, ts *httptest.Server, key, name string, header http.Header) *wsPeer {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(ts.URL, "http")+"/api/ws", &websocket.DialOptions{HTTPHeader: header})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.CloseNow() })
	p := &wsPeer{t: t, conn: conn, key: key}
	if err := wsjson.Write(ctx, conn, map[string]any{"type": "hello", "key": key, "name": name}); err != nil {
		t.Fatal(err)
	}
	var w struct {
		Type string     `json:"type"`
		You  hub.Device `json:"you"`
	}
	if err := wsjson.Read(ctx, conn, &w); err != nil || w.Type != "welcome" {
		t.Fatalf("welcome: %v %v", w, err)
	}
	p.me = w.You
	return p
}

// next returns the next event of the given type that satisfies ok (nil = any).
func (p *wsPeer) next(typ string, ok func(map[string]any) bool) map[string]any {
	p.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for {
		var m map[string]any
		if err := wsjson.Read(ctx, p.conn, &m); err != nil {
			p.t.Fatalf("waiting for %q: %v", typ, err)
		}
		if m["type"] == typ && (ok == nil || ok(m)) {
			return m
		}
	}
}

func transferState(st hub.State) func(map[string]any) bool {
	return func(m map[string]any) bool { return m["transfer"].(map[string]any)["state"] == string(st) }
}

func (p *wsPeer) post(ts *httptest.Server, path string, body any) (int, map[string]any) {
	p.t.Helper()
	data, _ := json.Marshal(body)
	req, _ := http.NewRequest("POST", ts.URL+path, bytes.NewReader(data))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(deviceKeyHeader, p.key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		p.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

const (
	testKeyA = "senderkey-0123456789"
	testKeyB = "receiverkey-01234567"
)

// sendOneFile runs a transfer of content from a to b up to the point where
// b may download it, and returns the transfer ID and b's download token.
func sendOneFile(t *testing.T, ts *httptest.Server, a, b *wsPeer, name string, content []byte) (string, string) {
	t.Helper()
	code, v := a.post(ts, "/api/transfers", map[string]any{
		"to": b.me.ID, "files": []map[string]any{{"name": name, "size": len(content)}},
	})
	if code != http.StatusCreated {
		t.Fatalf("create: %d %v", code, v)
	}
	id := v["id"].(string)
	if v["token"] != nil {
		t.Error("sender got the download token")
	}

	req := b.next("transfer", transferState(hub.Pending))["transfer"].(map[string]any)
	token := req["token"].(string)
	if code, out := b.post(ts, "/api/transfers/"+id+"/accept", nil); code != http.StatusOK {
		t.Fatalf("accept: %d %v", code, out)
	}
	a.next("transfer", transferState(hub.Accepted))

	// The receiver may not upload in the sender's place.
	if code, _ := b.post(ts, fmt.Sprintf("/api/transfers/%s/files/0/upload", id), nil); code != http.StatusForbidden {
		t.Errorf("receiver upload: %d", code)
	}
	code, st := a.post(ts, fmt.Sprintf("/api/transfers/%s/files/0/upload", id), map[string]any{"lastModified": 1})
	if code != http.StatusOK {
		t.Fatalf("upload start: %d %v", code, st)
	}
	uid := st["id"].(string)
	chunk := int(st["chunkSize"].(float64))
	for i := 0; i*chunk < len(content); i++ {
		part := content[i*chunk : min((i+1)*chunk, len(content))]
		if c := putChunk(t, ts, uid, i, part, crcHex(part)); c != http.StatusNoContent {
			t.Fatalf("chunk %d: %d", i, c)
		}
	}
	resp, err := http.Post(ts.URL+"/api/uploads/"+uid+"/complete", "application/json", nil)
	if err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("complete: %v %v", resp.Status, err)
	}
	resp.Body.Close()

	b.next("transfer", func(m map[string]any) bool {
		return m["transfer"].(map[string]any)["files"].([]any)[0].(map[string]any)["ready"] == true
	})
	return id, token
}

func TestTransferEndToEnd(t *testing.T) {
	ts := newTestServer(t, Options{})
	a := dialPeer(t, ts, testKeyA, "手機 A", nil)
	b := dialPeer(t, ts, testKeyB, "電腦 B", nil)
	a.next("devices", func(m map[string]any) bool { return len(m["devices"].([]any)) == 2 })

	content := bytes.Repeat([]byte("simpleftp "), 120_000) // 1.2 MB
	id, token := sendOneFile(t, ts, a, b, "相片.jpg", content)

	// The file is not in the shared folder.
	resp, _ := http.Get(ts.URL + "/api/files")
	var list struct{ Entries []storage.Entry }
	json.NewDecoder(resp.Body).Decode(&list)
	resp.Body.Close()
	if len(list.Entries) != 0 {
		t.Errorf("transfer file showed up in the shared folder: %v", list.Entries)
	}

	dl := fmt.Sprintf("%s/api/transfers/%s/files/0", ts.URL, id)
	if resp, _ := http.Get(dl + "?t=wrong"); resp.StatusCode != http.StatusForbidden {
		t.Errorf("wrong token: %d", resp.StatusCode)
	}

	// An interrupted download (a range that stops short) does not count as received...
	req, _ := http.NewRequest("GET", dl+"?t="+token, nil)
	req.Header.Set("Range", "bytes=0-99")
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusPartialContent {
		t.Fatalf("range: %v %v", resp.Status, err)
	}
	resp.Body.Close()

	// ...resuming it to the end does.
	req, _ = http.NewRequest("GET", dl+"?t="+token, nil)
	req.Header.Set("Range", "bytes=100-")
	resp, err = http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusPartialContent {
		t.Fatalf("resume: %v %v", resp.Status, err)
	}
	rest, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !bytes.Equal(rest, content[100:]) {
		t.Fatal("downloaded bytes differ")
	}
	if cd := resp.Header.Get("Content-Disposition"); !strings.Contains(cd, "filename*=UTF-8''%E7%9B%B8") {
		t.Errorf("Content-Disposition = %q", cd)
	}

	done := a.next("transfer", transferState(hub.Done))["transfer"].(map[string]any)
	if f := done["files"].([]any)[0].(map[string]any); f["delivered"] != true {
		t.Errorf("file not marked delivered: %v", f)
	}
}

func TestTransferCancelRemovesFiles(t *testing.T) {
	dir := t.TempDir()
	store, err := storage.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ts := httptest.NewServer(New(store, Options{}))
	defer ts.Close()

	a := dialPeer(t, ts, testKeyA, "A", nil)
	b := dialPeer(t, ts, testKeyB, "B", nil)
	id, _ := sendOneFile(t, ts, a, b, "x.bin", []byte("hello"))

	if _, _, err := store.OpenTransferFile(id, 0, "x.bin"); err != nil {
		t.Fatalf("stored file missing: %v", err)
	}
	if code, _ := b.post(ts, "/api/transfers/"+id+"/cancel", nil); code != http.StatusOK {
		t.Fatalf("cancel: %d", code)
	}
	a.next("transfer", transferState(hub.Cancelled))
	if _, _, err := store.OpenTransferFile(id, 0, "x.bin"); err == nil {
		t.Error("file still there after cancel")
	}
	if code, _ := a.post(ts, "/api/transfers/"+id+"/cancel", nil); code != http.StatusConflict {
		t.Errorf("second cancel: %d", code)
	}
}

func TestTransferChecks(t *testing.T) {
	ts := newTestServer(t, Options{MaxUploadBytes: 100, FreeSpace: func() (uint64, error) { return 1 << 30, nil }})
	a := dialPeer(t, ts, testKeyA, "A", nil)
	b := dialPeer(t, ts, testKeyB, "B", nil)

	one := func(size int) any { return []map[string]any{{"name": "f", "size": size}} }
	if code, _ := a.post(ts, "/api/transfers", map[string]any{"to": b.me.ID, "files": one(101)}); code != http.StatusRequestEntityTooLarge {
		t.Errorf("too large: %d", code)
	}
	if code, _ := a.post(ts, "/api/transfers", map[string]any{"to": a.me.ID, "files": one(1)}); code != http.StatusBadRequest {
		t.Errorf("to self: %d", code)
	}
	if code, _ := a.post(ts, "/api/transfers", map[string]any{"to": "0123456789abcdef", "files": one(1)}); code != http.StatusConflict {
		t.Errorf("to offline device: %d", code)
	}
	// Without a connected page (or with a key nobody connected with) nothing can be sent.
	stranger := &wsPeer{t: t, key: "strangerkey-0123456789"}
	if code, _ := stranger.post(ts, "/api/transfers", map[string]any{"to": b.me.ID, "files": one(1)}); code != http.StatusBadRequest {
		t.Errorf("unconnected sender: %d", code)
	}

	tiny := newTestServer(t, Options{MinFreeBytes: 10, FreeSpace: func() (uint64, error) { return 50, nil }})
	a2 := dialPeer(t, tiny, testKeyA, "A", nil)
	b2 := dialPeer(t, tiny, testKeyB, "B", nil)
	if code, _ := a2.post(tiny, "/api/transfers", map[string]any{"to": b2.me.ID, "files": one(45)}); code != http.StatusInsufficientStorage {
		t.Errorf("no space: %d", code)
	}
}

func TestFilesChangedEvent(t *testing.T) {
	ts := newTestServer(t, Options{})
	a := dialPeer(t, ts, testKeyA, "A", nil)

	if resp, _ := upload(t, ts, "", "new.txt", []byte("hi")); resp.StatusCode != http.StatusCreated {
		t.Fatal(resp.Status)
	}
	m := a.next("files_changed", nil)
	if m["path"] != "" || m["name"] != "new.txt" {
		t.Errorf("event = %v", m)
	}

	// A chunked upload says who made it.
	body := `{"path":"","name":"b.txt","size":3,"lastModified":1}`
	req, _ := http.NewRequest("POST", ts.URL+"/api/uploads", strings.NewReader(body))
	req.Header.Set(deviceKeyHeader, testKeyA)
	resp, _ := http.DefaultClient.Do(req)
	var st startResp
	json.NewDecoder(resp.Body).Decode(&st)
	resp.Body.Close()
	putChunk(t, ts, st.ID, 0, []byte("abc"), "")
	req, _ = http.NewRequest("POST", ts.URL+"/api/uploads/"+st.ID+"/complete", nil)
	req.Header.Set(deviceKeyHeader, testKeyA)
	resp, _ = http.DefaultClient.Do(req)
	resp.Body.Close()
	m = a.next("files_changed", func(m map[string]any) bool { return m["name"] == "b.txt" })
	if m["byName"] != "A" {
		t.Errorf("event = %v", m)
	}
}

func TestWebSocketAuth(t *testing.T) {
	mgr := auth.New("123456")
	ts := newTestServer(t, Options{Auth: mgr})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	url := "ws" + strings.TrimPrefix(ts.URL, "http") + "/api/ws"

	if _, resp, err := websocket.Dial(ctx, url, nil); err == nil || resp == nil || resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("unauthenticated dial: %v", err)
	}

	token, _, _, err := mgr.Login("127.0.0.1", "123456")
	if err != nil {
		t.Fatal(err)
	}
	h := http.Header{"Authorization": {"Bearer " + token}}
	dialPeer(t, ts, testKeyA, "A", h)

	// Another web site may not open a connection with the user's cookie.
	h.Set("Origin", "http://evil.example")
	if _, _, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPHeader: h}); err == nil {
		t.Error("cross-origin dial accepted")
	}
}

func TestReachedEnd(t *testing.T) {
	mk := func(status int, cl, cr string, written int64) *countingWriter {
		c := &countingWriter{ResponseWriter: httptest.NewRecorder(), status: status, written: written}
		c.Header().Set("Content-Length", cl)
		if cr != "" {
			c.Header().Set("Content-Range", cr)
		}
		return c
	}
	tests := []struct {
		c    *countingWriter
		want bool
	}{
		{mk(200, "1000", "", 1000), true},
		{mk(200, "1000", "", 999), false},
		{mk(206, "900", "bytes 100-999/1000", 900), true},
		{mk(206, "100", "bytes 0-99/1000", 100), false},
		{mk(416, "0", "", 0), false},
	}
	for i, tt := range tests {
		if got := reachedEnd(tt.c, 1000); got != tt.want {
			t.Errorf("case %d: got %v", i, got)
		}
	}
}

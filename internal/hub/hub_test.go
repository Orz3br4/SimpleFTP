package hub

import (
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	uaIPhone  = "Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Mobile/15E148 Safari/604.1"
	uaAndroid = "Mozilla/5.0 (Linux; Android 15; Pixel 9) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Mobile Safari/537.36"
	uaWinEdge = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36 Edg/131.0.0.0"
	uaMac     = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Safari/605.1.15"
)

func TestGuessName(t *testing.T) {
	tests := []struct {
		ua    string
		touch bool
		name  string
		kind  string
	}{
		{uaIPhone, true, "iPhone", KindPhone},
		{uaAndroid, true, "Android 手機", KindPhone},
		{strings.Replace(uaAndroid, "Mobile ", "", 1), true, "Android 平板", KindTablet},
		{uaWinEdge, false, "Windows 電腦（Edge）", KindDesktop},
		{uaMac, false, "Mac（Safari）", KindDesktop},
		{uaMac, true, "iPad", KindTablet}, // iPadOS sends a Mac User-Agent
		{"curl/8.0", false, "電腦", KindDesktop},
	}
	for _, tt := range tests {
		name, kind := GuessName(tt.ua, tt.touch)
		if name != tt.name || kind != tt.kind {
			t.Errorf("GuessName(%q, %v) = %q, %q; want %q, %q", tt.ua, tt.touch, name, kind, tt.name, tt.kind)
		}
	}
}

func TestCleanName(t *testing.T) {
	tests := map[string]string{
		"  Oscar 的   iPhone ":   "Oscar 的 iPhone",
		"a\x00b\tc\nd":          "ab c d",
		"":                      "",
		"   ":                   "",
		strings.Repeat("長", 50): strings.Repeat("長", MaxNameRunes),
		"\u200b\u200b":          "",
		"bad\xffutf8":           "badutf8",
	}
	for in, want := range tests {
		if got := CleanName(in); got != want {
			t.Errorf("CleanName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestValidKey(t *testing.T) {
	if !ValidKey("abcdefghijklmnop") || !ValidKey("A-_0123456789xyzA-_") {
		t.Error("valid keys rejected")
	}
	for _, k := range []string{"", "short", strings.Repeat("a", 65), "has space in it here", "abcdefghijklmnop/"} {
		if ValidKey(k) {
			t.Errorf("ValidKey(%q) = true", k)
		}
	}
	if DeviceID("abcdefghijklmnop") == DeviceID("abcdefghijklmnoq") {
		t.Error("different keys give the same ID")
	}
}

// next returns the next message of the given type, skipping others.
func next(t *testing.T, c *Client, typ string) map[string]any {
	t.Helper()
	timeout := time.After(2 * time.Second)
	for {
		select {
		case data, ok := <-c.Messages():
			if !ok {
				t.Fatalf("client closed while waiting for %q", typ)
			}
			var m map[string]any
			if err := json.Unmarshal(data, &m); err != nil {
				t.Fatal(err)
			}
			if m["type"] == typ {
				return m
			}
		case <-timeout:
			t.Fatalf("no %q message", typ)
		}
	}
}

func join(t *testing.T, h *Hub, key, name, ua string) *Client {
	t.Helper()
	c, err := h.Join(Hello{Key: key, Name: name}, ua)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

const (
	keyA = "aaaaaaaaaaaaaaaaaaaa"
	keyB = "bbbbbbbbbbbbbbbbbbbb"
	keyC = "cccccccccccccccccccc"
)

func TestJoinRenameAndDevices(t *testing.T) {
	h := New()
	defer h.Close()

	if _, err := h.Join(Hello{Key: "bad"}, uaIPhone); !errors.Is(err, ErrBadKey) {
		t.Fatalf("bad key: %v", err)
	}

	a := join(t, h, keyA, "", uaIPhone)
	w := next(t, a, "welcome")
	if you := w["you"].(map[string]any); you["name"] != "iPhone" || you["id"] != DeviceID(keyA) {
		t.Fatalf("welcome you = %v", you)
	}

	// A second iPhone gets a distinct default name; A hears about it.
	b := join(t, h, keyB, "", uaIPhone)
	if you := next(t, b, "welcome")["you"].(map[string]any); you["name"] != "iPhone 2" {
		t.Errorf("second iPhone named %v", you["name"])
	}
	if devs := next(t, a, "devices")["devices"].([]any); len(devs) != 2 {
		t.Errorf("A sees %d devices", len(devs))
	}

	// A stored name is used as is.
	c := join(t, h, keyC, "客廳電腦", uaWinEdge)
	if you := next(t, c, "welcome")["you"].(map[string]any); you["name"] != "客廳電腦" {
		t.Errorf("custom name = %v", you["name"])
	}

	h.Rename(a, "  Oscar 的手機 ")
	if you := next(t, a, "you")["you"].(map[string]any); you["name"] != "Oscar 的手機" {
		t.Errorf("renamed to %v", you["name"])
	}
	if h.Name(DeviceID(keyA)) != "Oscar 的手機" {
		t.Error("hub did not keep the new name")
	}

	// A second tab of the same browser is the same device.
	a2 := join(t, h, keyA, "", uaIPhone)
	if you := next(t, a2, "welcome")["you"].(map[string]any); you["name"] != "Oscar 的手機" {
		t.Errorf("second tab name = %v", you["name"])
	}
	if n := len(h.Devices()); n != 3 {
		t.Errorf("%d devices, want 3", n)
	}
	h.Leave(a2)
	h.Leave(a)
	if !h.Online(DeviceID(keyA)) {
		t.Error("device dropped without grace period")
	}
	// Rejoining within the grace period keeps it.
	a = join(t, h, keyA, "", uaIPhone)
	if !h.Online(DeviceID(keyA)) {
		t.Error("device not online after rejoin")
	}
}

func TestSlowClientDropped(t *testing.T) {
	h := New()
	defer h.Close()
	a := join(t, h, keyA, "", uaIPhone)
	for i := 0; i < sendBuffer+10; i++ {
		h.FilesChanged("", "x", "")
	}
	n := 0
	for range a.Messages() { // must end: the channel was closed
		n++
	}
	if n != sendBuffer {
		t.Errorf("got %d messages before drop, want %d", n, sendBuffer)
	}
	h.Leave(a) // must not panic on the closed channel
}

type endLog struct {
	mu     sync.Mutex
	ends   map[string]State
	remove []string
}

func newHubWithLog() (*Hub, *endLog) {
	h := New()
	l := &endLog{ends: map[string]State{}}
	h.OnEnd = func(id string, s State) { l.mu.Lock(); l.ends[id] = s; l.mu.Unlock() }
	h.OnRemove = func(id string) { l.mu.Lock(); l.remove = append(l.remove, id); l.mu.Unlock() }
	return h, l
}

func (l *endLog) end(id string) State {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.ends[id]
}

func TestTransferFlow(t *testing.T) {
	h, log := newHubWithLog()
	defer h.Close()
	a := join(t, h, keyA, "A", uaIPhone)
	b := join(t, h, keyB, "B", uaWinEdge)
	join(t, h, keyC, "C", uaWinEdge)
	idA, idB, idC := DeviceID(keyA), DeviceID(keyB), DeviceID(keyC)

	if _, err := h.CreateTransfer(idA, idA, []FileSpec{{"x", 1}}); !errors.Is(err, ErrSelf) {
		t.Errorf("send to self: %v", err)
	}
	if _, err := h.CreateTransfer(idA, "0000000000000000", []FileSpec{{"x", 1}}); !errors.Is(err, ErrNoDevice) {
		t.Errorf("send to nobody: %v", err)
	}
	if _, err := h.CreateTransfer(idA, idB, nil); !errors.Is(err, ErrBadFiles) {
		t.Errorf("no files: %v", err)
	}

	v, err := h.CreateTransfer(idA, idB, []FileSpec{{"a.jpg", 10}, {"b.mp4", 20}})
	if err != nil {
		t.Fatal(err)
	}
	if v.Token != "" {
		t.Error("sender was given the download token")
	}
	req := next(t, b, "transfer")["transfer"].(map[string]any)
	if req["state"] != string(Pending) || req["token"] == "" || req["from"].(map[string]any)["name"] != "A" {
		t.Fatalf("receiver got %v", req)
	}
	token := req["token"].(string)

	// Only the receiver may answer; nobody may upload before that.
	if _, err := h.Respond(v.ID, idA, true); !errors.Is(err, ErrForbidden) {
		t.Errorf("sender accepted: %v", err)
	}
	if _, err := h.UploadSpec(v.ID, idA, 0); !errors.Is(err, ErrState) {
		t.Errorf("upload before accept: %v", err)
	}
	if _, err := h.Cancel(v.ID, idC); !errors.Is(err, ErrForbidden) {
		t.Errorf("outsider cancelled: %v", err)
	}

	if _, err := h.Respond(v.ID, idB, true); err != nil {
		t.Fatal(err)
	}
	if st := next(t, a, "transfer")["transfer"].(map[string]any)["state"]; st != string(Pending) {
		// first event A sees is its own creation
		t.Fatalf("A first saw %v", st)
	}
	if st := next(t, a, "transfer")["transfer"].(map[string]any)["state"]; st != string(Accepted) {
		t.Fatalf("A then saw %v", st)
	}
	if _, err := h.Respond(v.ID, idB, true); !errors.Is(err, ErrState) {
		t.Errorf("accepted twice: %v", err)
	}

	if _, err := h.UploadSpec(v.ID, idB, 0); !errors.Is(err, ErrForbidden) {
		t.Errorf("receiver uploading: %v", err)
	}
	spec, err := h.UploadSpec(v.ID, idA, 1)
	if err != nil || spec.Name != "b.mp4" || spec.Size != 20 {
		t.Fatalf("UploadSpec = %v, %v", spec, err)
	}
	if _, _, err := h.Download(v.ID, 0, token); !errors.Is(err, ErrState) {
		t.Errorf("download before ready: %v", err)
	}

	h.FileReady(v.ID, 0, "a.jpg")
	h.FileReady(v.ID, 1, "b (1).mp4")
	if _, _, err := h.Download(v.ID, 0, "wrong"); !errors.Is(err, ErrForbidden) {
		t.Errorf("download with wrong token: %v", err)
	}
	stored, name, err := h.Download(v.ID, 1, token)
	if err != nil || stored != "b (1).mp4" || name != "b.mp4" {
		t.Fatalf("Download = %q, %q, %v", stored, name, err)
	}
	if _, err := h.UploadSpec(v.ID, idA, 0); !errors.Is(err, ErrState) {
		t.Errorf("re-upload of a ready file: %v", err)
	}

	h.Delivered(v.ID, 0)
	if s := log.end(v.ID); s != "" {
		t.Fatalf("ended after one of two files: %v", s)
	}
	h.Delivered(v.ID, 1)
	if s := log.end(v.ID); s != Done {
		t.Fatalf("end state %q, want done", s)
	}
	if _, err := h.Cancel(v.ID, idA); !errors.Is(err, ErrState) {
		t.Errorf("cancel after done: %v", err)
	}
	// Downloading again shortly after is still possible.
	if _, _, err := h.Download(v.ID, 0, token); err != nil {
		t.Errorf("download after done: %v", err)
	}
}

func TestTransferDeclineCancelAndWelcome(t *testing.T) {
	h, log := newHubWithLog()
	defer h.Close()
	join(t, h, keyA, "A", uaIPhone)
	b := join(t, h, keyB, "B", uaWinEdge)
	idA, idB := DeviceID(keyA), DeviceID(keyB)

	v1, _ := h.CreateTransfer(idA, idB, []FileSpec{{"a", 1}})
	v2, _ := h.CreateTransfer(idA, idB, []FileSpec{{"b", 1}})

	// A page that reconnects sees its open transfers in the welcome.
	b2 := join(t, h, keyB, "", uaWinEdge)
	if ts := next(t, b2, "welcome")["transfers"].([]any); len(ts) != 2 {
		t.Errorf("welcome has %d transfers, want 2", len(ts))
	}
	_ = b

	if _, err := h.Respond(v1.ID, idB, false); err != nil {
		t.Fatal(err)
	}
	if s := log.end(v1.ID); s != Declined {
		t.Errorf("v1 ended %q", s)
	}
	h.Respond(v2.ID, idB, true)
	if _, err := h.Cancel(v2.ID, idB); err != nil {
		t.Fatal(err)
	}
	if s := log.end(v2.ID); s != Cancelled {
		t.Errorf("v2 ended %q", s)
	}
	if err := h.FileReady(v2.ID, 0, "b"); !errors.Is(err, ErrState) {
		t.Errorf("FileReady after cancel: %v", err)
	}
}

func TestSweep(t *testing.T) {
	h, log := newHubWithLog()
	defer h.Close()
	now := time.Now()
	h.mu.Lock()
	h.now = func() time.Time { return now }
	h.mu.Unlock()
	setNow := func(d time.Duration) { h.mu.Lock(); now = now.Add(d); h.mu.Unlock() }

	join(t, h, keyA, "A", uaIPhone)
	join(t, h, keyB, "B", uaWinEdge)
	idA, idB := DeviceID(keyA), DeviceID(keyB)

	pending, _ := h.CreateTransfer(idA, idB, []FileSpec{{"a", 1}})
	stalled, _ := h.CreateTransfer(idA, idB, []FileSpec{{"b", 1}})
	waiting, _ := h.CreateTransfer(idA, idB, []FileSpec{{"c", 1}})
	h.Respond(stalled.ID, idB, true)
	h.Respond(waiting.ID, idB, true)
	h.FileReady(waiting.ID, 0, "c")

	setNow(stallTTL + time.Minute) // past both pendingTTL and stallTTL
	h.Sweep()
	if log.end(pending.ID) != Expired {
		t.Error("unanswered transfer did not expire")
	}
	if log.end(stalled.ID) != Expired {
		t.Error("stalled upload did not expire")
	}
	if log.end(waiting.ID) != "" {
		t.Error("ready files expired too early")
	}

	setNow(lingerTTL + time.Minute)
	h.Sweep()
	log.mu.Lock()
	removed := len(log.remove)
	log.mu.Unlock()
	if removed != 2 {
		t.Errorf("%d transfers forgotten, want 2", removed)
	}

	setNow(unclaimedTTL)
	h.Sweep()
	if log.end(waiting.ID) != Expired {
		t.Error("unclaimed files did not expire")
	}
}

func TestTooManyTransfers(t *testing.T) {
	h := New()
	defer h.Close()
	join(t, h, keyA, "A", uaIPhone)
	join(t, h, keyB, "B", uaWinEdge)
	idA, idB := DeviceID(keyA), DeviceID(keyB)
	for i := 0; i < maxActivePerDevice; i++ {
		if _, err := h.CreateTransfer(idA, idB, []FileSpec{{"a", 1}}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.CreateTransfer(idA, idB, []FileSpec{{"a", 1}}); !errors.Is(err, ErrTooMany) {
		t.Errorf("over the limit: %v", err)
	}
}

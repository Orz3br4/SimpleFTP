package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"testing"

	"simpleftp/internal/auth"
)

func postPIN(t *testing.T, c *http.Client, ts *httptest.Server, pin string) (*http.Response, map[string]any) {
	t.Helper()
	resp, err := c.Post(ts.URL+"/api/auth", "application/json", strings.NewReader(`{"pin":"`+pin+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	json.NewDecoder(resp.Body).Decode(&out)
	return resp, out
}

func status(t *testing.T, c *http.Client, req *http.Request) int {
	t.Helper()
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func get(url string) *http.Request { r, _ := http.NewRequest("GET", url, nil); return r }

func TestAuthFlow(t *testing.T) {
	ts := newTestServer(t, Options{Auth: auth.New("123456")})
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar}

	// The page itself loads, the API does not.
	if s := status(t, c, get(ts.URL+"/")); s != 200 {
		t.Errorf("/ = %d", s)
	}
	for _, p := range []string{"/api/files", "/api/info", "/api/qr.png?url=http://192.168.1.10:8000", "/api/download/x.txt"} {
		if s := status(t, c, get(ts.URL+p)); s != http.StatusUnauthorized {
			t.Errorf("%s without login = %d; want 401", p, s)
		}
	}
	resp, _ := upload(t, ts, "", "x.txt", []byte("x"))
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("upload without login = %d", resp.StatusCode)
	}

	// Session state before login.
	r, _ := c.Get(ts.URL + "/api/session")
	var sess map[string]bool
	json.NewDecoder(r.Body).Decode(&sess)
	r.Body.Close()
	if !sess["authRequired"] || sess["authenticated"] {
		t.Errorf("session before login = %v", sess)
	}

	// Wrong PIN.
	resp, out := postPIN(t, c, ts, "000000")
	if resp.StatusCode != http.StatusUnauthorized || out["attemptsLeft"] != float64(auth.MaxFailures-1) {
		t.Errorf("wrong PIN: %d %v", resp.StatusCode, out)
	}

	// Right PIN: cookie is set with safe attributes.
	resp, out = postPIN(t, c, ts, "123456")
	if resp.StatusCode != 200 {
		t.Fatalf("login = %d %v", resp.StatusCode, out)
	}
	sc := resp.Header.Get("Set-Cookie")
	for _, attr := range []string{"HttpOnly", "SameSite=Strict", "Path=/"} {
		if !strings.Contains(sc, attr) {
			t.Errorf("cookie %q lacks %s", sc, attr)
		}
	}
	if strings.Contains(sc, "Secure") {
		t.Errorf("cookie must not be Secure over plain HTTP: %q", sc)
	}
	if s := status(t, c, get(ts.URL+"/api/files")); s != 200 {
		t.Errorf("files after login = %d", s)
	}

	// Bearer token works without the cookie.
	req := get(ts.URL + "/api/files")
	req.Header.Set("Authorization", "Bearer "+out["token"].(string))
	if s := status(t, http.DefaultClient, req); s != 200 {
		t.Errorf("bearer = %d", s)
	}

	// Logout ends the session.
	lr, _ := http.NewRequest("POST", ts.URL+"/api/logout", nil)
	if s := status(t, c, lr); s != 200 {
		t.Errorf("logout = %d", s)
	}
	req = get(ts.URL + "/api/files")
	req.Header.Set("Authorization", "Bearer "+out["token"].(string))
	if s := status(t, http.DefaultClient, req); s != http.StatusUnauthorized {
		t.Errorf("token still valid after logout: %d", s)
	}
}

func TestLoginLockout(t *testing.T) {
	ts := newTestServer(t, Options{Auth: auth.New("123456")})
	var resp *http.Response
	var out map[string]any
	for i := 0; i < auth.MaxFailures; i++ {
		resp, out = postPIN(t, http.DefaultClient, ts, "999999")
	}
	if resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") != "60" || out["retryAfter"] != float64(60) {
		t.Fatalf("lockout: %d Retry-After=%q %v", resp.StatusCode, resp.Header.Get("Retry-After"), out)
	}
	if resp, _ = postPIN(t, http.DefaultClient, ts, "123456"); resp.StatusCode != http.StatusTooManyRequests {
		t.Errorf("right PIN while locked = %d", resp.StatusCode)
	}
}

func TestCrossOriginPOSTBlocked(t *testing.T) {
	ts := newTestServer(t, Options{Auth: auth.New("123456")})
	req, _ := http.NewRequest("POST", ts.URL+"/api/auth", strings.NewReader(`{"pin":"123456"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://evil.example")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	if s := status(t, http.DefaultClient, req); s != http.StatusForbidden {
		t.Errorf("cross-site login = %d; want 403", s)
	}

	// Same-origin requests from the page still work.
	req, _ = http.NewRequest("POST", ts.URL+"/api/auth", strings.NewReader(`{"pin":"123456"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", ts.URL)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	if s := status(t, http.DefaultClient, req); s != 200 {
		t.Errorf("same-origin login = %d", s)
	}
}

func TestSecureCookieWithTLS(t *testing.T) {
	ts := newTestServer(t, Options{Auth: auth.New("1234"), Secure: true})
	resp, _ := postPIN(t, http.DefaultClient, ts, "1234")
	if !strings.Contains(resp.Header.Get("Set-Cookie"), "Secure") {
		t.Errorf("cookie not Secure: %q", resp.Header.Get("Set-Cookie"))
	}
}

func TestDiskSpaceCheck(t *testing.T) {
	ts := newTestServer(t, Options{
		MinFreeBytes: 500,
		FreeSpace:    func() (uint64, error) { return 1000, nil },
	})
	resp, out := upload(t, ts, "", "big.bin", make([]byte, 600))
	if resp.StatusCode != http.StatusInsufficientStorage {
		t.Errorf("upload over free space = %d %v; want 507", resp.StatusCode, out)
	}
	resp, _ = upload(t, ts, "", "small.bin", make([]byte, 100))
	if resp.StatusCode != http.StatusCreated {
		t.Errorf("small upload = %d", resp.StatusCode)
	}

	r, _ := http.Get(ts.URL + "/api/info")
	var info map[string]any
	json.NewDecoder(r.Body).Decode(&info)
	r.Body.Close()
	if info["freeBytes"] != float64(1000) || info["minFreeBytes"] != float64(500) {
		t.Errorf("info = %v", info)
	}
}

func TestOversizeRejectedBeforeReading(t *testing.T) {
	ts := newTestServer(t, Options{MaxUploadBytes: 100})
	resp, out := upload(t, ts, "", "huge.bin", bytes.Repeat([]byte("x"), 200<<10))
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Errorf("status = %d %v", resp.StatusCode, out)
	}
}

func TestPairingURL(t *testing.T) {
	if got := PairingURL("http://h:1", nil); got != "http://h:1" {
		t.Errorf("no auth: %s", got)
	}
	if got := PairingURL("http://h:1", auth.New("4321")); got != "http://h:1/#pin=4321" {
		t.Errorf("auth: %s", got)
	}
}

// Package client talks to a SimpleFTP host over its HTTP API, for the command
// line client.
package client

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// APIError is an error answer from the host.
type APIError struct {
	Status  int
	Message string
}

func (e *APIError) Error() string { return e.Message }

// CertError means the host's certificate is neither trusted by the system nor
// the one the user confirmed.
type CertError struct{ Fingerprint string }

func (e *CertError) Error() string { return "certificate not trusted: " + e.Fingerprint }

// Entry is a file or folder on the host.
type Entry struct {
	Name    string    `json:"name"`
	Size    int64     `json:"size"`
	ModTime time.Time `json:"modTime"`
	IsDir   bool      `json:"isDir"`
}

// Client is a connection to one host.
type Client struct {
	base  string
	hc    *http.Client
	token string
	// retryBase is the first wait before sending a failed chunk again.
	retryBase time.Duration
}

// New returns a client for the host at base, such as http://192.168.1.10:8000.
// fingerprint is the SHA-256 of a self-signed certificate to accept, or empty.
func New(base, fingerprint string) *Client {
	want := normalizeFingerprint(fingerprint)
	host := ""
	if u, err := url.Parse(base); err == nil {
		host = u.Hostname()
	}
	return &Client{
		base:      strings.TrimRight(base, "/"),
		retryBase: time.Second,
		hc: &http.Client{
			// The PIN and token are for this host only.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			Transport: &http.Transport{
				// Proxy stays unset on purpose: the host is on the local network,
				// which a company proxy cannot reach.
				DialContext:         (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
				TLSHandshakeTimeout: 10 * time.Second,
				MaxIdleConnsPerHost: chunkParallel,
				TLSClientConfig: &tls.Config{
					// Verified in VerifyConnection instead, which also accepts the
					// one certificate the user confirmed.
					InsecureSkipVerify: true,
					VerifyConnection:   func(cs tls.ConnectionState) error { return verify(cs, host, want) },
				},
			},
		},
	}
}

func normalizeFingerprint(s string) string {
	return strings.ToUpper(strings.NewReplacer(":", "", " ", "", "-", "").Replace(s))
}

// verify does what crypto/tls normally would for host, except for the pinned
// certificate. (cs.ServerName is no use here: it is empty for IP addresses.)
func verify(cs tls.ConnectionState, host, want string) error {
	leaf := cs.PeerCertificates[0]
	sum := sha256.Sum256(leaf.Raw)
	got := strings.ToUpper(hex.EncodeToString(sum[:]))
	if want != "" {
		if got == want {
			return nil
		}
		return &CertError{got}
	}
	pool := x509.NewCertPool()
	for _, c := range cs.PeerCertificates[1:] {
		pool.AddCert(c)
	}
	if _, err := leaf.Verify(x509.VerifyOptions{DNSName: host, Intermediates: pool}); err != nil {
		return &CertError{got}
	}
	return nil
}

// do sends a request and decodes a JSON answer into out (if not nil).
func (c *Client) do(ctx context.Context, method, path string, body io.Reader, hdr map[string]string, out any) error {
	resp, err := c.send(ctx, method, path, body, hdr)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if out == nil {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// send returns the response if its status is 2xx, else an *APIError.
func (c *Client) send(ctx context.Context, method, path string, body io.Reader, hdr map[string]string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return nil, err
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 == 2 {
		return resp, nil
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	var e struct {
		Error string `json:"error"`
	}
	json.Unmarshal(b, &e)
	switch {
	case e.Error != "":
	case strings.Contains(string(b), "HTTP request to an HTTPS server"):
		e.Error = "這台主機使用 HTTPS，請把網址改成 https:// 開頭"
	default:
		e.Error = fmt.Sprintf("主機回應 HTTP %d", resp.StatusCode)
	}
	return nil, &APIError{resp.StatusCode, e.Error}
}

func (c *Client) postJSON(ctx context.Context, path string, in, out any) error {
	b, err := json.Marshal(in)
	if err != nil {
		return err
	}
	return c.do(ctx, "POST", path, bytes.NewReader(b), map[string]string{"Content-Type": "application/json"}, out)
}

// AuthRequired asks whether the host wants a PIN.
func (c *Client) AuthRequired(ctx context.Context) (bool, error) {
	var s struct {
		AuthRequired *bool `json:"authRequired"`
	}
	if err := c.do(ctx, "GET", "/api/session", nil, nil, &s); err != nil {
		var syn *json.SyntaxError
		if errors.As(err, &syn) {
			return false, errors.New("這個網址不是 SimpleFTP 主機")
		}
		return false, err
	}
	if s.AuthRequired == nil {
		return false, errors.New("這個網址不是 SimpleFTP 主機")
	}
	return *s.AuthRequired, nil
}

// Login exchanges the PIN for a session.
func (c *Client) Login(ctx context.Context, pin string) error {
	var out struct {
		Token string `json:"token"`
	}
	if err := c.postJSON(ctx, "/api/auth", map[string]string{"pin": pin}, &out); err != nil {
		return err
	}
	c.token = out.Token
	return nil
}

// Logout ends the session, if there is one.
func (c *Client) Logout(ctx context.Context) {
	if c.token != "" {
		c.do(ctx, "POST", "/api/logout", nil, nil, nil)
		c.token = ""
	}
}

// List returns what is in a shared folder ("" is the top one).
func (c *Client) List(ctx context.Context, dir string) ([]Entry, error) {
	var out struct {
		Entries []Entry `json:"entries"`
	}
	err := c.do(ctx, "GET", "/api/files?path="+url.QueryEscape(CleanRemote(dir)), nil, nil, &out)
	return out.Entries, err
}

// CleanRemote accepts the ways people write a path on the host: with
// backslashes, or with slashes around it.
func CleanRemote(p string) string {
	return strings.Trim(strings.ReplaceAll(p, `\`, "/"), "/")
}

func escapePath(p string) string {
	segs := strings.Split(p, "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	return strings.Join(segs, "/")
}

// Download saves the remote file as target, which must not exist yet. The
// file only appears under that name once it is complete.
func (c *Client) Download(ctx context.Context, remote, target string, progress func(done, total int64)) (int64, error) {
	if _, err := os.Lstat(target); err == nil {
		return 0, fmt.Errorf("%s 已經存在", target)
	}
	resp, err := c.send(ctx, "GET", "/api/download/"+escapePath(CleanRemote(remote)), nil, nil)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	f, err := os.CreateTemp(filepath.Dir(target), ".simpleftp-*.part")
	if err != nil {
		return 0, err
	}
	defer os.Remove(f.Name()) // does nothing once renamed
	defer f.Close()
	n, err := io.Copy(f, &countingReader{r: resp.Body, total: resp.ContentLength, report: progress})
	if err != nil {
		return n, err
	}
	f.Chmod(0o644) // CreateTemp makes it private
	if err := f.Close(); err != nil {
		return n, err
	}
	if t, err := http.ParseTime(resp.Header.Get("Last-Modified")); err == nil {
		os.Chtimes(f.Name(), t, t)
	}
	return n, os.Rename(f.Name(), target)
}

type countingReader struct {
	r           io.Reader
	done, total int64
	report      func(done, total int64)
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.done += int64(n)
	if c.report != nil {
		c.report(c.done, c.total)
	}
	return n, err
}

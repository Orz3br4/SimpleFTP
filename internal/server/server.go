// Package server implements the HTTP API and serves the web UI.
package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/skip2/go-qrcode"

	"simpleftp/internal/auth"
	"simpleftp/internal/hub"
	"simpleftp/internal/storage"
	"simpleftp/web"
)

// Options configures the server.
type Options struct {
	// MaxUploadBytes limits the size of each uploaded file; 0 means no limit.
	MaxUploadBytes int64
	// MinFreeBytes is the disk space that must remain free after an upload.
	MinFreeBytes int64
	// FreeSpace reports free disk space; defaults to the store's volume.
	FreeSpace func() (uint64, error)
	// Links returns the addresses other devices can open right now, best
	// first. It is called per request, as the computer can change networks.
	Links   func() []Link
	Version string
	// Auth enables PIN pairing; nil means anyone on the network has access.
	Auth *auth.Manager
	// Secure marks cookies as HTTPS-only; set when serving over TLS.
	Secure bool
	// Hub pushes live events to the pages; New creates one if nil.
	Hub *hub.Hub
}

// Link is an address of this server and the network it is on.
type Link struct {
	URL   string `json:"url"`
	Label string `json:"label"`
}

type Server struct {
	store *storage.Store
	opts  Options
	mux   *http.ServeMux
	hub   *hub.Hub

	tmu    sync.Mutex
	tlinks map[string]transferLink // chunked upload ID -> transfer file
}

// New returns the HTTP handler for the whole application.
func New(store *storage.Store, opts Options) http.Handler {
	if opts.FreeSpace == nil {
		opts.FreeSpace = store.FreeSpace
	}
	if opts.Links == nil {
		opts.Links = func() []Link { return nil }
	}
	if opts.Hub == nil {
		opts.Hub = hub.New()
	}
	s := &Server{store: store, opts: opts, mux: http.NewServeMux(), hub: opts.Hub, tlinks: map[string]transferLink{}}
	s.mux.HandleFunc("GET /api/session", s.handleSession)
	s.mux.HandleFunc("POST /api/auth", s.handleLogin)
	s.mux.HandleFunc("POST /api/logout", s.handleLogout)
	s.mux.HandleFunc("GET /api/info", s.protect(s.handleInfo))
	s.mux.HandleFunc("GET /api/files", s.protect(s.handleList))
	s.mux.HandleFunc("POST /api/upload", s.protect(s.handleUpload))
	s.mux.HandleFunc("GET /api/download/{path...}", s.protect(s.handleDownload))
	s.mux.HandleFunc("GET /api/qr.png", s.protect(s.handleQR))
	s.registerChunked()
	s.registerTransfers()
	s.mux.Handle("GET /", noCache(http.FileServerFS(web.Static)))
	// Rejects cross-site POSTs (CSRF), using Sec-Fetch-Site / Origin.
	cop := http.NewCrossOriginProtection()
	return securityHeaders(cop.Handler(s.mux))
}

func securityHeaders(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hd := w.Header()
		hd.Set("X-Content-Type-Options", "nosniff")
		hd.Set("Referrer-Policy", "no-referrer")
		hd.Set("X-Frame-Options", "DENY")
		// connect-src names ws:// and wss:// explicitly: older Safari does not
		// count WebSockets to the same host as 'self'.
		hd.Set("Content-Security-Policy", fmt.Sprintf(
			"default-src 'self'; connect-src 'self' ws://%[1]s wss://%[1]s; img-src 'self' data:; style-src 'self'; script-src 'self'; frame-ancestors 'none'",
			r.Host))
		h.ServeHTTP(w, r)
	})
}

func noCache(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		h.ServeHTTP(w, r)
	})
}

func (s *Server) handleInfo(w http.ResponseWriter, r *http.Request) {
	info := map[string]any{
		"version":        s.opts.Version,
		"links":          s.opts.Links(),
		"maxUploadBytes": s.opts.MaxUploadBytes,
		"minFreeBytes":   s.opts.MinFreeBytes,
		"authRequired":   s.opts.Auth != nil,
	}
	if free, err := s.opts.FreeSpace(); err == nil {
		info["freeBytes"] = free
	}
	writeJSON(w, http.StatusOK, info)
}

// multipartSlack is generous room for multipart headers around one file.
const multipartSlack = 64 << 10

// checkSpace rejects an upload early, before any data is read, when the
// declared size is over the limit or would not fit on the disk.
func (s *Server) checkSpace(w http.ResponseWriter, r *http.Request) bool {
	if max := s.opts.MaxUploadBytes; max > 0 && r.ContentLength > max+multipartSlack {
		writeError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("檔案超過大小上限（%s）", humanSize(max)))
		return false
	}
	free, err := s.opts.FreeSpace()
	if err != nil {
		return true // cannot tell; the write itself will fail if the disk fills up
	}
	need := uint64(s.opts.MinFreeBytes)
	if r.ContentLength > 0 {
		need += uint64(r.ContentLength)
	}
	if free < need {
		log.Printf("[上傳拒絕] %s 磁碟空間不足（剩 %s）", r.RemoteAddr, humanSize(int64(free)))
		writeError(w, http.StatusInsufficientStorage, fmt.Sprintf("主機磁碟空間不足（剩餘 %s）", humanSize(int64(free))))
		return false
	}
	return true
}

func (s *Server) handleList(w http.ResponseWriter, r *http.Request) {
	rel, err := storage.CleanRel(r.URL.Query().Get("path"))
	if err != nil {
		s.fail(w, err)
		return
	}
	entries, err := s.store.List(rel)
	if err != nil {
		s.fail(w, err)
		return
	}
	if rel == "." {
		rel = ""
	}
	writeJSON(w, http.StatusOK, map[string]any{"path": rel, "entries": entries})
}

type savedFile struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
}

func (s *Server) handleUpload(w http.ResponseWriter, r *http.Request) {
	dir, err := storage.CleanRel(r.URL.Query().Get("path"))
	if err != nil {
		s.fail(w, err)
		return
	}
	if !s.checkSpace(w, r) {
		return
	}
	mr, err := r.MultipartReader()
	if err != nil {
		writeError(w, http.StatusBadRequest, "需要 multipart/form-data 上傳")
		return
	}
	start := time.Now()
	var saved []savedFile
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			writeError(w, http.StatusBadRequest, "上傳資料格式錯誤或連線中斷")
			return
		}
		if part.FileName() == "" {
			part.Close()
			continue
		}
		var src io.Reader = part
		if s.opts.MaxUploadBytes > 0 {
			src = &limitReader{r: part, n: s.opts.MaxUploadBytes}
		}
		name, n, err := s.store.Save(dir, part.FileName(), src)
		part.Close()
		if err != nil {
			if errors.Is(err, errTooLarge) {
				writeError(w, http.StatusRequestEntityTooLarge,
					fmt.Sprintf("檔案超過大小上限（%s）", humanSize(s.opts.MaxUploadBytes)))
				return
			}
			if storage.IsDiskFull(err) {
				log.Printf("[上傳失敗] %s %q: 磁碟已滿", r.RemoteAddr, part.FileName())
				writeError(w, http.StatusInsufficientStorage, "主機磁碟已滿")
				return
			}
			if errors.Is(err, storage.ErrNotFound) || errors.Is(err, storage.ErrNotDir) || errors.Is(err, storage.ErrInvalidPath) {
				s.fail(w, err)
				return
			}
			log.Printf("[上傳失敗] %s %q: %v", r.RemoteAddr, part.FileName(), err)
			writeError(w, http.StatusInternalServerError, "儲存檔案失敗或連線中斷")
			return
		}
		log.Printf("[上傳] %s -> %s (%s, %s)", r.RemoteAddr, joinRel(dir, name), humanSize(n), time.Since(start).Round(time.Millisecond))
		saved = append(saved, savedFile{Name: name, Size: n})
		s.hub.FilesChanged(eventDir(dir), name, deviceFrom(r))
	}
	if len(saved) == 0 {
		writeError(w, http.StatusBadRequest, "沒有收到任何檔案")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"files": saved})
}

func (s *Server) handleDownload(w http.ResponseWriter, r *http.Request) {
	rel, err := storage.CleanRel(r.PathValue("path"))
	if err != nil {
		s.fail(w, err)
		return
	}
	f, info, err := s.store.Open(rel)
	if err != nil {
		s.fail(w, err)
		return
	}
	defer f.Close()
	if r.Header.Get("Range") == "" {
		log.Printf("[下載] %s <- %s (%s)", r.RemoteAddr, rel, humanSize(info.Size()))
	}
	w.Header().Set("Content-Disposition", contentDisposition(info.Name()))
	// ServeContent handles Range requests (resumable downloads) and Content-Type.
	http.ServeContent(w, r, info.Name(), info.ModTime(), f)
}

func (s *Server) handleQR(w http.ResponseWriter, r *http.Request) {
	// Asked for by address, not position: the list may have changed since the
	// page read it. Only our own addresses are allowed, as the code has the PIN.
	want := r.URL.Query().Get("url")
	if !slices.ContainsFunc(s.opts.Links(), func(l Link) bool { return l.URL == want }) {
		writeError(w, http.StatusNotFound, "這個網址已經失效，請重新開啟連線視窗")
		return
	}
	png, err := qrcode.Encode(PairingURL(want, s.opts.Auth), qrcode.Medium, 320)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "產生 QR Code 失敗")
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(png)
}

// PairingURL is the address put in QR codes. With auth on it carries the PIN
// in the URL fragment, which browsers never send to the server or in Referer,
// so scanning the code logs the device in without typing the PIN.
func PairingURL(base string, a *auth.Manager) string {
	if a == nil {
		return base
	}
	return base + "/#pin=" + a.PIN()
}

func (s *Server) fail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, storage.ErrInvalidPath):
		writeError(w, http.StatusBadRequest, "路徑無效")
	case errors.Is(err, storage.ErrNotFound):
		writeError(w, http.StatusNotFound, "找不到檔案或資料夾")
	case errors.Is(err, storage.ErrIsDir):
		writeError(w, http.StatusBadRequest, "這是資料夾，不是檔案")
	case errors.Is(err, storage.ErrNotDir):
		writeError(w, http.StatusBadRequest, "這不是資料夾")
	default:
		log.Printf("[錯誤] %v", err)
		writeError(w, http.StatusInternalServerError, "伺服器內部錯誤")
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

var errTooLarge = errors.New("file too large")

// limitReader fails with errTooLarge once more than n bytes have been read.
type limitReader struct {
	r io.Reader
	n int64
}

func (l *limitReader) Read(p []byte) (int, error) {
	if l.n < 0 {
		return 0, errTooLarge
	}
	if int64(len(p)) > l.n+1 {
		p = p[:l.n+1]
	}
	n, err := l.r.Read(p)
	l.n -= int64(n)
	if l.n < 0 {
		return n, errTooLarge
	}
	return n, err
}

// contentDisposition builds an attachment header that keeps non-ASCII names
// (e.g. Chinese) intact in all modern browsers, per RFC 6266 / RFC 5987.
func contentDisposition(name string) string {
	var fallback strings.Builder
	for _, r := range name {
		if r < 0x20 || r > 0x7e || r == '"' || r == '\\' || r == '%' {
			fallback.WriteByte('_')
		} else {
			fallback.WriteRune(r)
		}
	}
	const attrChars = "!#$&+-.^_`|~"
	var enc strings.Builder
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte(attrChars, c) >= 0 {
			enc.WriteByte(c)
		} else {
			fmt.Fprintf(&enc, "%%%02X", c)
		}
	}
	return fmt.Sprintf(`attachment; filename="%s"; filename*=UTF-8''%s`, fallback.String(), enc.String())
}

// eventDir is a folder as the pages name it: "" for the top.
func eventDir(dir string) string {
	if dir == "." {
		return ""
	}
	return dir
}

func joinRel(dir, name string) string {
	if dir == "." {
		return name
	}
	return dir + "/" + name
}

func humanSize(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

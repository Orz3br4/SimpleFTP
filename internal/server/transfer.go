package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"simpleftp/internal/hub"
	"simpleftp/internal/storage"
)

// Device-to-device transfer API. The calling device identifies itself with
// the X-Device-Key header (the same key its page sent over /api/ws).
//
//	POST /api/transfers                       {to, files:[{name,size}]} -> transfer
//	POST /api/transfers/{id}/accept           receiver
//	POST /api/transfers/{id}/decline          receiver
//	POST /api/transfers/{id}/cancel           either side
//	POST /api/transfers/{id}/files/{i}/upload sender: start or resume a chunked
//	                                          upload of file i; continue with /api/uploads/...
//	GET  /api/transfers/{id}/files/{i}?t=     receiver: download file i

const deviceKeyHeader = "X-Device-Key"

// deliveredGrace keeps a downloaded file a little longer, in case the
// browser fetches it a second time (some download managers do).
const deliveredGrace = time.Minute

// transferLink ties a chunked upload to the transfer file it carries.
type transferLink struct {
	transfer string
	index    int
}

func (s *Server) registerTransfers() {
	s.mux.HandleFunc("GET /api/ws", s.protect(s.handleWS))
	s.mux.HandleFunc("POST /api/transfers", s.protect(s.handleTransferCreate))
	s.mux.HandleFunc("POST /api/transfers/{id}/accept", s.protect(s.handleTransferRespond(true)))
	s.mux.HandleFunc("POST /api/transfers/{id}/decline", s.protect(s.handleTransferRespond(false)))
	s.mux.HandleFunc("POST /api/transfers/{id}/cancel", s.protect(s.handleTransferCancel))
	s.mux.HandleFunc("POST /api/transfers/{id}/files/{index}/upload", s.protect(s.handleTransferUpload))
	s.mux.HandleFunc("GET /api/transfers/{id}/files/{index}", s.protect(s.handleTransferDownload))

	s.hub.OnEnd = s.transferEnded
	s.hub.OnRemove = func(id string) { s.store.RemoveTransfer(id) }
}

// deviceFrom returns the calling device's ID, or "" without a valid key.
func deviceFrom(r *http.Request) string {
	key := r.Header.Get(deviceKeyHeader)
	if !hub.ValidKey(key) {
		return ""
	}
	return hub.DeviceID(key)
}

func (s *Server) failTransfer(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, hub.ErrNoDevice):
		writeError(w, http.StatusConflict, "對方已離線")
	case errors.Is(err, hub.ErrSelf):
		writeError(w, http.StatusBadRequest, "不能傳給自己")
	case errors.Is(err, hub.ErrNoTransfer):
		writeError(w, http.StatusNotFound, "找不到這個傳輸（可能已結束或過期）")
	case errors.Is(err, hub.ErrForbidden):
		writeError(w, http.StatusForbidden, "這不是你的傳輸")
	case errors.Is(err, hub.ErrState):
		writeError(w, http.StatusConflict, "傳輸狀態已改變，無法執行")
	case errors.Is(err, hub.ErrTooMany):
		writeError(w, http.StatusTooManyRequests, "進行中的傳輸太多，請等其他傳輸完成")
	case errors.Is(err, hub.ErrBadFiles):
		writeError(w, http.StatusBadRequest, "檔案清單錯誤")
	default:
		s.fail(w, err)
	}
}

func (s *Server) handleTransferCreate(w http.ResponseWriter, r *http.Request) {
	from := deviceFrom(r)
	if from == "" || !s.hub.Online(from) {
		writeError(w, http.StatusBadRequest, "這個頁面還沒連上主機，請稍候再試")
		return
	}
	var req struct {
		To    string         `json:"to"`
		Files []hub.FileSpec `json:"files"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "請求格式錯誤")
		return
	}
	if len(req.Files) == 0 || len(req.Files) > hub.MaxFiles {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("一次可傳 1 到 %d 個檔案", hub.MaxFiles))
		return
	}
	var total int64
	for i := range req.Files {
		f := &req.Files[i]
		if f.Size < 0 {
			writeError(w, http.StatusBadRequest, "檔案大小錯誤")
			return
		}
		if max := s.opts.MaxUploadBytes; max > 0 && f.Size > max {
			writeError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("%s 超過大小上限（%s）", f.Name, humanSize(max)))
			return
		}
		f.Name = storage.SanitizeName(f.Name)
		total += f.Size
		if total < 0 { // overflow from absurd sizes
			writeError(w, http.StatusBadRequest, "檔案大小錯誤")
			return
		}
	}
	// The files wait on the host until downloaded, so they must fit there.
	if free, err := s.opts.FreeSpace(); err == nil && free < uint64(total)+uint64(s.opts.MinFreeBytes) {
		writeError(w, http.StatusInsufficientStorage, fmt.Sprintf("主機磁碟空間不足（剩餘 %s，需要 %s）", humanSize(int64(free)), humanSize(total)))
		return
	}
	v, err := s.hub.CreateTransfer(from, req.To, req.Files)
	if err != nil {
		s.failTransfer(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, v)
}

func (s *Server) handleTransferRespond(accept bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		v, err := s.hub.Respond(r.PathValue("id"), deviceFrom(r), accept)
		if err != nil {
			s.failTransfer(w, err)
			return
		}
		writeJSON(w, http.StatusOK, v)
	}
}

func (s *Server) handleTransferCancel(w http.ResponseWriter, r *http.Request) {
	v, err := s.hub.Cancel(r.PathValue("id"), deviceFrom(r))
	if err != nil {
		s.failTransfer(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) handleTransferUpload(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	index, err := strconv.Atoi(r.PathValue("index"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "檔案編號錯誤")
		return
	}
	var req struct {
		LastModified int64 `json:"lastModified"`
	}
	json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&req) // optional body

	spec, err := s.hub.UploadSpec(id, deviceFrom(r), index)
	if err != nil {
		s.failTransfer(w, err)
		return
	}
	dir, err := s.store.TransferDir(id, index)
	if err != nil {
		s.fail(w, err)
		return
	}
	st, err := s.store.StartUpload(dir, spec.Name, spec.Size, req.LastModified, func() error {
		free, err := s.opts.FreeSpace()
		if err == nil && free < uint64(spec.Size)+uint64(s.opts.MinFreeBytes) {
			return noSpaceError{free}
		}
		return nil
	})
	var ns noSpaceError
	switch {
	case errors.As(err, &ns):
		writeError(w, http.StatusInsufficientStorage, fmt.Sprintf("主機磁碟空間不足（剩餘 %s）", humanSize(int64(ns.free))))
		return
	case storage.IsDiskFull(err):
		writeError(w, http.StatusInsufficientStorage, "主機磁碟空間不足")
		return
	case errors.Is(err, storage.ErrTooManyUploads):
		writeError(w, http.StatusServiceUnavailable, "進行中的上傳太多，請稍後再試")
		return
	case err != nil:
		s.fail(w, err)
		return
	}
	s.tmu.Lock()
	s.tlinks[st.ID] = transferLink{transfer: id, index: index}
	s.tmu.Unlock()
	// The transfer may have been cancelled meanwhile; then drop the upload again.
	if _, err := s.hub.UploadSpec(id, deviceFrom(r), index); err != nil {
		s.dropTransferUploads(id)
		s.failTransfer(w, err)
		return
	}
	s.hub.Progress(id, index, st.ReceivedBytes)
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) transferLinkOf(uploadID string) (transferLink, bool) {
	s.tmu.Lock()
	defer s.tmu.Unlock()
	l, ok := s.tlinks[uploadID]
	return l, ok
}

// chunkReceived reports a transfer upload's progress to both devices.
func (s *Server) chunkReceived(uploadID string) {
	l, ok := s.transferLinkOf(uploadID)
	if !ok {
		return
	}
	if st, err := s.store.UploadState(uploadID); err == nil {
		s.hub.Progress(l.transfer, l.index, st.ReceivedBytes)
	}
}

// transferUploadDone is called after a chunked upload of a transfer file completed.
func (s *Server) transferUploadDone(l transferLink, uploadID string, done storage.Completed) {
	s.tmu.Lock()
	delete(s.tlinks, uploadID)
	s.tmu.Unlock()
	if err := s.hub.FileReady(l.transfer, l.index, done.Name); err != nil {
		// Cancelled while the last chunk was in flight.
		s.store.RemoveTransferFile(l.transfer, l.index, done.Name)
		return
	}
	log.Printf("[傳送] 檔案已到主機暫存：%s（%s）", done.Name, humanSize(done.Size))
}

// dropTransferUploads cancels the unfinished uploads of a transfer.
func (s *Server) dropTransferUploads(id string) {
	s.tmu.Lock()
	var ids []string
	for uid, l := range s.tlinks {
		if l.transfer == id {
			ids = append(ids, uid)
			delete(s.tlinks, uid)
		}
	}
	s.tmu.Unlock()
	for _, uid := range ids {
		s.store.CancelUpload(uid)
	}
}

func (s *Server) transferEnded(id string, state hub.State) {
	s.dropTransferUploads(id)
	if state != hub.Done {
		s.store.RemoveTransfer(id)
	}
	// A done transfer's files are removed one by one after delivery, and the
	// folder when the hub forgets the transfer (OnRemove).
}

func (s *Server) handleTransferDownload(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	index, err := strconv.Atoi(r.PathValue("index"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "檔案編號錯誤")
		return
	}
	stored, name, err := s.hub.Download(id, index, r.URL.Query().Get("t"))
	if err != nil {
		s.failTransfer(w, err)
		return
	}
	f, info, err := s.store.OpenTransferFile(id, index, stored)
	if err != nil {
		s.fail(w, err)
		return
	}
	defer f.Close()
	if r.Header.Get("Range") == "" {
		log.Printf("[傳送] %s 下載 %s（%s）", r.RemoteAddr, name, humanSize(info.Size()))
	}
	w.Header().Set("Content-Disposition", contentDisposition(name))
	cw := &countingWriter{ResponseWriter: w}
	http.ServeContent(cw, r, name, info.ModTime(), f)
	if r.Method == http.MethodGet && reachedEnd(cw, info.Size()) {
		s.hub.Delivered(id, index)
		time.AfterFunc(deliveredGrace, func() { s.store.RemoveTransferFile(id, index, stored) })
	}
}

// countingWriter records the status and how many body bytes were sent.
type countingWriter struct {
	http.ResponseWriter
	status  int
	written int64
}

func (c *countingWriter) WriteHeader(code int) {
	if c.status == 0 {
		c.status = code
	}
	c.ResponseWriter.WriteHeader(code)
}

func (c *countingWriter) Write(p []byte) (int, error) {
	if c.status == 0 {
		c.status = http.StatusOK
	}
	n, err := c.ResponseWriter.Write(p)
	c.written += int64(n)
	return n, err
}

// reachedEnd reports whether a response delivered the file through to its
// last byte: a whole-file 200, or a 206 whose range ends at the end of the
// file (a resumed download finishing). Interrupted responses do not count.
func reachedEnd(c *countingWriter, size int64) bool {
	want, err := strconv.ParseInt(c.Header().Get("Content-Length"), 10, 64)
	if err != nil || c.written != want {
		return false
	}
	switch c.status {
	case http.StatusOK:
		return want == size
	case http.StatusPartialContent:
		// Content-Range: bytes 100-999/1000
		cr := c.Header().Get("Content-Range")
		return strings.HasSuffix(cr, fmt.Sprintf("-%d/%d", size-1, size))
	}
	return false
}

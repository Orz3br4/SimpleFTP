package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"time"

	"simpleftp/internal/storage"
)

// Resumable upload API:
//
//	POST   /api/uploads                     {path,name,size,lastModified} -> status (missing chunks)
//	GET    /api/uploads/{id}                -> status
//	PUT    /api/uploads/{id}/chunks/{index} raw chunk bytes, optional X-Chunk-CRC32 (hex)
//	POST   /api/uploads/{id}/complete       -> {name,size}
//	DELETE /api/uploads/{id}                cancel

func (s *Server) registerChunked() {
	s.mux.HandleFunc("POST /api/uploads", s.protect(s.handleUploadStart))
	s.mux.HandleFunc("GET /api/uploads/{id}", s.protect(s.handleUploadState))
	s.mux.HandleFunc("PUT /api/uploads/{id}/chunks/{index}", s.protect(s.handleUploadChunk))
	s.mux.HandleFunc("POST /api/uploads/{id}/complete", s.protect(s.handleUploadComplete))
	s.mux.HandleFunc("DELETE /api/uploads/{id}", s.protect(s.handleUploadCancel))
}

type noSpaceError struct{ free uint64 }

func (e noSpaceError) Error() string { return "not enough disk space" }

func (s *Server) handleUploadStart(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path         string `json:"path"`
		Name         string `json:"name"`
		Size         int64  `json:"size"`
		LastModified int64  `json:"lastModified"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "請求格式錯誤")
		return
	}
	dir, err := storage.CleanRel(req.Path)
	if err != nil {
		s.fail(w, err)
		return
	}
	if req.Name == "" || req.Size < 0 {
		writeError(w, http.StatusBadRequest, "缺少檔名或檔案大小錯誤")
		return
	}
	if max := s.opts.MaxUploadBytes; max > 0 && req.Size > max {
		writeError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("檔案超過大小上限（%s）", humanSize(max)))
		return
	}

	st, err := s.store.StartUpload(dir, req.Name, req.Size, req.LastModified, func() error {
		free, err := s.opts.FreeSpace()
		if err != nil {
			return nil // cannot tell; allocating the file will fail if it does not fit
		}
		if free < uint64(req.Size)+uint64(s.opts.MinFreeBytes) {
			return noSpaceError{free}
		}
		return nil
	})
	var ns noSpaceError
	switch {
	case errors.As(err, &ns):
		log.Printf("[上傳拒絕] %s %q 磁碟空間不足（需要 %s，剩 %s）", r.RemoteAddr, req.Name, humanSize(req.Size), humanSize(int64(ns.free)))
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

	if st.Resumed {
		log.Printf("[續傳] %s -> %s（已收到 %s / %s）", r.RemoteAddr, joinRel(dir, st.Name), humanSize(st.ReceivedBytes), humanSize(st.Size))
		writeJSON(w, http.StatusOK, st)
		return
	}
	writeJSON(w, http.StatusCreated, st)
}

func (s *Server) handleUploadState(w http.ResponseWriter, r *http.Request) {
	st, err := s.store.UploadState(r.PathValue("id"))
	if err != nil {
		s.failChunk(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleUploadChunk(w http.ResponseWriter, r *http.Request) {
	index, err := strconv.Atoi(r.PathValue("index"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "分塊編號錯誤")
		return
	}
	var crc *uint32
	if h := r.Header.Get("X-Chunk-CRC32"); h != "" {
		v, err := strconv.ParseUint(h, 16, 32)
		if err != nil {
			writeError(w, http.StatusBadRequest, "X-Chunk-CRC32 格式錯誤")
			return
		}
		c := uint32(v)
		crc = &c
	}
	// Reject an oversized body before reading it.
	if r.ContentLength > storage.ChunkSize {
		writeError(w, http.StatusBadRequest, "分塊大小或編號錯誤")
		return
	}
	if err := s.store.WriteChunk(r.PathValue("id"), index, r.Body, crc); err != nil {
		s.failChunk(w, r, err)
		return
	}
	s.chunkReceived(r.PathValue("id"))
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleUploadComplete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	link, isTransfer := s.transferLinkOf(id)
	done, err := s.store.CompleteUpload(id)
	if errors.Is(err, storage.ErrIncomplete) {
		st, _ := s.store.UploadState(id)
		writeJSON(w, http.StatusConflict, map[string]any{"error": "還有分塊沒有收到", "missing": st.Missing})
		return
	}
	if err != nil {
		s.failChunk(w, r, err)
		return
	}
	if isTransfer {
		s.transferUploadDone(link, id, done)
		writeJSON(w, http.StatusCreated, map[string]any{"name": done.Name, "size": done.Size})
		return
	}
	log.Printf("[上傳] %s -> %s (%s, 歷時 %s)", r.RemoteAddr, joinRel(done.Dir, done.Name), humanSize(done.Size), done.Elapsed.Round(time.Second))
	s.hub.FilesChanged(eventDir(done.Dir), done.Name, deviceFrom(r))
	writeJSON(w, http.StatusCreated, map[string]any{"name": done.Name, "size": done.Size})
}

func (s *Server) handleUploadCancel(w http.ResponseWriter, r *http.Request) {
	if err := s.store.CancelUpload(r.PathValue("id")); err != nil {
		s.failChunk(w, r, err)
		return
	}
	log.Printf("[上傳取消] %s", r.RemoteAddr)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) failChunk(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, storage.ErrUploadNotFound):
		writeError(w, http.StatusNotFound, "找不到這個上傳（可能已完成、取消或過期）")
	case errors.Is(err, storage.ErrBadChunk):
		writeError(w, http.StatusBadRequest, "分塊大小或編號錯誤")
	case errors.Is(err, storage.ErrChecksum):
		log.Printf("[分塊校驗失敗] %s %s", r.RemoteAddr, r.URL.Path)
		writeError(w, http.StatusUnprocessableEntity, "分塊校驗失敗，請重新傳送")
	case storage.IsDiskFull(err):
		writeError(w, http.StatusInsufficientStorage, "主機磁碟已滿")
	case errors.Is(err, storage.ErrNotFound), errors.Is(err, storage.ErrNotDir), errors.Is(err, storage.ErrInvalidPath):
		s.fail(w, err)
	default:
		// Usually the client went away mid-chunk (network drop, pause); it will resend.
		log.Printf("[分塊失敗] %s %s: %v", r.RemoteAddr, r.URL.Path, err)
		writeError(w, http.StatusInternalServerError, "寫入分塊失敗")
	}
}

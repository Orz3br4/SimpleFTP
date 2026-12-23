package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"

	"simpleftp/internal/auth"
)

const cookieName = "simpleftp_session"

// protect rejects requests without a valid session when PIN auth is on.
func (s *Server) protect(h http.HandlerFunc) http.HandlerFunc {
	if s.opts.Auth == nil {
		return h
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.opts.Auth.Valid(tokenFrom(r)) {
			writeError(w, http.StatusUnauthorized, "需要輸入 PIN 碼")
			return
		}
		h(w, r)
	}
}

// tokenFrom reads the session token from the cookie (browsers) or an
// Authorization: Bearer header (scripts and the command line client).
func tokenFrom(r *http.Request) string {
	if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
		return strings.TrimSpace(strings.TrimPrefix(h, "Bearer "))
	}
	if c, err := r.Cookie(cookieName); err == nil {
		return c.Value
	}
	return ""
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func (s *Server) handleSession(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]bool{
		"authRequired":  s.opts.Auth != nil,
		"authenticated": s.opts.Auth == nil || s.opts.Auth.Valid(tokenFrom(r)),
	})
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if s.opts.Auth == nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	}
	var req struct {
		PIN string `json:"pin"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "請求格式錯誤")
		return
	}
	ip := clientIP(r)
	token, left, retry, err := s.opts.Auth.Login(ip, strings.TrimSpace(req.PIN))
	switch {
	case errors.Is(err, auth.ErrLocked):
		secs := int(math.Ceil(retry.Seconds()))
		log.Printf("[驗證] %s 嘗試次數過多，鎖定 %d 秒", ip, secs)
		w.Header().Set("Retry-After", strconv.Itoa(secs))
		writeJSON(w, http.StatusTooManyRequests, map[string]any{
			"error":      fmt.Sprintf("嘗試次數過多，請在 %d 秒後再試", secs),
			"retryAfter": secs,
		})
	case errors.Is(err, auth.ErrWrongPIN):
		log.Printf("[驗證] %s PIN 錯誤（剩 %d 次）", ip, left)
		writeJSON(w, http.StatusUnauthorized, map[string]any{
			"error":        fmt.Sprintf("PIN 碼錯誤，還可以再試 %d 次", left),
			"attemptsLeft": left,
		})
	case err != nil:
		writeError(w, http.StatusInternalServerError, "伺服器內部錯誤")
	default:
		log.Printf("[驗證] %s 登入成功", ip)
		http.SetCookie(w, &http.Cookie{
			Name:     cookieName,
			Value:    token,
			Path:     "/",
			MaxAge:   int(auth.SessionTTL.Seconds()),
			HttpOnly: true,
			Secure:   s.opts.Secure,
			SameSite: http.SameSiteStrictMode,
		})
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "token": token})
	}
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if s.opts.Auth != nil {
		s.opts.Auth.Logout(tokenFrom(r))
	}
	http.SetCookie(w, &http.Cookie{
		Name: cookieName, Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, Secure: s.opts.Secure, SameSite: http.SameSiteStrictMode,
	})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"simpleftp/internal/hub"
)

// GET /api/ws — the page's live connection.
//
// The page first sends {"type":"hello","key","name","touch"}; the server
// answers with "welcome" and from then on pushes events: "devices",
// "files_changed", "transfer", "you". The page may send {"type":"rename","name"}.

const (
	pingEvery    = 25 * time.Second
	writeTimeout = 10 * time.Second
	// closeLoggedOut tells the page its session ended, so it shows the PIN screen
	// instead of reconnecting.
	closeLoggedOut websocket.StatusCode = 4001
)

func (s *Server) handleWS(w http.ResponseWriter, r *http.Request) {
	token := tokenFrom(r)
	// Accept checks that the Origin is this host, so other web sites cannot connect.
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	conn.SetReadLimit(4 << 10)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	helloCtx, helloCancel := context.WithTimeout(ctx, 15*time.Second)
	var hello struct {
		Type string `json:"type"`
		hub.Hello
	}
	err = wsjson.Read(helloCtx, conn, &hello)
	helloCancel()
	if err != nil || hello.Type != "hello" {
		conn.Close(websocket.StatusPolicyViolation, "expected hello")
		return
	}
	client, err := s.hub.Join(hello.Hello, r.UserAgent())
	if err != nil {
		conn.Close(websocket.StatusPolicyViolation, "bad device key")
		return
	}
	defer s.hub.Leave(client)

	go s.wsWriter(ctx, cancel, conn, client, token)

	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			return
		}
		var msg struct {
			Type string `json:"type"`
			Name string `json:"name"`
		}
		if json.Unmarshal(data, &msg) != nil {
			continue
		}
		switch msg.Type {
		case "rename":
			s.hub.Rename(client, msg.Name)
		case "ping": // the page checks the connection after waking up
			s.hub.Reply(client, map[string]string{"type": "pong"})
		}
	}
}

// wsWriter delivers the hub's events and keeps the connection alive. It
// also closes the connection once the login session is gone.
func (s *Server) wsWriter(ctx context.Context, cancel context.CancelFunc, conn *websocket.Conn, client *hub.Client, token string) {
	defer cancel()
	ping := time.NewTicker(pingEvery)
	defer ping.Stop()
	for {
		select {
		case <-ctx.Done():
			conn.CloseNow()
			return
		case msg, ok := <-client.Messages():
			if !ok {
				// The hub dropped us (too far behind); the page will reconnect.
				conn.Close(websocket.StatusTryAgainLater, "too slow")
				return
			}
			wctx, wcancel := context.WithTimeout(ctx, writeTimeout)
			err := conn.Write(wctx, websocket.MessageText, msg)
			wcancel()
			if err != nil {
				conn.CloseNow()
				return
			}
		case <-ping.C:
			if s.opts.Auth != nil && !s.opts.Auth.Valid(token) {
				conn.Close(closeLoggedOut, "logged out")
				return
			}
			pctx, pcancel := context.WithTimeout(ctx, writeTimeout)
			err := conn.Ping(pctx)
			pcancel()
			if err != nil && !errors.Is(err, context.Canceled) {
				conn.CloseNow()
				return
			}
		}
	}
}

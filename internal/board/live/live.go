// Package live serves the web board's live agent streams: a browser subscribes
// to an agent's Codex app-server output over a read-only WebSocket.
package live

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/benlocal/team-worker/internal/appserver"
	"github.com/benlocal/team-worker/internal/client"
	"github.com/benlocal/team-worker/internal/model"
)

const (
	maxMessage   = 64 << 10
	maxTickets   = 128
	maxViewers   = 32
	ticketTTL    = 30 * time.Second
	pingInterval = 20 * time.Second
	idleTimeout  = 60 * time.Second
)

// StreamSource provides live output streaming for running app-server agents.
// *appserver.Manager implements this interface.
type StreamSource interface {
	Subscribe(key string) (history string, status appserver.StatusSnapshot, ch <-chan appserver.Event, cancel func(), ok bool)
}

// userError is an error whose text is safe to show in the browser.
type userError string

func (e userError) Error() string { return string(e) }

const errUnavailable = userError("Agent stream is unavailable")

type resolver func(ctx context.Context, team, agent string) (string, error)

func daemonResolver(c *client.Client) resolver {
	return func(ctx context.Context, team, agent string) (string, error) {
		a, err := c.GetAgent(ctx, team, agent)
		if err != nil {
			var apiErr *client.APIError
			if errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound {
				return "", userError("Agent has not been started")
			}
			return "", errUnavailable
		}
		if a.Backend != model.BackendAppServer {
			return "", userError("Live streams require the app-server backend")
		}
		if a.Status != model.AgentRunning {
			return "", userError("Agent is offline")
		}
		return team + "/" + agent, nil
	}
}

func sameOrigin(r *http.Request) bool {
	u, err := url.Parse(r.Header.Get("Origin"))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return false
	}
	return strings.EqualFold(u.Host, r.Host)
}

type ticket struct {
	key     string
	expires time.Time
}

type tickets struct {
	mu  sync.Mutex
	m   map[string]ticket
	now func() time.Time
}

func newTickets() *tickets { return &tickets{m: map[string]ticket{}, now: time.Now} }

func (ts *tickets) issue(t ticket) (string, error) {
	now := ts.now()
	ts.mu.Lock()
	defer ts.mu.Unlock()
	for k, v := range ts.m {
		if !v.expires.After(now) {
			delete(ts.m, k)
		}
	}
	if len(ts.m) >= maxTickets {
		return "", userError("Too many pending stream connections")
	}
	raw := make([]byte, 32)
	_, _ = rand.Read(raw)
	token := base64.RawURLEncoding.EncodeToString(raw)
	t.expires = now.Add(ticketTTL)
	ts.m[token] = t
	return token, nil
}

func (ts *tickets) take(token string) (ticket, bool) {
	now := ts.now()
	ts.mu.Lock()
	defer ts.mu.Unlock()
	t, ok := ts.m[token]
	if ok {
		delete(ts.m, token)
	}
	return t, ok && t.expires.After(now)
}

type terminals struct {
	resolve resolver
	src     StreamSource
	tickets *tickets
	viewers atomic.Int32
}

func newTerminals(resolve resolver, src StreamSource) *terminals {
	return &terminals{resolve: resolve, src: src, tickets: newTickets()}
}

type ticketRequest struct {
	Team  string `json:"team"`
	Agent string `json:"agent"`
}

type closeError struct {
	code   websocket.StatusCode
	reason string
}

func (e closeError) Error() string { return e.reason }

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (t *terminals) handleTicket(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Origin") != "" && !sameOrigin(r) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Origin is not allowed"})
		return
	}
	var req ticketRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxMessage)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid JSON"})
		return
	}
	if req.Team == "" || req.Agent == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "team and agent are required"})
		return
	}
	key, err := t.resolve(r.Context(), req.Team, req.Agent)
	if err != nil {
		var ue userError
		if errors.As(err, &ue) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": ue.Error()})
			return
		}
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": errUnavailable.Error()})
		return
	}
	token, err := t.tickets.issue(ticket{key: key})
	if err != nil {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ticket": token})
}

func (t *terminals) handleWS(w http.ResponseWriter, r *http.Request) {
	if !sameOrigin(r) {
		http.Error(w, "Origin is not allowed", http.StatusForbidden)
		return
	}
	tok, ok := t.tickets.take(r.URL.Query().Get("ticket"))
	if !ok {
		http.Error(w, "Invalid or expired stream ticket", http.StatusUnauthorized)
		return
	}
	if t.src == nil {
		http.Error(w, errUnavailable.Error(), http.StatusServiceUnavailable)
		return
	}
	if t.viewers.Add(1) > maxViewers {
		t.viewers.Add(-1)
		http.Error(w, "Too many active stream viewers", http.StatusTooManyRequests)
		return
	}
	defer t.viewers.Add(-1)

	// The page loads saved history from the transcript API; the output
	// buffer Subscribe also returns is not sent.
	_, status, ch, unsub, ok := t.src.Subscribe(tok.key)
	if !ok {
		http.Error(w, "Agent stream is offline", http.StatusConflict)
		return
	}
	defer unsub()

	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		InsecureSkipVerify: true, // Origin was already checked with sameOrigin.
	})
	if err != nil {
		return
	}
	conn.SetReadLimit(maxMessage)
	t.relay(r.Context(), conn, status, ch)
}

func (t *terminals) relay(parent context.Context, conn *websocket.Conn, status appserver.StatusSnapshot, ch <-chan appserver.Event) {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()

	var writeMu sync.Mutex
	sendJSON := func(v any) error {
		raw, err := json.Marshal(v)
		if err != nil {
			return err
		}
		writeMu.Lock()
		defer writeMu.Unlock()
		return conn.Write(ctx, websocket.MessageText, raw)
	}

	alive := status.Alive
	if err := sendJSON(appserver.Event{
		Type:     "status",
		Alive:    &alive,
		Activity: status.Activity,
		Action:   status.Action,
		ThreadID: status.ThreadID,
	}); err != nil {
		conn.CloseNow()
		return
	}

	var lastRead atomic.Int64
	lastRead.Store(time.Now().UnixNano())
	errs := make(chan error, 3)
	var wg sync.WaitGroup
	run := func(fn func() error) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() {
				if r := recover(); r != nil {
					errs <- closeError{websocket.StatusInternalError, "Stream relay failed"}
				}
			}()
			errs <- fn()
		}()
	}

	// Push live app-server events to browser.
	run(func() error {
		for {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case ev, ok := <-ch:
				if !ok {
					return closeError{websocket.StatusNormalClosure, "Agent stream closed"}
				}
				if err := sendJSON(ev); err != nil {
					return err
				}
			}
		}
	})

	// Keepalive ping loop.
	run(func() error {
		ticker := time.NewTicker(pingInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-ticker.C:
				pctx, pcancel := context.WithTimeout(ctx, pingInterval/2)
				if conn.Ping(pctx) == nil {
					lastRead.Store(time.Now().UnixNano())
				}
				pcancel()
				if time.Since(time.Unix(0, lastRead.Load())) > idleTimeout {
					return errors.New("stream client went away")
				}
			}
		}
	})

	// Drain incoming frames so WebSocket pongs and close frames are processed.
	run(func() error {
		for {
			_, _, err := conn.Read(ctx)
			if err != nil {
				if websocket.CloseStatus(err) == websocket.StatusMessageTooBig {
					return closeError{websocket.StatusMessageTooBig, "Invalid stream message"}
				}
				return err
			}
			lastRead.Store(time.Now().UnixNano())
		}
	})

	err := <-errs
	var ce closeError
	if errors.As(err, &ce) {
		conn.Close(ce.code, ce.reason)
	}
	cancel()
	conn.CloseNow()
	wg.Wait()
}

// Handler serves POST /api/terminal/ticket and GET /api/terminal/ws for
// running Codex app-server agents.
func Handler(c *client.Client, src StreamSource) http.Handler {
	return newHandler(daemonResolver(c), src)
}

func newHandler(resolve resolver, src StreamSource) http.Handler {
	terms := newTerminals(resolve, src)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/terminal/ticket", terms.handleTicket)
	mux.HandleFunc("GET /api/terminal/ws", terms.handleWS)
	return mux
}

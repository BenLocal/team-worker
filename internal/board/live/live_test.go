package live

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/benlocal/team-worker/internal/appserver"
)

type fakeSource struct {
	mu      sync.Mutex
	history string
	status  appserver.StatusSnapshot
	ch      chan appserver.Event
}

func (f *fakeSource) Subscribe(_ string) (string, appserver.StatusSnapshot, <-chan appserver.Event, func(), bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ch == nil {
		return "", appserver.StatusSnapshot{}, nil, nil, false
	}
	return f.history, f.status, f.ch, func() {}, true
}

// dialStream opens a read-only stream to src and returns it after the
// initial status frame.
func dialStream(t *testing.T, ctx context.Context, src *fakeSource) *websocket.Conn {
	t.Helper()
	h := newHandler(func(_ context.Context, team, agent string) (string, error) {
		return team + "/" + agent, nil
	}, src)
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)

	req, _ := http.NewRequest("POST", srv.URL+"/api/terminal/ticket", bytes.NewBufferString(`{"team":"demo","agent":"alice"}`))
	req.Header.Set("Origin", srv.URL)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("ticket status = %d, want 200", resp.StatusCode)
	}
	var tick struct {
		Ticket string `json:"ticket"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&tick); err != nil || tick.Ticket == "" {
		t.Fatalf("invalid ticket response: %v", err)
	}

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/api/terminal/ws?ticket=" + tick.Ticket
	conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Origin": []string{srv.URL}},
	})
	if err != nil {
		t.Fatalf("websocket dial: %v", err)
	}
	t.Cleanup(func() { conn.CloseNow() })

	// The first frame is the status; history comes from the transcript API.
	_, raw1, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("read status: %v", err)
	}
	if !strings.Contains(string(raw1), `"type":"status"`) || !strings.Contains(string(raw1), `"thr-1"`) {
		t.Fatalf("unexpected status frame: %s", raw1)
	}
	return conn
}

func TestLiveStream(t *testing.T) {
	src := &fakeSource{
		history: "[app-server] started thread thr-1\n",
		status:  appserver.StatusSnapshot{Alive: true, Activity: appserver.ActivityWaiting, ThreadID: "thr-1"},
		ch:      make(chan appserver.Event, 8),
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn := dialStream(t, ctx, src)

	// Push live output event.
	src.ch <- appserver.Event{Type: "output", Data: "hello live"}
	_, raw, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("read live output: %v", err)
	}
	if !strings.Contains(string(raw), "hello live") {
		t.Fatalf("unexpected live event: %s", raw)
	}
}

// boundaryHandler serves terms the way newHandler does, keeping terms
// reachable so a test can move its clock or fill its viewer slots.
func boundaryHandler(terms *terminals) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/terminal/ticket", terms.handleTicket)
	mux.HandleFunc("GET /api/terminal/ws", terms.handleWS)
	return mux
}

func newBoundaryTerminals() *terminals {
	src := &fakeSource{ch: make(chan appserver.Event, 1)}
	return newTerminals(func(_ context.Context, team, agent string) (string, error) {
		return team + "/" + agent, nil
	}, src)
}

// wsRequest is a stream request from the page's own origin (httptest's host).
func wsRequest(ticket, origin string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/api/terminal/ws?ticket="+ticket, nil)
	r.Header.Set("Origin", origin)
	return r
}

func TestStreamRejectsForeignOrigins(t *testing.T) {
	terms := newBoundaryTerminals()
	h := boundaryHandler(terms)
	req := httptest.NewRequest(http.MethodPost, "/api/terminal/ticket", strings.NewReader(`{"team":"demo","agent":"alice"}`))
	req.Header.Set("Origin", "http://evil.example")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("ticket from a foreign origin: %d", rec.Code)
	}
	token, err := terms.tickets.issue(ticket{key: "demo/alice"})
	if err != nil {
		t.Fatal(err)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, wsRequest(token, "http://evil.example"))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("stream from a foreign origin: %d", rec.Code)
	}
	if _, ok := terms.tickets.take(token); !ok {
		t.Fatal("a rejected origin must not use up the ticket")
	}
}

func TestStreamTicketIsSingleUseAndExpires(t *testing.T) {
	terms := newBoundaryTerminals()
	used, err := terms.tickets.issue(ticket{key: "demo/alice"})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := terms.tickets.take(used); !ok {
		t.Fatal("fresh ticket rejected")
	}
	rec := httptest.NewRecorder()
	boundaryHandler(terms).ServeHTTP(rec, wsRequest(used, "http://example.com"))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("replayed ticket: %d", rec.Code)
	}
	stale, err := terms.tickets.issue(ticket{key: "demo/alice"})
	if err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(ticketTTL + time.Second)
	terms.tickets.now = func() time.Time { return later }
	rec = httptest.NewRecorder()
	boundaryHandler(terms).ServeHTTP(rec, wsRequest(stale, "http://example.com"))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expired ticket: %d", rec.Code)
	}
}

func TestStreamViewerLimit(t *testing.T) {
	terms := newBoundaryTerminals()
	terms.viewers.Store(maxViewers)
	token, err := terms.tickets.issue(ticket{key: "demo/alice"})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	boundaryHandler(terms).ServeHTTP(rec, wsRequest(token, "http://example.com"))
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("viewer over the limit: %d", rec.Code)
	}
	if got := terms.viewers.Load(); got != maxViewers {
		t.Fatalf("a rejected viewer changed the count to %d", got)
	}
}

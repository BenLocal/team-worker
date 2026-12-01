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
	mu          sync.Mutex
	history     string
	status      appserver.StatusSnapshot
	ch          chan appserver.Event
	sent        []string
	interrupted int
	// blockSend, when set, makes SendMessage hang until it is closed.
	blockSend chan struct{}
}

func (f *fakeSource) Subscribe(_ string) (string, appserver.StatusSnapshot, <-chan appserver.Event, func(), bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ch == nil {
		return "", appserver.StatusSnapshot{}, nil, nil, false
	}
	return f.history, f.status, f.ch, func() {}, true
}

func (f *fakeSource) SendMessage(ctx context.Context, _, _, text string) error {
	f.mu.Lock()
	f.sent = append(f.sent, text)
	block := f.blockSend
	f.mu.Unlock()
	if block != nil {
		select {
		case <-block:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

func (f *fakeSource) Interrupt(_ context.Context, _, _ string) error {
	f.mu.Lock()
	f.interrupted++
	f.mu.Unlock()
	return nil
}

// dialControl opens a control stream to src and returns it after the
// initial status and history frames.
func dialControl(t *testing.T, ctx context.Context, src *fakeSource) *websocket.Conn {
	t.Helper()
	h := newHandler(func(_ context.Context, team, agent string) (string, error) {
		return team + "/" + agent, nil
	}, src)
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)

	// Issue a control ticket.
	req, _ := http.NewRequest("POST", srv.URL+"/api/terminal/ticket", bytes.NewBufferString(`{"team":"demo","agent":"alice","control":true}`))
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

	// First two frames: status + history.
	_, raw1, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("read status: %v", err)
	}
	if !strings.Contains(string(raw1), `"type":"status"`) || !strings.Contains(string(raw1), `"thr-1"`) {
		t.Fatalf("unexpected status frame: %s", raw1)
	}
	_, raw2, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("read history: %v", err)
	}
	if !strings.Contains(string(raw2), `"type":"history"`) || !strings.Contains(string(raw2), `started thread thr-1`) {
		t.Fatalf("unexpected history frame: %s", raw2)
	}
	return conn
}

func TestLiveStreamAndControl(t *testing.T) {
	src := &fakeSource{
		history: "[app-server] started thread thr-1\n",
		status:  appserver.StatusSnapshot{Alive: true, Activity: appserver.ActivityWaiting, ThreadID: "thr-1"},
		ch:      make(chan appserver.Event, 8),
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn := dialControl(t, ctx, src)

	// Push live output event.
	src.ch <- appserver.Event{Type: "output", Data: "hello live"}
	_, raw3, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("read live output: %v", err)
	}
	if !strings.Contains(string(raw3), "hello live") {
		t.Fatalf("unexpected live event: %s", raw3)
	}

	// Send control message and interrupt.
	if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"message","text":"please check"}`)); err != nil {
		t.Fatalf("write message: %v", err)
	}
	if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"interrupt"}`)); err != nil {
		t.Fatalf("write interrupt: %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		src.mu.Lock()
		done := len(src.sent) == 1 && src.interrupted == 1
		src.mu.Unlock()
		if done {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	src.mu.Lock()
	defer src.mu.Unlock()
	if len(src.sent) != 1 || src.sent[0] != "please check" || src.interrupted != 1 {
		t.Fatalf("control commands not received: sent=%v interrupted=%d", src.sent, src.interrupted)
	}
}

// TestInterruptNotBlockedBySlowSend checks that a message send which hangs
// does not stop the stream from reading and delivering an interrupt.
func TestInterruptNotBlockedBySlowSend(t *testing.T) {
	src := &fakeSource{
		history:   "[app-server] started thread thr-1\n",
		status:    appserver.StatusSnapshot{Alive: true, Activity: appserver.ActivityWorking, ThreadID: "thr-1"},
		ch:        make(chan appserver.Event, 8),
		blockSend: make(chan struct{}),
	}
	defer close(src.blockSend)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn := dialControl(t, ctx, src)
	if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"message","text":"slow"}`)); err != nil {
		t.Fatalf("write message: %v", err)
	}
	if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"interrupt"}`)); err != nil {
		t.Fatalf("write interrupt: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		src.mu.Lock()
		n := src.interrupted
		src.mu.Unlock()
		if n == 1 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("interrupt was not delivered while a message send was pending")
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

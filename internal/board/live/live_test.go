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
}

func (f *fakeSource) Subscribe(_ string) (string, appserver.StatusSnapshot, <-chan appserver.Event, func(), bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ch == nil {
		return "", appserver.StatusSnapshot{}, nil, nil, false
	}
	return f.history, f.status, f.ch, func() {}, true
}

func (f *fakeSource) SendMessage(_ context.Context, _, _, text string) error {
	f.mu.Lock()
	f.sent = append(f.sent, text)
	f.mu.Unlock()
	return nil
}

func (f *fakeSource) Interrupt(_ context.Context, _, _ string) error {
	f.mu.Lock()
	f.interrupted++
	f.mu.Unlock()
	return nil
}

func TestLiveStreamAndControl(t *testing.T) {
	src := &fakeSource{
		history: "[app-server] started thread thr-1\n",
		status:  appserver.StatusSnapshot{Alive: true, Activity: appserver.ActivityWaiting, ThreadID: "thr-1"},
		ch:      make(chan appserver.Event, 8),
	}
	h := newHandler(func(_ context.Context, team, agent string) (string, error) {
		return team + "/" + agent, nil
	}, src)
	srv := httptest.NewServer(h)
	defer srv.Close()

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
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Origin": []string{srv.URL}},
	})
	if err != nil {
		t.Fatalf("websocket dial: %v", err)
	}
	defer conn.CloseNow()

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

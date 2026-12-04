package server

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/benlocal/team-worker/internal/store"
)

func newLoggedServer(t *testing.T, level slog.Level) (*httptest.Server, *bytes.Buffer) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: level}))
	ts := httptest.NewServer(New(st, log))
	t.Cleanup(ts.Close)
	return ts, &buf
}

func call(t *testing.T, ts *httptest.Server, method, path, body string) int {
	t.Helper()
	req, _ := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func TestStateChangesAreLogged(t *testing.T) {
	ts, buf := newLoggedServer(t, slog.LevelInfo)
	call(t, ts, "POST", "/v1/teams", `{"name":"demo","leaderName":"leader"}`)
	call(t, ts, "POST", "/v1/teams/demo/members", `{"name":"alice"}`)
	call(t, ts, "POST", "/v1/teams/demo/tasks", `{"subject":"build","owner":"alice"}`)
	var id string
	for _, line := range strings.Split(buf.String(), "\n") {
		if strings.Contains(line, "task created") {
			id = strings.Fields(strings.SplitN(line, "task=", 2)[1])[0]
		}
	}
	call(t, ts, "PATCH", "/v1/teams/demo/tasks/"+id, `{"status":"in_progress","caller":"alice"}`)
	call(t, ts, "POST", "/v1/teams/demo/messages", `{"from":"alice","to":"leader","content":"secret plan"}`)

	out := buf.String()
	for _, want := range []string{`msg="team created" team=demo`, `msg="member added"`, `msg="task created"`,
		`status="pending -> in_progress"`, "by=alice", `lock=" -> alice"`, `msg="message sent"`, "chars=11"} {
		if !strings.Contains(out, want) {
			t.Errorf("log missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "secret plan") {
		t.Error("message content must not be logged")
	}
	if strings.Contains(out, `msg=request `) {
		t.Error("successful requests belong at debug level")
	}
}

func TestRequestLogLevels(t *testing.T) {
	ts, buf := newLoggedServer(t, slog.LevelDebug)
	call(t, ts, "GET", "/v1/teams/missing", "")
	if !strings.Contains(buf.String(), `level=DEBUG msg=request method=GET path=/v1/teams/missing status=404`) {
		t.Fatalf("a GET that finds nothing is routine:\n%s", buf.String())
	}
	call(t, ts, "POST", "/v1/teams/missing/tasks", `{"subject":"x"}`)
	if !strings.Contains(buf.String(), `level=WARN msg="request rejected" method=POST path=/v1/teams/missing/tasks status=404`) ||
		!strings.Contains(buf.String(), `error="Team 'missing' not found"`) {
		t.Fatalf("a rejected write is a warning:\n%s", buf.String())
	}

	buf.Reset()
	call(t, ts, "POST", "/v1/teams", `{"name":"demo","leaderName":"leader"}`)
	old := SlowRequest
	SlowRequest = 50 * time.Millisecond
	defer func() { SlowRequest = old }()
	call(t, ts, "POST", "/v1/teams/demo/inboxes/leader/receive?wait=200ms", "")
	if strings.Contains(buf.String(), "slow request") || !strings.Contains(buf.String(), `level=DEBUG msg=request`) {
		t.Fatalf("a long poll is not slow:\n%s", buf.String())
	}
}

func TestMetricsAndBodyLimit(t *testing.T) {
	ts, _ := newLoggedServer(t, slog.LevelWarn)
	resp, err := ts.Client().Get(ts.URL + "/v1/metrics")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/metrics status = %d, want 200", resp.StatusCode)
	}
	var m map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&m); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"uptimeSeconds", "goroutines", "hubVersion", "runningAgents", "dbBytes", "walBytes"} {
		if _, ok := m[key]; !ok {
			t.Fatalf("metrics missing key %q: %+v", key, m)
		}
	}

	oversized := `{"name":"` + strings.Repeat("a", MaxRequestBodyBytes+10) + `"}`
	if status := call(t, ts, "POST", "/v1/teams", oversized); status != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body status = %d, want 413", status)
	}
}

func TestEmptyReceiveWaitDoesNotSpinHubVersion(t *testing.T) {
	ts, _ := newLoggedServer(t, slog.LevelWarn)
	if status := call(t, ts, "POST", "/v1/teams", `{"name":"demo","leaderName":"lead"}`); status != http.StatusOK {
		t.Fatalf("create team status = %d", status)
	}
	readHubVersion := func() float64 {
		resp, err := ts.Client().Get(ts.URL + "/v1/metrics")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var m map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&m); err != nil {
			t.Fatal(err)
		}
		return m["hubVersion"].(float64)
	}
	before := readHubVersion()
	if status := call(t, ts, "POST", "/v1/teams/demo/inboxes/lead/receive?wait=150ms", ""); status != http.StatusOK {
		t.Fatalf("receive wait status = %d", status)
	}
	after := readHubVersion()
	if after != before {
		t.Fatalf("empty inbox receive?wait spun hubVersion from %.0f to %.0f", before, after)
	}
}

func TestGetTaskDistinguishesMissingTeamAndTask(t *testing.T) {
	ts, _ := newLoggedServer(t, slog.LevelWarn)
	if status := call(t, ts, "POST", "/v1/teams", `{"name":"demo","leaderName":"lead"}`); status != http.StatusOK {
		t.Fatalf("create team status = %d, want 200", status)
	}
	for _, test := range []struct{ path, message string }{
		{"/v1/teams/missing/tasks/unknown", "Team 'missing' not found"},
		{"/v1/teams/demo/tasks/unknown", "Task 'unknown' not found"},
	} {
		resp, err := ts.Client().Get(ts.URL + test.path)
		if err != nil {
			t.Fatal(err)
		}
		var body struct{ Error string }
		decodeErr := json.NewDecoder(resp.Body).Decode(&body)
		closeErr := resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound || decodeErr != nil || closeErr != nil || body.Error != test.message {
			t.Fatalf("GET %s: status %d, body %+v, errors %v %v", test.path, resp.StatusCode, body, decodeErr, closeErr)
		}
	}
}

func TestCanceledRequestLogLevels(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	var buf bytes.Buffer
	srv := New(st, slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	serve := func(cause error) {
		ctx, cancel := context.WithCancelCause(context.Background())
		cancel(cause)
		srv.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, "GET", "/v1/teams/demo/board", nil))
	}

	serve(context.Canceled)
	if strings.Contains(buf.String(), "level=ERROR") || !strings.Contains(buf.String(), `msg="request canceled by client"`) {
		t.Fatalf("a client hanging up is not a server error:\n%s", buf.String())
	}
	buf.Reset()
	serve(errDaemonStopping)
	if !strings.Contains(buf.String(), `level=ERROR msg="request failed"`) || !strings.Contains(buf.String(), "shutting down") {
		t.Fatalf("a request cut by a daemon stop is still an error:\n%s", buf.String())
	}
}

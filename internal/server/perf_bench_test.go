package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/benlocal/team-worker/internal/model"
	"github.com/benlocal/team-worker/internal/store"
)

func openBenchStore(b *testing.B) *store.Store {
	b.Helper()
	st, err := store.Open(filepath.Join(b.TempDir(), "team.db"))
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() {
		if err := st.Close(); err != nil {
			b.Error(err)
		}
	})
	return st
}

func seedTasksBench(b *testing.B, st *store.Store, team string, completedCount, pendingCount int) (samplePending model.Task) {
	b.Helper()
	ctx := b.Context()
	if _, err := st.CreateTeam(ctx, store.CreateTeamInput{Name: team, LeaderName: "leader"}); err != nil {
		b.Fatal(err)
	}
	for i := range 5 {
		if _, err := st.AddMember(ctx, team, store.AddMemberInput{Name: fmt.Sprintf("worker-%d", i)}); err != nil {
			b.Fatal(err)
		}
	}
	completed := model.StatusCompleted
	for i := range completedCount {
		t, err := st.CreateTask(ctx, team, store.CreateTaskInput{
			Subject:     fmt.Sprintf("Completed task %d", i),
			Description: "Historical task body with realistic length for serialization checks",
			Owner:       fmt.Sprintf("worker-%d", i%5),
		})
		if err != nil {
			b.Fatal(err)
		}
		if _, err := st.UpdateTask(ctx, team, t.ID, store.UpdateTaskInput{
			Status: &completed,
			Result: &model.TaskResult{Summary: "done"},
		}); err != nil {
			b.Fatal(err)
		}
	}
	for i := range pendingCount {
		owner := ""
		if i > 0 {
			owner = fmt.Sprintf("worker-%d", i%5)
		}
		t, err := st.CreateTask(ctx, team, store.CreateTaskInput{
			Subject: fmt.Sprintf("Pending task %d", i),
			Owner:   owner,
		})
		if err != nil {
			b.Fatal(err)
		}
		samplePending = t
	}
	return samplePending
}

func BenchmarkCreateTaskHTTP(b *testing.B) {
	st := openBenchStore(b)
	seedTasksBench(b, st, "demo", 2000, 5)
	ts := httptest.NewServer(New(st, nil))
	b.Cleanup(ts.Close)
	client := ts.Client()
	client.Timeout = 10 * time.Second
	endpoint := ts.URL + "/v1/teams/demo/tasks"
	payload := []byte(`{"subject":"New benchmark task","owner":"worker-0","priority":"medium"}`)

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		resp, err := client.Post(endpoint, "application/json", bytes.NewReader(payload))
		if err != nil {
			b.Fatal(err)
		}
		var got model.Task
		decErr := json.NewDecoder(resp.Body).Decode(&got)
		closeErr := resp.Body.Close()
		if resp.StatusCode != http.StatusOK || decErr != nil || closeErr != nil || got.ID == "" {
			b.Fatalf("create task failed: status=%d dec=%v close=%v id=%q", resp.StatusCode, decErr, closeErr, got.ID)
		}
	}
}

func BenchmarkUpdateTaskHTTP(b *testing.B) {
	st := openBenchStore(b)
	target := seedTasksBench(b, st, "demo", 2000, 5)
	ts := httptest.NewServer(New(st, nil))
	b.Cleanup(ts.Close)
	client := ts.Client()
	client.Timeout = 10 * time.Second
	endpoint := ts.URL + "/v1/teams/demo/tasks/" + target.ID
	payloads := [][]byte{
		[]byte(`{"subject":"Updated A"}`),
		[]byte(`{"subject":"Updated B"}`),
	}

	b.ReportAllocs()
	b.ResetTimer()
	i := 0
	for b.Loop() {
		req, err := http.NewRequestWithContext(b.Context(), http.MethodPatch, endpoint, bytes.NewReader(payloads[i%2]))
		if err != nil {
			b.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			b.Fatal(err)
		}
		var got model.Task
		decErr := json.NewDecoder(resp.Body).Decode(&got)
		closeErr := resp.Body.Close()
		if resp.StatusCode != http.StatusOK || decErr != nil || closeErr != nil || got.ID != target.ID {
			b.Fatalf("update task failed: status=%d dec=%v close=%v id=%q", resp.StatusCode, decErr, closeErr, got.ID)
		}
		i++
	}
}

func BenchmarkListTasksFilteredHTTP(b *testing.B) {
	st := openBenchStore(b)
	seedTasksBench(b, st, "demo", 2000, 5)
	ts := httptest.NewServer(New(st, nil))
	b.Cleanup(ts.Close)
	client := ts.Client()
	client.Timeout = 10 * time.Second
	endpoint := ts.URL + "/v1/teams/demo/tasks?status=pending"

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		resp, err := client.Get(endpoint)
		if err != nil {
			b.Fatal(err)
		}
		var got []model.Task
		decErr := json.NewDecoder(resp.Body).Decode(&got)
		closeErr := resp.Body.Close()
		if resp.StatusCode != http.StatusOK || decErr != nil || closeErr != nil || len(got) != 5 {
			b.Fatalf("list filtered tasks failed: status=%d dec=%v close=%v len=%d", resp.StatusCode, decErr, closeErr, len(got))
		}
	}
}

func BenchmarkTaskStatsHTTP(b *testing.B) {
	st := openBenchStore(b)
	seedTasksBench(b, st, "demo", 2000, 5)
	ts := httptest.NewServer(New(st, nil))
	b.Cleanup(ts.Close)
	client := ts.Client()
	client.Timeout = 10 * time.Second
	endpoint := ts.URL + "/v1/teams/demo/tasks/stats"

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		resp, err := client.Get(endpoint)
		if err != nil {
			b.Fatal(err)
		}
		var got model.TaskStats
		decErr := json.NewDecoder(resp.Body).Decode(&got)
		closeErr := resp.Body.Close()
		if resp.StatusCode != http.StatusOK || decErr != nil || closeErr != nil || got.Total != 2005 || got.Completed != 2000 || got.Pending != 5 {
			b.Fatalf("task stats failed: status=%d dec=%v close=%v stats=%+v", resp.StatusCode, decErr, closeErr, got)
		}
	}
}

func BenchmarkMessageLogAfterHTTP(b *testing.B) {
	st := openBenchStore(b)
	ctx := b.Context()
	if _, err := st.CreateTeam(ctx, store.CreateTeamInput{Name: "demo", LeaderName: "leader"}); err != nil {
		b.Fatal(err)
	}
	if _, err := st.AddMember(ctx, "demo", store.AddMemberInput{Name: "worker"}); err != nil {
		b.Fatal(err)
	}
	const totalEvents = 5000
	for i := range totalEvents {
		if _, err := st.Send(ctx, "demo", store.SendInput{
			From:    "leader",
			To:      "worker",
			Content: fmt.Sprintf("msg-%d", i),
		}); err != nil {
			b.Fatal(err)
		}
	}
	latest, err := st.MessageLogAfter(ctx, "demo", "latest", 50, false)
	if err != nil {
		b.Fatal(err)
	}
	var latestID int64
	if _, err := fmt.Sscanf(latest.NextCursor, "%d", &latestID); err != nil {
		b.Fatal(err)
	}
	nearEndCursor := fmt.Sprintf("%d", latestID-20)

	ts := httptest.NewServer(New(st, nil))
	b.Cleanup(ts.Close)
	client := ts.Client()
	client.Timeout = 10 * time.Second

	for _, tc := range []struct {
		name      string
		query     string
		wantItems int
	}{
		{"messages-only", "?cursor=" + nearEndCursor + "&limit=50", 20},
		{"with-chat-events", "?cursor=" + nearEndCursor + "&limit=50&includeChatEvents=true", 20},
		{"latest", "?cursor=latest&includeChatEvents=true", 0},
	} {
		b.Run(tc.name, func(b *testing.B) {
			endpoint := ts.URL + "/v1/teams/demo/messages/log" + tc.query
			b.ReportAllocs()
			for b.Loop() {
				resp, err := client.Get(endpoint)
				if err != nil {
					b.Fatal(err)
				}
				var got store.MessageLogPage
				decErr := json.NewDecoder(resp.Body).Decode(&got)
				closeErr := resp.Body.Close()
				if resp.StatusCode != http.StatusOK || decErr != nil || closeErr != nil || len(got.Items) != tc.wantItems || got.NextCursor == "" {
					b.Fatalf("message log failed: status=%d dec=%v close=%v items=%d cursor=%q", resp.StatusCode, decErr, closeErr, len(got.Items), got.NextCursor)
				}
			}
		})
	}
}

func BenchmarkUnassignedPending(b *testing.B) {
	st := openBenchStore(b)
	seedTasksBench(b, st, "demo", 2000, 5)
	ctx := b.Context()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		got, err := st.UnassignedPending(ctx)
		if err != nil || len(got["demo"]) != 1 {
			b.Fatalf("unassigned pending failed: err=%v len=%d", err, len(got["demo"]))
		}
	}
}

func BenchmarkMemoryTaskEvidence(b *testing.B) {
	st := openBenchStore(b)
	seedTasksBench(b, st, "demo", 2000, 5)
	ctx := b.Context()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		got, err := st.MemoryTaskEvidence(ctx)
		if err != nil || len(got) != 5 {
			b.Fatalf("memory task evidence failed: err=%v len=%d", err, len(got))
		}
	}
}

func BenchmarkBoardHTTP(b *testing.B) {
	st := openBenchStore(b)
	seedTasksBench(b, st, "demo", 1000, 5)
	ctx := b.Context()
	for i := range 200 {
		if _, err := st.Send(ctx, "demo", store.SendInput{From: "leader", To: "worker-0", Content: fmt.Sprintf("m-%d", i)}); err != nil {
			b.Fatal(err)
		}
	}
	ts := httptest.NewServer(New(st, nil))
	b.Cleanup(ts.Close)
	client := ts.Client()
	client.Timeout = 10 * time.Second
	endpoint := ts.URL + "/v1/teams/demo/board?messages=50"

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		resp, err := client.Get(endpoint)
		if err != nil {
			b.Fatal(err)
		}
		var got model.Board
		decErr := json.NewDecoder(resp.Body).Decode(&got)
		closeErr := resp.Body.Close()
		if resp.StatusCode != http.StatusOK || decErr != nil || closeErr != nil || len(got.Tasks) != 1005 {
			b.Fatalf("board failed: status=%d dec=%v close=%v tasks=%d", resp.StatusCode, decErr, closeErr, len(got.Tasks))
		}
	}
}

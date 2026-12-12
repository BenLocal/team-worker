package store

import (
	"testing"
	"time"
)

func TestOperatorQuestion(t *testing.T) {
	s := newTestStore(t)
	newTeam(t, s, "worker")
	ctx := t.Context()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	s.Now = func() time.Time { return now }
	q := SendInput{From: "leader", To: "operator", Type: "operator_question", Key: "window", Content: "When?"}
	if _, err := s.Send(ctx, "demo", q); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Send(ctx, "demo", q); err == nil {
		t.Fatal("duplicate accepted")
	}
	check := func(n int) {
		t.Helper()
		msgs, err := s.Receive(ctx, "demo", "operator", "", 10)
		if err != nil || len(msgs) != n {
			t.Fatalf("expected %d: %v %v", n, msgs, err)
		}
	}
	check(1)
	board := func(n int, reminded bool) {
		t.Helper()
		b, err := s.Board(ctx, "demo", 1)
		if err != nil || len(b.OperatorQuestions) != n || (n > 0 && b.OperatorQuestions[0].Reminded != reminded) {
			t.Fatalf("board: %v %v", b.OperatorQuestions, err)
		}
	}
	board(1, false)
	now = now.Add(time.Hour - time.Second)
	if err := s.AdvanceCheckpoints(ctx); err != nil {
		t.Fatal(err)
	}
	check(0)
	now = now.Add(time.Second)
	for range 2 {
		if err := s.AdvanceCheckpoints(ctx); err != nil {
			t.Fatal(err)
		}
	}
	check(1)
	board(1, true)
	reply := SendInput{From: "operator", To: "leader", Type: "operator_reply", Key: "window", Content: "Tomorrow"}
	if _, err := s.Send(ctx, "demo", reply); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Send(ctx, "demo", reply); err == nil {
		t.Fatal("stale reply accepted")
	}

	board(0, false)
	q.Key = "early"
	q.From = "worker"
	if _, err := s.Send(ctx, "demo", q); err == nil {
		t.Fatal("worker question accepted")
	}
	q.From = "leader"
	if _, err := s.Send(ctx, "demo", q); err != nil {
		t.Fatal(err)
	}
	reply.Key = q.Key
	if _, err := s.Send(ctx, "demo", reply); err != nil {
		t.Fatal(err)
	}
	check(1)
	now = now.Add(2 * time.Hour)
	if err := s.AdvanceCheckpoints(ctx); err != nil {
		t.Fatal(err)
	}
	check(0)
	board(0, false)
}

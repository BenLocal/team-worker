package server

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/benlocal/team-worker/internal/store"
)

func (s *Server) checkpointRoutes() {
	s.mux.HandleFunc("GET /v1/teams/{team}/checkpoints", handleQuery(func(r *http.Request) (any, error) {
		return s.store.ListCheckpoints(r.Context(), r.PathValue("team"))
	}))
	s.mux.HandleFunc("POST /v1/teams/{team}/checkpoints", handleJSON(func(r *http.Request, in store.CreateCheckpointInput) (any, error) {
		return s.store.CreateCheckpoint(r.Context(), r.PathValue("team"), in)
	}))
	s.mux.HandleFunc("GET /v1/teams/{team}/checkpoints/{id}", handleQuery(func(r *http.Request) (any, error) {
		return s.store.GetCheckpoint(r.Context(), r.PathValue("team"), r.PathValue("id"))
	}))
	s.mux.HandleFunc("POST /v1/teams/{team}/checkpoints/{id}", handleJSON(func(r *http.Request, in store.CheckpointUpdateInput) (any, error) {
		return s.store.UpdateCheckpoint(r.Context(), r.PathValue("team"), r.PathValue("id"), in)
	}))
}

// runCheckpoints scans persisted deadlines at startup and once per second.
// The daemon's worker group cancels and joins it during shutdown.
func runCheckpoints(ctx context.Context, st *store.Store, log *slog.Logger) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		if err := st.AdvanceCheckpoints(ctx); err != nil && ctx.Err() == nil {
			log.Warn("advance checkpoints", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

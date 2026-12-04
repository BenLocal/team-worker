package server

import (
	"net/http"

	"github.com/benlocal/team-worker/internal/store"
)

func (s *Server) harnessRoutes(m *http.ServeMux) {
	status := handleQuery(func(r *http.Request) (any, error) {
		return s.store.HarnessStatus(r.Context(), r.PathValue("team"), harnessID(r))
	})
	m.HandleFunc("GET /v1/teams/{team}/harness", handleQuery(func(r *http.Request) (any, error) {
		return s.store.ListHarness(r.Context(), r.PathValue("team"))
	}))
	m.HandleFunc("POST /v1/teams/{team}/harness", handleJSON(func(r *http.Request, in store.StartHarnessInput) (any, error) {
		team := r.PathValue("team")
		run, err := s.store.StartHarness(r.Context(), team, in)
		if err == nil {
			s.log.Info("harness started", "team", team, "harness", run.ID, "cli", run.CLI, "agents", run.AgentCount)
		}
		return run, err
	}))
	m.HandleFunc("GET /v1/teams/{team}/harness/current", status)
	m.HandleFunc("GET /v1/teams/{team}/harness/{id}", status)
	m.HandleFunc("POST /v1/teams/{team}/harness/{id}/advance", handleQuery(func(r *http.Request) (any, error) {
		team := r.PathValue("team")
		out, err := s.store.AdvanceHarness(r.Context(), team, harnessID(r))
		if err == nil {
			s.log.Info("harness advanced", "team", team, "harness", out.ID, "from", out.From, "to", out.Phase,
				"status", out.Status, "rolled_back", out.RolledBack, "attempt", out.Attempt)
		}
		return out, err
	}))
	m.HandleFunc("POST /v1/teams/{team}/harness/{id}/approve", handleJSON(func(r *http.Request, in struct {
		Caller   string `json:"caller"`
		Feedback string `json:"feedback"`
	}) (any, error) {
		team := r.PathValue("team")
		plan, err := s.store.ApproveHarnessPlan(r.Context(), team, harnessID(r), in.Caller, in.Feedback)
		if err == nil {
			s.log.Info("harness plan approved", "team", team, "plan", plan.ID, "agent", plan.Agent, "by", plan.DecidedBy)
		}
		return plan, err
	}))
	m.HandleFunc("POST /v1/teams/{team}/harness/{id}/abort", handleJSON(func(r *http.Request, in struct {
		Reason string `json:"reason"`
	}) (any, error) {
		team := r.PathValue("team")
		st, err := s.store.AbortHarness(r.Context(), team, harnessID(r), in.Reason)
		if err == nil {
			s.log.Info("harness aborted", "team", team, "harness", st.ID, "phase", st.Phase)
		}
		return st, err
	}))
	m.HandleFunc("GET /v1/teams/{team}/harness/{id}/artifacts", handleQuery(func(r *http.Request) (any, error) {
		return s.store.ListArtifacts(r.Context(), r.PathValue("team"), harnessID(r))
	}))
	m.HandleFunc("GET /v1/teams/{team}/harness/{id}/artifacts/{name}", handleQuery(func(r *http.Request) (any, error) {
		return s.store.GetArtifact(r.Context(), r.PathValue("team"), harnessID(r), r.PathValue("name"))
	}))
	m.HandleFunc("PUT /v1/teams/{team}/harness/{id}/artifacts/{name}", handleJSON(func(r *http.Request, in struct {
		Content string `json:"content"`
	}) (any, error) {
		team := r.PathValue("team")
		a, err := s.store.PutArtifact(r.Context(), team, harnessID(r), r.PathValue("name"), in.Content)
		if err == nil {
			s.log.Info("harness artifact registered", "team", team, "artifact", a.Name, "bytes", a.Size)
		}
		return a, err
	}))
	m.HandleFunc("POST /v1/teams/{team}/harness/{id}/tasks", handleJSON(func(r *http.Request, in store.CreateTaskInput) (any, error) {
		return s.store.CreateHarnessTask(r.Context(), r.PathValue("team"), harnessID(r), in)
	}))
	m.HandleFunc("POST /v1/teams/{team}/harness/{id}/agents", handleJSON(func(r *http.Request, in store.HarnessAgentInput) (any, error) {
		return s.store.AddHarnessAgent(r.Context(), r.PathValue("team"), harnessID(r), in)
	}))
}

// harnessID maps the "current" path segment to an empty id, which the
// store resolves to the running (or newest) run.
func harnessID(r *http.Request) string {
	if id := r.PathValue("id"); id != "current" {
		return id
	}
	return ""
}

package server

import (
	"net/http"

	"github.com/benlocal/team-worker/internal/model"
	"github.com/benlocal/team-worker/internal/store"
)

func (s *Server) decisionRoutes() {
	m := s.mux
	m.HandleFunc("GET /v1/teams/{team}/requests", s.listDecisions)
	m.HandleFunc("POST /v1/teams/{team}/requests", s.createDecision)
	m.HandleFunc("GET /v1/teams/{team}/requests/{id}", s.getDecision)
	m.HandleFunc("POST /v1/teams/{team}/requests/{id}/decide", s.decideRequest)
}

func (s *Server) listDecisions(w http.ResponseWriter, r *http.Request) {
	list, err := s.store.ListDecisionRequests(r.Context(), r.PathValue("team"), model.DecisionStatus(r.URL.Query().Get("status")))
	respond(w, list, err)
}

func (s *Server) createDecision(w http.ResponseWriter, r *http.Request) {
	var in store.CreateDecisionInput
	if !decode(w, r, &in) {
		return
	}
	team := r.PathValue("team")
	req, err := s.store.CreateDecisionRequest(r.Context(), team, in)
	if err == nil {
		s.log.Info("decision requested", "team", team, "request", req.ID, "from", req.From,
			"options", len(req.Options), "human_only", req.HumanOnly)
	}
	respond(w, req, err)
}

func (s *Server) getDecision(w http.ResponseWriter, r *http.Request) {
	req, err := s.store.GetDecisionRequest(r.Context(), r.PathValue("team"), r.PathValue("id"))
	respond(w, req, err)
}

// decideRequest decides as the operator unless the body names another decider.
func (s *Server) decideRequest(w http.ResponseWriter, r *http.Request) {
	var in store.DecideInput
	if !decode(w, r, &in) {
		return
	}
	if in.DecidedBy == "" {
		in.DecidedBy = store.OperatorInbox
	}
	team := r.PathValue("team")
	req, err := s.store.DecideRequest(r.Context(), team, r.PathValue("id"), in)
	if err == nil {
		s.log.Info("decision made", "team", team, "request", req.ID, "from", req.From, "status", req.Status,
			"choice", req.Choice, "by", req.DecidedBy)
	}
	respond(w, req, err)
}

package server

import (
	"net/http"

	"github.com/benlocal/team-worker/internal/model"
	"github.com/benlocal/team-worker/internal/store"
)

func (s *Server) joinRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /v1/teams/{team}/join-requests", handleQuery(func(r *http.Request) (any, error) {
		return s.store.ListJoinRequests(r.Context(), r.PathValue("team"), model.JoinStatus(r.URL.Query().Get("status")))
	}))
	m.HandleFunc("POST /v1/teams/{team}/join-requests", handleJSON(func(r *http.Request, in store.JoinRequestInput) (any, error) {
		out, err := s.store.RequestJoin(r.Context(), r.PathValue("team"), in)
		if err == nil {
			s.log.Info("join requested", "team", out.TeamName, "request", out.RequestID, "name", out.ProposedName)
		}
		return out, err
	}))
	m.HandleFunc("GET /v1/teams/{team}/join-requests/{id}", handleQuery(func(r *http.Request) (any, error) {
		return s.store.GetJoinRequest(r.Context(), r.PathValue("team"), r.PathValue("id"))
	}))
	m.HandleFunc("POST /v1/teams/{team}/join-requests/{id}/approve", handleJSON(func(r *http.Request, in store.JoinDecisionInput) (any, error) {
		out, err := s.store.ApproveJoin(r.Context(), r.PathValue("team"), r.PathValue("id"), in)
		if err == nil {
			s.log.Info("join approved", "team", out.TeamName, "request", out.RequestID, "member", out.AssignedName, "by", in.Caller)
		}
		return out, err
	}))
	m.HandleFunc("POST /v1/teams/{team}/join-requests/{id}/reject", handleJSON(func(r *http.Request, in store.JoinDecisionInput) (any, error) {
		out, err := s.store.RejectJoin(r.Context(), r.PathValue("team"), r.PathValue("id"), in)
		if err == nil {
			s.log.Info("join rejected", "team", out.TeamName, "request", out.RequestID, "by", in.Caller)
		}
		return out, err
	}))
}

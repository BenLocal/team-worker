package server

import (
	"net/http"

	"github.com/benlocal/team-worker/internal/model"
	"github.com/benlocal/team-worker/internal/store"
)

func (s *Server) planRoutes() {
	m := s.mux
	m.HandleFunc("GET /v1/teams/{team}/plans", handleQuery(func(r *http.Request) (any, error) {
		q := r.URL.Query()
		return s.store.ListPlans(r.Context(), r.PathValue("team"), q.Get("agent"), model.PlanStatus(q.Get("status")))
	}))
	m.HandleFunc("POST /v1/teams/{team}/plans", handleJSON(func(r *http.Request, in store.SubmitPlanInput) (any, error) {
		team := r.PathValue("team")
		plan, err := s.store.SubmitPlan(r.Context(), team, in)
		if err == nil {
			s.log.Info("plan submitted", "team", team, "plan", plan.ID, "agent", plan.Agent, "chars", len([]rune(plan.Body)))
		}
		return plan, err
	}))
	m.HandleFunc("GET /v1/teams/{team}/plans/{id}", handleQuery(func(r *http.Request) (any, error) {
		return s.store.GetPlan(r.Context(), r.PathValue("team"), r.PathValue("id"))
	}))
	decide := func(approve bool) http.HandlerFunc {
		return handleJSON(func(r *http.Request, in store.DecidePlanInput) (any, error) {
			team := r.PathValue("team")
			plan, err := s.store.DecidePlan(r.Context(), team, r.PathValue("id"), approve, in)
			if err == nil {
				s.log.Info("plan decided", "team", team, "plan", plan.ID, "agent", plan.Agent, "status", plan.Status, "by", plan.DecidedBy)
			}
			return plan, err
		})
	}
	m.HandleFunc("POST /v1/teams/{team}/plans/{id}/approve", decide(true))
	m.HandleFunc("POST /v1/teams/{team}/plans/{id}/reject", decide(false))
	m.HandleFunc("PUT /v1/teams/{team}/members/{name}/plan-required", handleJSON(func(r *http.Request, in struct {
		User     string `json:"user"`
		Required bool   `json:"required"`
	}) (any, error) {
		team, name := r.PathValue("team"), r.PathValue("name")
		err := s.store.SetPlanRequired(r.Context(), team, name, in.User, in.Required)
		if err == nil {
			s.log.Info("plan requirement changed", "team", team, "member", name, "required", in.Required)
		}
		return map[string]any{"team": team, "member": name, "planRequired": in.Required}, err
	}))
}

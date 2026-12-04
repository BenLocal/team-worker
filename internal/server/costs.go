package server

import (
	"net/http"

	"github.com/benlocal/team-worker/internal/model"
)

func (s *Server) costRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /v1/teams/{team}/costs", handleQuery(func(r *http.Request) (any, error) {
		return s.store.Costs(r.Context(), r.PathValue("team"), r.URL.Query().Get("agent"))
	}))
	m.HandleFunc("POST /v1/teams/{team}/costs", handleJSON(func(r *http.Request, in model.CostEvent) (any, error) {
		return s.store.ReportCost(r.Context(), r.PathValue("team"), in)
	}))
	m.HandleFunc("PUT /v1/teams/{team}/costs/sessions", handleJSON(func(r *http.Request, in model.CostEvent) (any, error) {
		return s.store.RecordSessionUsage(r.Context(), r.PathValue("team"), in)
	}))
	m.HandleFunc("GET /v1/teams/{team}/budget", handleQuery(func(r *http.Request) (any, error) {
		return s.store.Budget(r.Context(), r.PathValue("team"))
	}))
	m.HandleFunc("PUT /v1/teams/{team}/budget", handleJSON(func(r *http.Request, in struct {
		BudgetCents float64 `json:"budgetCents"`
		Enforce     bool    `json:"enforce"`
	}) (any, error) {
		return s.store.SetBudget(r.Context(), r.PathValue("team"), in.BudgetCents, in.Enforce)
	}))
}

package server

import (
	"net/http"

	"github.com/benlocal/team-worker/internal/model"
)

func (s *Server) saveSession(w http.ResponseWriter, r *http.Request) {
	var in model.Session
	if !decode(w, r, &in) {
		return
	}
	in.Team, in.Agent, in.User = r.PathValue("team"), r.PathValue("name"), r.URL.Query().Get("user")
	out, err := s.store.SaveSession(r.Context(), in)
	if err == nil {
		err = s.memoryFiles().RememberSession(model.MemoryIdentity{Team: in.Team, Name: in.Agent, User: in.User}, out)
	}
	respond(w, out, err)
}

// clearSessions deletes one agent's saved session, or the whole team's when
// the route names no agent.
func (s *Server) clearSessions(w http.ResponseWriter, r *http.Request) {
	n, err := s.store.ClearSessions(r.Context(), r.PathValue("team"), r.PathValue("name"), r.URL.Query().Get("user"))
	respond(w, map[string]int{"cleared": n}, err)
}

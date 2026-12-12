package server

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/benlocal/team-worker/internal/config"
	"github.com/benlocal/team-worker/internal/model"
	"github.com/benlocal/team-worker/internal/retro"
	"github.com/benlocal/team-worker/internal/store"
)

func (s *Server) retroRoutes() {
	s.mux.HandleFunc("POST /v1/teams/{team}/retro", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Day      string `json:"day"`
			Timezone string `json:"timezone"`
		}
		if !decode(w, r, &in) {
			return
		}
		out, err := s.generateRetro(r.Context(), r.PathValue("team"), in.Day, in.Timezone)
		respond(w, out, err)
	})
	s.mux.HandleFunc("GET /v1/teams/{team}/retro/{day}", handleQuery(func(r *http.Request) (any, error) {
		return s.store.GetRetroReport(r.Context(), r.PathValue("team"), r.PathValue("day"))
	}))
	s.mux.HandleFunc("GET /v1/teams/{team}/retro/changes", handleQuery(func(r *http.Request) (any, error) {
		return s.store.RetroChanges(r.Context(), r.PathValue("team"))
	}))
	s.mux.HandleFunc("POST /v1/teams/{team}/retro/changes", handleJSON(func(r *http.Request, in store.RetroChangeInput) (any, error) {
		return s.store.RecordRetroChange(r.Context(), r.PathValue("team"), in)
	}))
	s.mux.HandleFunc("POST /v1/teams/{team}/retro/changes/{id}/rollback", handleJSON(func(r *http.Request, in struct {
		Caller   string `json:"caller"`
		Evidence string `json:"evidence"`
	}) (any, error) {
		return s.store.RecordRetroRollback(r.Context(), r.PathValue("team"), r.PathValue("id"), in.Caller, in.Evidence)
	}))
}

func (s *Server) generateRetro(ctx context.Context, team, day, zone string) (model.RetroReport, error) {
	var out model.RetroReport
	if err := model.ValidateIdentifier(team, "team name", false); err != nil {
		return out, &store.Error{Kind: store.KindInvalid, Msg: err.Error()}
	}
	if zone == "" {
		zone = "UTC"
	}
	loc, err := time.LoadLocation(zone)
	if err != nil || zone == "Local" {
		return out, &store.Error{Kind: store.KindInvalid, Msg: "Use an explicit IANA timezone or UTC"}
	}
	today := s.store.Now().In(loc).Format(time.DateOnly)
	if day == "" {
		day = s.store.Now().In(loc).AddDate(0, 0, -1).Format(time.DateOnly)
	}
	from, err := time.ParseInLocation(time.DateOnly, day, loc)
	if err != nil || day >= today {
		return out, &store.Error{Kind: store.KindInvalid, Msg: "Retro day must be a completed calendar day"}
	}
	to := from.AddDate(0, 0, 1)
	out, err = s.store.GetRetroReport(ctx, team, day)
	if store.KindOf(err) == store.KindNotFound {
		if s.transcripts == nil {
			return out, &store.Error{Kind: store.KindConflict, Msg: "Transcript database is unavailable"}
		}
		turns, findings, ended, err := s.transcripts.RetroActivity(ctx, team, from, to)
		if err != nil {
			return out, err
		}
		runSet := map[string]bool{}
		var runs []string
		for _, t := range turns {
			if !runSet[t.RunID] {
				runSet[t.RunID] = true
				runs = append(runs, t.RunID)
			}
		}
		in, err := s.store.RetroInputs(ctx, team, from, to, runs)
		if err != nil {
			return out, err
		}
		out = retro.Build(team, day, zone, from, to, in, turns, findings, ended)
		sizes, err := s.transcripts.RetroToolSizes(ctx, team, from, to)
		if err != nil {
			return out, err
		}
		for name, metric := range sizes {
			out.Metrics[name] = metric
		}
		if previous, e := s.store.GetRetroReport(ctx, team, from.AddDate(0, 0, -1).Format(time.DateOnly)); e == nil && previous.Timezone == zone {
			out.Previous = previous.Metrics
		} else if e != nil && store.KindOf(e) != store.KindNotFound {
			return out, e
		}
		out.Path = filepath.ToSlash(filepath.Join("retro", team, day+".md"))
		out, err = s.store.SaveRetroReport(ctx, out)
		if err != nil {
			return out, err
		}
	} else if err != nil {
		return out, err
	}
	if out.Timezone != zone {
		return out, &store.Error{Kind: store.KindConflict, Msg: "This report day already exists in another timezone"}
	}
	dir := s.runDataDir
	if dir == "" {
		dir = config.DataDir()
	}
	if err := writeRetroFile(filepath.Join(dir, out.Path), retro.Markdown(out)); err != nil {
		return out, err
	}
	note := fmt.Sprintf("Team retro %s (%s) is ready. Open %s or run team-worker retro show %s %s.",
		out.Day, out.Timezone, out.Path, out.Team, out.Day)
	if len(out.Suggestions) > 0 {
		note += "\n" + strings.Join(out.Suggestions, "\n")
	}
	for _, change := range out.Changes {
		if change.State == "rollback_required" {
			note += "\nReview rollback for change " + change.ID + " (" + change.Metric + ")."
		}
	}
	return out, s.store.NotifyRetro(ctx, team, day, note)
}

func writeRetroFile(path, body string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".retro-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.WriteString(body); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

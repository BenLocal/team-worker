package board

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/benlocal/team-worker/internal/config"
)

// magpieAuth answers Nginx's auth_request for /magpie/ when
// TEAM_WORKER_MAGPIE_SESSION_LOGIN=1: reaching it means the board session is
// valid, and the Magpie key it returns in a header becomes Magpie's sign-in
// cookie, so a signed-in viewer never types it.
func magpieAuth(w http.ResponseWriter, r *http.Request) {
	if !config.MagpieSessionLogin() {
		http.NotFound(w, r)
		return
	}
	data, err := os.ReadFile(config.MagpieWebKeyPath())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		reply(w, nil, fmt.Errorf("unable to read Magpie Web Key"))
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if key := strings.TrimSpace(string(data)); key != "" {
		w.Header().Set("X-Magpie-Key", key)
	}
	w.WriteHeader(http.StatusNoContent)
}

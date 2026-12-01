package board

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func writeHomeFile(t *testing.T, home, path, contents string) {
	t.Helper()
	file := filepath.Join(home, path)
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
}

func signedIn(path string) *http.Request {
	r := httptest.NewRequest("GET", path, nil)
	r.Header.Set("Authorization", "Bearer test-only-key")
	return r
}

func TestMagpieAuthNeedsTheSessionAndReturnsTheKey(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	writeHomeFile(t, home, ".config/magpie/web.key", "test-magpie-key\n")
	h, err := Protect(newHandler(nil, nil), "test-only-key", "/team-worker")
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, signedIn("/api/service-auth/magpie"))
	if w.Code != 404 || w.Header().Get("X-Magpie-Key") != "" {
		t.Fatalf("Magpie key returned while session sign-in is off: %d", w.Code)
	}
	t.Setenv("TEAM_WORKER_MAGPIE_SESSION_LOGIN", "1")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/api/service-auth/magpie", nil))
	if w.Code != 401 || w.Header().Get("X-Magpie-Key") != "" {
		t.Fatalf("Magpie key without a session: %d", w.Code)
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, signedIn("/api/service-auth/magpie"))
	if w.Code != 204 || w.Header().Get("X-Magpie-Key") != "test-magpie-key" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("Magpie auth: %d %q", w.Code, w.Header().Get("X-Magpie-Key"))
	}
}

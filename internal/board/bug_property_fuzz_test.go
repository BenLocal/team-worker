package board

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/benlocal/team-worker/internal/client"
)

// FuzzProtectRedirectAndHeaders turns fixes 33f2ef7, ddf0264, 740af38 into a
// property test: ?next= never permits open redirects, Referrer-Policy is always
// same-origin, sign-in always ships an inline icon, and sessions migrate to /.
func FuzzProtectRedirectAndHeaders(f *testing.F) {
	f.Add("/magpie/")
	f.Add("//evil.example/steal")
	f.Add("https://evil.example/")
	f.Add("/ok\r\nEvil: 1")
	f.Add("/\\evil")
	f.Fuzz(func(t *testing.T, next string) {
		h, err := Protect(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		}), "secret-key", "/board")
		if err != nil {
			t.Fatal(err)
		}

		// Sign-in page always includes inline SVG icon and Referrer-Policy: same-origin.
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		if got := rec.Header().Get("Referrer-Policy"); got != "same-origin" {
			t.Fatalf("Referrer-Policy = %q, want same-origin", got)
		}
		if !strings.Contains(rec.Body.String(), "data:image/svg+xml") {
			t.Fatalf("sign-in page missing inline SVG icon")
		}

		// Acquire a valid session cookie via ?k=.
		loginRec := httptest.NewRecorder()
		h.ServeHTTP(loginRec, httptest.NewRequest(http.MethodGet, "/?k=secret-key", nil))
		cookies := loginRec.Result().Cookies()
		if len(cookies) == 0 {
			t.Fatal("expected session cookie")
		}
		if cookies[0].Path != "/" {
			t.Fatalf("session cookie path = %q, want /", cookies[0].Path)
		}

		// Authenticated GET /?next=... must only redirect to safe same-origin paths.
		req := httptest.NewRequest(http.MethodGet, "/?next="+url.QueryEscape(next), nil)
		req.AddCookie(cookies[0])
		nextRec := httptest.NewRecorder()
		h.ServeHTTP(nextRec, req)
		if got := nextRec.Header().Get("Referrer-Policy"); got != "same-origin" {
			t.Fatalf("authenticated Referrer-Policy = %q, want same-origin", got)
		}
		if nextRec.Code == http.StatusSeeOther {
			loc := nextRec.Header().Get("Location")
			if !strings.HasPrefix(loc, "/") || strings.HasPrefix(loc, "//") || strings.ContainsAny(loc, "\\\r\n") {
				t.Fatalf("unsafe redirect location %q for next=%q", loc, next)
			}
		}
	})
}

// FuzzBoardTranscriptLimitValidation turns fixes f12d409 & ce63b58 into a
// property test: non-positive or non-integer transcript limits always return
// HTTP 400 and valid limits are capped at 1000.
func FuzzBoardTranscriptLimitValidation(f *testing.F) {
	f.Add("0")
	f.Add("-5")
	f.Add("abc")
	f.Add("1")
	f.Add("1000")
	f.Add("999999")
	f.Fuzz(func(t *testing.T, raw string) {
		var seenLimit int
		backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			seenLimit, _ = strconv.Atoi(r.URL.Query().Get("limit"))
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"team":"demo","agent":"worker","sessions":[],"messages":[]}`))
		}))
		defer backend.Close()

		h := Handler(client.NewHTTP(backend.URL, backend.Client()), nil)
		req := httptest.NewRequest(http.MethodGet, "/api/teams/demo/agents/worker/transcript?limit="+url.QueryEscape(raw), nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if raw == "" {
			if rec.Code != http.StatusOK || seenLimit != 60 {
				t.Fatalf("empty limit: code=%d seen=%d", rec.Code, seenLimit)
			}
			return
		}
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed <= 0 {
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("invalid limit %q returned %d, want 400", raw, rec.Code)
			}
			return
		}
		if rec.Code != http.StatusOK || seenLimit > 1000 || seenLimit != min(parsed, 1000) {
			t.Fatalf("valid limit %q: code=%d seen=%d, want 200 and %d", raw, rec.Code, seenLimit, min(parsed, 1000))
		}
	})
}

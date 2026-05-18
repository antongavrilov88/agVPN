// Admin HTTP middlewares: RequireAPIKey (Bearer auth) and requestLogger
// (method/path/status/duration). Both are pure net/http http.Handler wraps —
// no external router dependency.
package admin

import (
	"crypto/subtle"
	"net/http"
	"strings"
	"time"

	"github.com/rs/zerolog"
)

const bearerPrefix = "Bearer "

// RequireAPIKey gates the admin routes behind a Bearer token. Why each
// design choice matters:
//
//   - Empty expectedKey panics at construction. A silently-disabled auth
//     middleware is worse than no middleware at all — fail-fast is the
//     same idiom MustLoad uses, and matches AGENTS.md §5 ("config fails fast").
//
//   - subtle.ConstantTimeCompare prevents an attacker from inferring the
//     key length (or partial-byte content) from the response timing of a
//     naive `==` compare. Low real risk on a single-admin internal API,
//     but the one-line habit is worth keeping consistent across the codebase.
//
//   - The Authorization header must literally start with "Bearer ". Both
//     missing-header and wrong-prefix collapse to 401 "unauthorized" — we
//     do NOT differentiate "no header" from "bad scheme" in the response,
//     since either way the caller has the same fix-it-up step.
func RequireAPIKey(expectedKey string) func(http.Handler) http.Handler {
	if expectedKey == "" {
		panic("admin: RequireAPIKey: ADMIN_API_KEY must not be empty")
	}
	expected := []byte(expectedKey)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			auth := r.Header.Get("Authorization")
			if !strings.HasPrefix(auth, bearerPrefix) {
				writeError(w, http.StatusUnauthorized, "unauthorized")
				return
			}
			supplied := []byte(strings.TrimPrefix(auth, bearerPrefix))
			// subtle.ConstantTimeCompare returns 1 only when lengths match
			// AND the bytes match. Pad both to the same length so the
			// underlying loop runs regardless — without this, a shorter
			// supplied key would short-circuit and leak the length.
			if subtle.ConstantTimeCompare(padTo(supplied, len(expected)), padTo(expected, len(expected))) != 1 ||
				len(supplied) != len(expected) {
				writeError(w, http.StatusUnauthorized, "unauthorized")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// padTo right-pads b with NUL bytes so the constant-time compare can run
// against a fixed-length slice. The actual length-equality check happens
// independently to avoid the length-extension subtlety this introduces.
func padTo(b []byte, n int) []byte {
	if len(b) >= n {
		return b[:n]
	}
	out := make([]byte, n)
	copy(out, b)
	return out
}

// requestLogger emits one structured log line per request with method, path,
// status, and duration. Wraps webhooks + health + admin — webhooks are the
// loudest and most failure-prone surface, exactly the visibility we need.
//
// /metrics is excluded at the caller level (router.go) rather than here —
// Prometheus scrapes every 15s and the log spam isn't useful. Keeping the
// carve-out at the route-mount site keeps this middleware shape-neutral.
func requestLogger(logger zerolog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
			next.ServeHTTP(rec, r)
			logger.Info().
				Str("method", r.Method).
				Str("path", r.URL.Path).
				Int("status", rec.status).
				Dur("duration", time.Since(start)).
				Msg("http request")
		})
	}
}

// statusRecorder is the minimal ResponseWriter wrapper needed to learn the
// status code after WriteHeader. We avoid pulling in a 3rd-party wrapper —
// the surface is small enough that a 20-line type pays for itself.
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) {
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}

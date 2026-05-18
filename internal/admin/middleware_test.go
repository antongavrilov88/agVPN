// Admin middleware tests. Each pins one of the four design contracts:
//   - empty key at construction -> panic (fail-fast)
//   - missing/wrong Authorization header -> 401
//   - correct key -> handler runs
package admin

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestRequireAPIKey_EmptyExpectedKey_Panics pins the Part A contract: an
// empty key at construction means a misconfigured admin API, and we'd rather
// crash at startup than expose unauthenticated /admin/* routes.
func TestRequireAPIKey_EmptyExpectedKey_Panics(t *testing.T) {
	defer func() {
		if r := recover(); r == nil {
			t.Error("expected panic on empty expectedKey, got none")
		}
	}()
	_ = RequireAPIKey("")
}

// TestRequireAPIKey_MissingHeader_Returns401 covers the most common
// misconfiguration: a client that forgot to set Authorization entirely.
func TestRequireAPIKey_MissingHeader_Returns401(t *testing.T) {
	mw := RequireAPIKey("secret")
	rr := httptest.NewRecorder()
	mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("next handler should not run on missing header")
	})).ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/admin/users", nil))
	if rr.Code != http.StatusUnauthorized {
		t.Errorf("status: got %d, want 401", rr.Code)
	}
}

// TestRequireAPIKey_WrongPrefix_Returns401 catches the "Basic ..." or
// raw-token-without-prefix mistake — same 401 as missing header.
func TestRequireAPIKey_WrongPrefix_Returns401(t *testing.T) {
	mw := RequireAPIKey("secret")
	for _, header := range []string{"secret", "Basic secret", "Token secret"} {
		rr := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/admin/users", nil)
		req.Header.Set("Authorization", header)
		mw(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			t.Errorf("next handler should not run for %q", header)
		})).ServeHTTP(rr, req)
		if rr.Code != http.StatusUnauthorized {
			t.Errorf("%q: status got %d, want 401", header, rr.Code)
		}
	}
}

// TestRequireAPIKey_WrongKey_Returns401: the right scheme, wrong key.
func TestRequireAPIKey_WrongKey_Returns401(t *testing.T) {
	mw := RequireAPIKey("secret")
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/admin/users", nil)
	req.Header.Set("Authorization", "Bearer wrong")
	mw(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("next handler should not run on wrong key")
	})).ServeHTTP(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Errorf("status: got %d, want 401", rr.Code)
	}
}

// TestRequireAPIKey_CorrectKey_Passes: the happy path — next.ServeHTTP runs.
func TestRequireAPIKey_CorrectKey_Passes(t *testing.T) {
	mw := RequireAPIKey("secret")
	ran := false
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/admin/users", nil)
	req.Header.Set("Authorization", "Bearer secret")
	mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ran = true
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(rr, req)
	if !ran {
		t.Error("next handler did not run on correct key")
	}
	if rr.Code != http.StatusOK {
		t.Errorf("status: got %d, want 200", rr.Code)
	}
}

// TestRequireAPIKey_DifferingLengths_NotEqual covers the constant-time edge:
// a supplied key of a different length than expected MUST still be rejected
// (the padTo helper makes the byte-loop run; the explicit length check
// catches the "padded-bytes-match" case).
func TestRequireAPIKey_DifferingLengths_NotEqual(t *testing.T) {
	mw := RequireAPIKey("secret")
	for _, key := range []string{"sec", "secretextra", ""} {
		rr := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/admin/users", nil)
		req.Header.Set("Authorization", "Bearer "+key)
		mw(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			t.Errorf("next handler should not run for key %q", key)
		})).ServeHTTP(rr, req)
		if rr.Code != http.StatusUnauthorized {
			t.Errorf("%q: status got %d, want 401", key, rr.Code)
		}
	}
}

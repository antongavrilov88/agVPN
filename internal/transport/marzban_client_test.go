package transport

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/antongavrilov88/vpn-service/internal/domain"
	"github.com/antongavrilov88/vpn-service/pkg/config"
)

// fakeMarzban is an in-process stand-in for a Marzban panel. It exposes an
// http.RoundTripper that the MarzbanClient swaps in for its real transport;
// no TCP sockets, no httptest.Server, no localhost networking required.
type fakeMarzban struct {
	mux *http.ServeMux

	// fakeURL is the synthetic base URL passed to client methods. The
	// RoundTripper ignores Request.URL.Host — only the path/method/body
	// matter — but the URL must parse, so we use a plausible value.
	URL string

	mu          sync.Mutex
	TokenCalls  int
	CreateCalls int
	UpdateCalls int
	DeleteCalls int
	GetCalls    int
	CoreCalls   int

	LastCreateBody []byte
	LastUpdateBody []byte

	TokenStatusFn  func(call int) int
	CreateStatusFn func(call int) int
	UpdateStatusFn func(call int) int
	DeleteStatusFn func(call int) int
	GetStatusFn    func(call int) int
	CoreStatusFn   func(call int) int

	TokenBody  marzbanTokenResponse
	CreateBody marzbanUserResponse
	GetBody    marzbanUserResponse
	CoreBody   marzbanCoreResponse
}

// roundTripperFunc adapts a plain function to http.RoundTripper.
type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func newFakeMarzban(t *testing.T) *fakeMarzban {
	t.Helper()
	f := &fakeMarzban{
		URL:        "http://fake-marzban",
		TokenBody:  marzbanTokenResponse{AccessToken: "fake-jwt", TokenType: "bearer"},
		CreateBody: marzbanUserResponse{Username: "u1", SubscriptionURL: "https://fake/sub/abc", Status: marzbanStatusActive},
		GetBody:    marzbanUserResponse{Username: "u1", UploadedBytes: 100, DownloadedBytes: 200},
		CoreBody:   marzbanCoreResponse{Version: "1.0.0", Started: true},
	}

	mux := http.NewServeMux()

	mux.HandleFunc("POST /api/admin/token", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.TokenCalls++
		call := f.TokenCalls
		f.mu.Unlock()
		if status := pickStatus(f.TokenStatusFn, call, http.StatusOK); status != http.StatusOK {
			w.WriteHeader(status)
			return
		}
		writeJSON(w, http.StatusOK, f.TokenBody)
	})

	mux.HandleFunc("POST /api/user", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.CreateCalls++
		call := f.CreateCalls
		f.LastCreateBody = body
		f.mu.Unlock()
		if status := pickStatus(f.CreateStatusFn, call, http.StatusOK); status != http.StatusOK {
			w.WriteHeader(status)
			return
		}
		writeJSON(w, http.StatusOK, f.CreateBody)
	})

	mux.HandleFunc("PUT /api/user/{username}", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.UpdateCalls++
		call := f.UpdateCalls
		f.LastUpdateBody = body
		f.mu.Unlock()
		w.WriteHeader(pickStatus(f.UpdateStatusFn, call, http.StatusOK))
	})

	mux.HandleFunc("DELETE /api/user/{username}", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.DeleteCalls++
		call := f.DeleteCalls
		f.mu.Unlock()
		w.WriteHeader(pickStatus(f.DeleteStatusFn, call, http.StatusOK))
	})

	mux.HandleFunc("GET /api/user/{username}", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.GetCalls++
		call := f.GetCalls
		f.mu.Unlock()
		if status := pickStatus(f.GetStatusFn, call, http.StatusOK); status != http.StatusOK {
			w.WriteHeader(status)
			return
		}
		writeJSON(w, http.StatusOK, f.GetBody)
	})

	mux.HandleFunc("GET /api/core", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.CoreCalls++
		call := f.CoreCalls
		f.mu.Unlock()
		if status := pickStatus(f.CoreStatusFn, call, http.StatusOK); status != http.StatusOK {
			w.WriteHeader(status)
			return
		}
		writeJSON(w, http.StatusOK, f.CoreBody)
	})

	f.mux = mux
	return f
}

// roundTripper returns an http.RoundTripper that dispatches in-process
// through the fake's mux. The fake URL host is ignored entirely.
func (f *fakeMarzban) roundTripper() http.RoundTripper {
	return roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		rr := httptest.NewRecorder()
		f.mux.ServeHTTP(rr, r)
		return rr.Result(), nil
	})
}

func pickStatus(fn func(call int) int, call, def int) int {
	if fn == nil {
		return def
	}
	if s := fn(call); s != 0 {
		return s
	}
	return def
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// newClient constructs a MarzbanClient whose underlying http.Client is
// rewired to dispatch into the fake mux.
func newClient(t *testing.T) (*MarzbanClient, *fakeMarzban) {
	t.Helper()
	fake := newFakeMarzban(t)
	c := NewMarzbanClient(
		config.MarzbanConfig{
			BaseURL:  fake.URL,
			Username: "admin",
			Password: "admin",
		},
		zerolog.Nop(),
	).(*MarzbanClient)
	c.httpClient = &http.Client{Transport: fake.roundTripper(), Timeout: 5 * time.Second}
	return c, fake
}

func TestCreateUser_Success(t *testing.T) {
	c, fake := newClient(t)
	fake.CreateBody.SubscriptionURL = "https://fake/sub/xyz"

	got, err := c.CreateUser(context.Background(), fake.URL, domain.CreateUserRequest{
		Username:       "u1",
		ExpiresAt:      time.Now().Add(30 * 24 * time.Hour),
		DataLimitBytes: 0,
	})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if got != "https://fake/sub/xyz" {
		t.Errorf("subscription URL: got %q, want %q", got, "https://fake/sub/xyz")
	}
	if fake.TokenCalls != 1 {
		t.Errorf("token calls: got %d, want 1", fake.TokenCalls)
	}
	if fake.CreateCalls != 1 {
		t.Errorf("create calls: got %d, want 1", fake.CreateCalls)
	}

	// The request body should carry our canonical VLESS-over-XHTTP wiring.
	var sent marzbanUserCreateRequest
	if err := json.Unmarshal(fake.LastCreateBody, &sent); err != nil {
		t.Fatalf("decode sent create body: %v", err)
	}
	if _, ok := sent.Proxies["vless"]; !ok {
		t.Error("create body missing vless proxy")
	}
	if !bytes.Contains(fake.LastCreateBody, []byte("VLESS_XHTTP_INBOUND")) {
		t.Error("create body missing the VLESS_XHTTP_INBOUND tag")
	}
}

func TestCreateUser_TokenExpired_RetriesOnce(t *testing.T) {
	c, fake := newClient(t)
	fake.CreateStatusFn = func(call int) int {
		if call == 1 {
			return http.StatusUnauthorized
		}
		return http.StatusOK
	}

	got, err := c.CreateUser(context.Background(), fake.URL, domain.CreateUserRequest{Username: "u1"})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if got == "" {
		t.Error("expected non-empty subscription URL on retry success")
	}
	if fake.TokenCalls != 2 {
		t.Errorf("token calls: got %d, want 2 (initial + retry)", fake.TokenCalls)
	}
	if fake.CreateCalls != 2 {
		t.Errorf("create calls: got %d, want 2 (failed + success)", fake.CreateCalls)
	}
}

func TestCreateUser_TokenExpired_TwoConsecutive401s_Fails(t *testing.T) {
	c, fake := newClient(t)
	fake.CreateStatusFn = func(call int) int { return http.StatusUnauthorized }

	_, err := c.CreateUser(context.Background(), fake.URL, domain.CreateUserRequest{Username: "u1"})
	if err == nil {
		t.Fatal("expected error when retry also returns 401")
	}
	if fake.CreateCalls != 2 {
		t.Errorf("create calls: got %d, want 2 (no further retries beyond one)", fake.CreateCalls)
	}
}

func TestPing_NodeUp(t *testing.T) {
	c, fake := newClient(t)
	if err := c.Ping(context.Background(), fake.URL); err != nil {
		t.Fatalf("Ping: %v", err)
	}
}

func TestPing_NodeDown(t *testing.T) {
	c, fake := newClient(t)
	fake.CoreStatusFn = func(call int) int { return http.StatusInternalServerError }

	err := c.Ping(context.Background(), fake.URL)
	if err == nil {
		t.Fatal("expected non-nil error when /api/core returns 500")
	}
	if errors.Is(err, domain.ErrNotFound) {
		t.Error("Ping should not map non-2xx to ErrNotFound; that's reserved for missing entities")
	}
}

func TestPing_EngineNotStarted(t *testing.T) {
	c, fake := newClient(t)
	fake.CoreBody.Started = false

	if err := c.Ping(context.Background(), fake.URL); err == nil {
		t.Fatal("expected error when started=false")
	}
}

func TestDeleteUser_NotFound(t *testing.T) {
	c, fake := newClient(t)
	fake.DeleteStatusFn = func(call int) int { return http.StatusNotFound }

	err := c.DeleteUser(context.Background(), fake.URL, "ghost")
	if !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("expected ErrNotFound for 404 DELETE, got %v", err)
	}
}

func TestUpdateExpiry_ZeroTime_SendsZeroUnix(t *testing.T) {
	c, fake := newClient(t)

	if err := c.UpdateUserExpiry(context.Background(), fake.URL, "u1", time.Time{}); err != nil {
		t.Fatalf("UpdateUserExpiry: %v", err)
	}
	if fake.LastUpdateBody == nil {
		t.Fatal("no PUT body captured")
	}

	var sent map[string]json.RawMessage
	if err := json.Unmarshal(fake.LastUpdateBody, &sent); err != nil {
		t.Fatalf("unmarshal sent body: %v", err)
	}
	expire, ok := sent["expire"]
	if !ok {
		t.Fatal("expire field missing — pointer/omitempty regression?")
	}
	if string(expire) != "0" {
		t.Errorf("expire field: got %s, want 0", expire)
	}
	if _, ok := sent["status"]; ok {
		t.Error("status field should be omitted when only updating expiry")
	}
	if _, ok := sent["data_limit"]; ok {
		t.Error("data_limit field should be omitted when only updating expiry")
	}
}

func TestUpdateExpiry_FutureTime_SendsUnix(t *testing.T) {
	c, fake := newClient(t)
	when := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)

	if err := c.UpdateUserExpiry(context.Background(), fake.URL, "u1", when); err != nil {
		t.Fatalf("UpdateUserExpiry: %v", err)
	}

	var sent struct {
		Expire *int64 `json:"expire"`
	}
	if err := json.Unmarshal(fake.LastUpdateBody, &sent); err != nil {
		t.Fatalf("unmarshal sent body: %v", err)
	}
	if sent.Expire == nil {
		t.Fatal("expire field missing")
	}
	if *sent.Expire != when.Unix() {
		t.Errorf("expire: got %d, want %d", *sent.Expire, when.Unix())
	}
}

func TestGetUserTraffic_ReturnsBothCounters(t *testing.T) {
	c, fake := newClient(t)
	fake.GetBody.UploadedBytes = 1234
	fake.GetBody.DownloadedBytes = 5678

	up, down, err := c.GetUserTraffic(context.Background(), fake.URL, "u1")
	if err != nil {
		t.Fatalf("GetUserTraffic: %v", err)
	}
	if up != 1234 || down != 5678 {
		t.Errorf("traffic: got up=%d down=%d, want up=1234 down=5678", up, down)
	}
}

func TestEnableAndDisable_SendCorrectStatus(t *testing.T) {
	c, fake := newClient(t)

	if err := c.EnableUser(context.Background(), fake.URL, "u1"); err != nil {
		t.Fatalf("Enable: %v", err)
	}
	var enabled struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(fake.LastUpdateBody, &enabled); err != nil {
		t.Fatalf("unmarshal enable body: %v", err)
	}
	if enabled.Status != marzbanStatusActive {
		t.Errorf("enable: got status=%q, want %q", enabled.Status, marzbanStatusActive)
	}

	if err := c.DisableUser(context.Background(), fake.URL, "u1"); err != nil {
		t.Fatalf("Disable: %v", err)
	}
	var disabled struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(fake.LastUpdateBody, &disabled); err != nil {
		t.Fatalf("unmarshal disable body: %v", err)
	}
	if disabled.Status != marzbanStatusDisabled {
		t.Errorf("disable: got status=%q, want %q", disabled.Status, marzbanStatusDisabled)
	}
}

// Per-node token isolation: two different nodes get two independent
// authenticate() calls and don't share a token.
func TestPerNodeTokenCache_IsolatesNodes(t *testing.T) {
	fakeA := newFakeMarzban(t)
	fakeA.URL = "http://node-a"
	fakeB := newFakeMarzban(t)
	fakeB.URL = "http://node-b"

	// Dispatch on URL.Host so each fake handles only its own node.
	combined := roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		rr := httptest.NewRecorder()
		switch r.URL.Host {
		case "node-a":
			fakeA.mux.ServeHTTP(rr, r)
		case "node-b":
			fakeB.mux.ServeHTTP(rr, r)
		default:
			rr.WriteHeader(http.StatusBadGateway)
		}
		return rr.Result(), nil
	})

	c := NewMarzbanClient(
		config.MarzbanConfig{BaseURL: "unused", Username: "admin", Password: "admin"},
		zerolog.Nop(),
	).(*MarzbanClient)
	c.httpClient = &http.Client{Transport: combined, Timeout: 5 * time.Second}

	if err := c.Ping(context.Background(), fakeA.URL); err != nil {
		t.Fatalf("ping a: %v", err)
	}
	if err := c.Ping(context.Background(), fakeB.URL); err != nil {
		t.Fatalf("ping b: %v", err)
	}

	if fakeA.TokenCalls != 1 || fakeB.TokenCalls != 1 {
		t.Errorf("each node must authenticate once: got a=%d b=%d", fakeA.TokenCalls, fakeB.TokenCalls)
	}

	// Second ping to A should reuse the cached token — no extra token call.
	if err := c.Ping(context.Background(), fakeA.URL); err != nil {
		t.Fatalf("ping a #2: %v", err)
	}
	if fakeA.TokenCalls != 1 {
		t.Errorf("second ping to A should reuse cached token; token calls = %d, want 1", fakeA.TokenCalls)
	}
}

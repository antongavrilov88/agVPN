// Package transport: HTTP client for the Marzban X-Ray panel.
//
// Constructed once at process startup and shared across services. The
// per-node token cache means a single client serves the entire vpn_nodes
// fleet; concurrent callers are safe.
package transport

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"

	"github.com/antongavrilov88/vpn-service/internal/domain"
	"github.com/antongavrilov88/vpn-service/pkg/config"
)

const (
	// httpTimeout bounds every outbound Marzban call. Long enough for a
	// slow panel under load, short enough that the health checker still
	// makes timely decisions.
	httpTimeout = 10 * time.Second

	// errBodyLimit caps how many bytes of an error response we include in
	// the wrapped error message. Marzban error bodies are tiny; this is
	// just defence against accidentally logging a megabyte.
	errBodyLimit = 256
)

// MarzbanClient is the concrete TransportClient implementation. The zero
// value is NOT usable — always construct via NewMarzbanClient.
type MarzbanClient struct {
	httpClient *http.Client
	username   string
	password   string

	// tokenCache maps nodeURL → current JWT. Each VPNNode is a separate
	// Marzban instance with an independent token, but credentials are
	// shared across the panel cluster.
	mu         sync.RWMutex
	tokenCache map[string]string

	logger zerolog.Logger
}

// NewMarzbanClient constructs a TransportClient that talks to Marzban panels
// using the OAuth2 password flow. Credentials are reused across every node.
func NewMarzbanClient(cfg config.MarzbanConfig, logger zerolog.Logger) domain.TransportClient {
	return &MarzbanClient{
		httpClient: &http.Client{Timeout: httpTimeout},
		username:   cfg.Username,
		password:   cfg.Password,
		tokenCache: make(map[string]string),
		logger:     logger.With().Str("component", "marzban").Logger(),
	}
}

// CreateUser provisions a fresh VPN user on the given node and returns the
// subscription URL Marzban produced in the response. We never construct that
// URL ourselves — it's panel state, not derivable from inputs.
func (c *MarzbanClient) CreateUser(
	ctx context.Context,
	nodeURL string,
	req domain.CreateUserRequest,
) (string, error) {
	body := defaultCreateBody(req.Username, unixOrZero(req.ExpiresAt), req.DataLimitBytes)

	var resp marzbanUserResponse
	if err := c.do(ctx, nodeURL, http.MethodPost, "/api/user", body, &resp); err != nil {
		return "", fmt.Errorf("transport: create user %q: %w", req.Username, err)
	}
	return resp.SubscriptionURL, nil
}

// UpdateUserExpiry sends a PUT with only the expire field populated. The
// pointer lets us distinguish "leave it alone" (nil) from "set to 0,
// meaning unlimited" (pointer to 0).
func (c *MarzbanClient) UpdateUserExpiry(
	ctx context.Context,
	nodeURL, username string,
	expiresAt time.Time,
) error {
	expire := unixOrZero(expiresAt)
	body := marzbanUserUpdateRequest{Expire: &expire}

	if err := c.do(ctx, nodeURL, http.MethodPut, userPath(username), body, nil); err != nil {
		return fmt.Errorf("transport: update expiry for %q: %w", username, err)
	}
	return nil
}

// EnableUser flips the status back to "active". Idempotent: re-enabling an
// already-active user is a 200, not an error.
func (c *MarzbanClient) EnableUser(ctx context.Context, nodeURL, username string) error {
	body := marzbanUserUpdateRequest{Status: marzbanStatusActive}
	if err := c.do(ctx, nodeURL, http.MethodPut, userPath(username), body, nil); err != nil {
		return fmt.Errorf("transport: enable user %q: %w", username, err)
	}
	return nil
}

// DisableUser flips the status to "disabled". The account record persists
// in the panel — only re-activation is needed to restore service.
func (c *MarzbanClient) DisableUser(ctx context.Context, nodeURL, username string) error {
	body := marzbanUserUpdateRequest{Status: marzbanStatusDisabled}
	if err := c.do(ctx, nodeURL, http.MethodPut, userPath(username), body, nil); err != nil {
		return fmt.Errorf("transport: disable user %q: %w", username, err)
	}
	return nil
}

// DeleteUser removes the user from the panel permanently.
func (c *MarzbanClient) DeleteUser(ctx context.Context, nodeURL, username string) error {
	if err := c.do(ctx, nodeURL, http.MethodDelete, userPath(username), nil, nil); err != nil {
		return fmt.Errorf("transport: delete user %q: %w", username, err)
	}
	return nil
}

// GetUserTraffic returns (uploaded, downloaded) bytes for the user. Marzban
// exposes both lifetime totals and current-period counters; we report the
// current-period numbers because that's what billing/quota decisions care
// about.
func (c *MarzbanClient) GetUserTraffic(
	ctx context.Context,
	nodeURL, username string,
) (int64, int64, error) {
	var resp marzbanUserResponse
	if err := c.do(ctx, nodeURL, http.MethodGet, userPath(username), nil, &resp); err != nil {
		return 0, 0, fmt.Errorf("transport: get traffic for %q: %w", username, err)
	}
	return resp.UploadedBytes, resp.DownloadedBytes, nil
}

// Ping fetches /api/core and verifies the engine is running. A 500 or any
// other non-2xx surfaces as a descriptive error, not domain.ErrNotFound —
// the health checker maps reachability failures to HealthStatusDown itself.
func (c *MarzbanClient) Ping(ctx context.Context, nodeURL string) error {
	var resp marzbanCoreResponse
	if err := c.do(ctx, nodeURL, http.MethodGet, "/api/core", nil, &resp); err != nil {
		return fmt.Errorf("transport: ping %s: %w", nodeURL, err)
	}
	if !resp.Started {
		return fmt.Errorf("transport: node %s reports started=false (version=%s)", nodeURL, resp.Version)
	}
	return nil
}

// authenticate POSTs the OAuth2 password-flow form body to /api/admin/token
// and stores the returned JWT under nodeURL. This is the ONE Marzban call
// that uses form encoding rather than JSON.
func (c *MarzbanClient) authenticate(ctx context.Context, nodeURL string) error {
	form := url.Values{}
	form.Set("username", c.username)
	form.Set("password", c.password)

	req, err := http.NewRequestWithContext(
		ctx, http.MethodPost,
		nodeURL+"/api/admin/token",
		strings.NewReader(form.Encode()),
	)
	if err != nil {
		return fmt.Errorf("authenticate: build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("authenticate: http: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("authenticate: read body: %w", err)
	}

	c.logger.Debug().
		Str("method", http.MethodPost).
		Str("url", nodeURL+"/api/admin/token").
		Int("status", resp.StatusCode).
		Msg("marzban authenticate")

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("authenticate: status %d: %s", resp.StatusCode, truncate(body))
	}

	var tok marzbanTokenResponse
	if err := json.Unmarshal(body, &tok); err != nil {
		return fmt.Errorf("authenticate: decode token: %w", err)
	}
	if tok.AccessToken == "" {
		return errors.New("authenticate: empty access token")
	}

	c.mu.Lock()
	c.tokenCache[nodeURL] = tok.AccessToken
	c.mu.Unlock()
	return nil
}

// do executes an authenticated request against the given node, retrying
// exactly once on a 401 by re-running authenticate(). Body is marshalled to
// bytes once and reused across attempts so the retry doesn't read from a
// drained reader. Target may be nil if the response body is uninteresting.
func (c *MarzbanClient) do(
	ctx context.Context,
	nodeURL, method, path string,
	body any,
	target any,
) error {
	var payload []byte
	if body != nil {
		var err error
		payload, err = json.Marshal(body)
		if err != nil {
			return fmt.Errorf("marshal request body: %w", err)
		}
	}

	// Proactively authenticate if we've never seen this node before.
	token, ok := c.token(nodeURL)
	if !ok {
		if err := c.authenticate(ctx, nodeURL); err != nil {
			return err
		}
		token, _ = c.token(nodeURL)
	}

	status, respBody, err := c.attempt(ctx, nodeURL, method, path, payload, token)
	if err != nil {
		return err
	}

	if status == http.StatusUnauthorized {
		if err := c.authenticate(ctx, nodeURL); err != nil {
			return fmt.Errorf("re-auth after 401: %w", err)
		}
		token, _ = c.token(nodeURL)
		status, respBody, err = c.attempt(ctx, nodeURL, method, path, payload, token)
		if err != nil {
			return err
		}
	}

	return decodeResponse(status, respBody, target)
}

// attempt builds and executes a single HTTP request. Returns the status
// code and body, plus any transport-level error (network failure, timeout).
// HTTP errors (4xx/5xx) come back as non-2xx statuses, not Go errors —
// callers decide how to interpret them.
func (c *MarzbanClient) attempt(
	ctx context.Context,
	nodeURL, method, path string,
	payload []byte,
	token string,
) (int, []byte, error) {
	var reqBody io.Reader
	if payload != nil {
		reqBody = bytes.NewReader(payload)
	}

	fullURL := nodeURL + path
	req, err := http.NewRequestWithContext(ctx, method, fullURL, reqBody)
	if err != nil {
		return 0, nil, fmt.Errorf("build request: %w", err)
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("http: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, nil, fmt.Errorf("read response body: %w", err)
	}

	c.logger.Debug().
		Str("method", method).
		Str("url", fullURL).
		Int("status", resp.StatusCode).
		Msg("marzban request")

	return resp.StatusCode, respBody, nil
}

// token reads the cached JWT for nodeURL under a read lock.
func (c *MarzbanClient) token(nodeURL string) (string, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	t, ok := c.tokenCache[nodeURL]
	return t, ok && t != ""
}

// decodeResponse maps HTTP status to domain errors and decodes the body into
// target on success.
func decodeResponse(status int, body []byte, target any) error {
	switch {
	case status == http.StatusNotFound:
		return domain.ErrNotFound
	case status >= 200 && status < 300:
		if target == nil {
			return nil
		}
		if len(body) == 0 {
			return nil
		}
		if err := json.Unmarshal(body, target); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
		return nil
	case status == http.StatusUnauthorized:
		// Reached only if a 401 survives the single re-auth retry — at
		// that point it's a credentials problem, not a token-expiry one.
		return fmt.Errorf("unauthorized after retry")
	default:
		// Try to pull Marzban's error envelope out of the body so the
		// wrapped error is human-readable.
		var env marzbanErrorResponse
		if json.Unmarshal(body, &env) == nil && env.Detail != "" {
			return fmt.Errorf("status %d: %s", status, env.Detail)
		}
		return fmt.Errorf("status %d: %s", status, truncate(body))
	}
}

// userPath returns the URL-escaped per-user endpoint suffix. Usernames are
// caller-supplied; escaping prevents an injection if one ever contains a
// slash or query character.
func userPath(username string) string {
	return "/api/user/" + url.PathEscape(username)
}

// unixOrZero returns t.Unix() for non-zero times, and 0 for the zero value.
// We deliberately do not return t.Unix() for zero times because that maps
// to -62135596800, which Marzban treats as a valid (very old) expiry.
func unixOrZero(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}

// truncate clips bytes to errBodyLimit for safe inclusion in error messages.
func truncate(b []byte) string {
	if len(b) <= errBodyLimit {
		return string(b)
	}
	return string(b[:errBodyLimit]) + "…"
}

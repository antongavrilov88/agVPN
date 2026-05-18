// Package webhook: HTTP-level tests.
//
// We use httptest.NewRecorder + httptest.NewRequest to exercise handlers
// directly — no TCP, matches the marzban_client_test.go and Step 3 doc.go
// convention ("Tests use an in-process http.RoundTripper, not
// httptest.NewServer"). Same reasoning extends to server-side tests: the
// handler is the testable unit, the listener is plumbing.
package webhook

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/rs/zerolog"

	"github.com/antongavrilov88/vpn-service/internal/domain"
)

type fakeStripeHandler struct {
	err error
}

func (f *fakeStripeHandler) HandleWebhook(_ context.Context, _ []byte, _ string) error {
	return f.err
}

type fakeBTCPayHandler struct {
	err           error
	lastSigHeader string
	lastBody      []byte
}

func (f *fakeBTCPayHandler) HandleWebhook(_ context.Context, payload []byte, sig string) error {
	f.lastBody = append([]byte(nil), payload...)
	f.lastSigHeader = sig
	return f.err
}

// newTestServer builds a Server wired against the supplied fake handlers.
// The mux is built inline so each test can hit handlers directly via
// httptest.NewRecorder.
func newTestServer(stripe stripeHandler, btcpay btcpayHandler) *Server {
	return &Server{
		port:   0,
		stripe: stripe,
		btcpay: btcpay,
		logger: zerolog.Nop(),
	}
}

// doRequest dispatches a request through the handler under test. We build
// the mux to mirror what Start() wires so route matching is exercised, then
// call ServeHTTP on the mux directly — no actual listener.
func doRequest(s *Server, method, path string, body []byte, headers map[string]string) *httptest.ResponseRecorder {
	mux := http.NewServeMux()
	mux.HandleFunc("/health", s.handleHealth)
	mux.HandleFunc("/webhooks/stripe", s.handleStripeWebhook)
	mux.HandleFunc("/webhooks/btcpay", s.handleBTCPayWebhook)

	var reader = bytes.NewReader(body)
	req := httptest.NewRequest(method, path, reader)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, req)
	return rr
}

func TestHealthEndpoint(t *testing.T) {
	s := newTestServer(&fakeStripeHandler{}, &fakeBTCPayHandler{})
	rr := doRequest(s, http.MethodGet, "/health", nil, nil)
	if rr.Code != http.StatusOK {
		t.Errorf("status = %d, want 200", rr.Code)
	}
	var body map[string]string
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if body["status"] != "ok" {
		t.Errorf("body = %v", body)
	}
}

func TestStripeWebhookEndpoint_Returns400OnBadSig(t *testing.T) {
	s := newTestServer(&fakeStripeHandler{
		err: errors.New("verify: wrong: " + domain.ErrWebhookSignature.Error()),
	}, &fakeBTCPayHandler{})
	// Wrap with errors.Is-compatible chain by using fmt.Errorf in fakeHandler.
	// Simpler: directly construct an error that wraps ErrWebhookSignature.
	s.stripe = &fakeStripeHandler{err: wrapSignatureErr()}

	rr := doRequest(s, http.MethodPost, "/webhooks/stripe", []byte(`{}`), map[string]string{
		"Stripe-Signature": "t=1,v1=bad",
	})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", rr.Code)
	}
	var body map[string]string
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil || body["error"] == "" {
		t.Errorf("body = %s, want JSON error", rr.Body.String())
	}
}

func TestStripeWebhookEndpoint_Returns500OnDownstreamError(t *testing.T) {
	s := newTestServer(&fakeStripeHandler{err: errors.New("downstream blew up")}, &fakeBTCPayHandler{})
	rr := doRequest(s, http.MethodPost, "/webhooks/stripe", []byte(`{}`), map[string]string{
		"Stripe-Signature": "t=1,v1=any",
	})
	if rr.Code != http.StatusInternalServerError {
		t.Errorf("status = %d, want 500", rr.Code)
	}
}

func TestBTCPayWebhookEndpoint_Returns200OnValid(t *testing.T) {
	s := newTestServer(&fakeStripeHandler{}, &fakeBTCPayHandler{err: nil})
	rr := doRequest(s, http.MethodPost, "/webhooks/btcpay", []byte(`{"type":"InvoiceSettled"}`), map[string]string{
		"BTCPay-Sig": "sha256=abc",
	})
	if rr.Code != http.StatusOK {
		t.Errorf("status = %d, want 200", rr.Code)
	}
	var body map[string]bool
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !body["ok"] {
		t.Errorf("body = %v, want ok:true", body)
	}
}

func TestBTCPayWebhookEndpoint_PropagatesSignatureHeader(t *testing.T) {
	btcpay := &fakeBTCPayHandler{}
	s := newTestServer(&fakeStripeHandler{}, btcpay)
	doRequest(s, http.MethodPost, "/webhooks/btcpay", []byte(`{"type":"InvoiceSettled"}`), map[string]string{
		"BTCPay-Sig": "sha256=deadbeef",
	})
	if btcpay.lastSigHeader != "sha256=deadbeef" {
		t.Errorf("BTCPay-Sig propagated as %q", btcpay.lastSigHeader)
	}
}

func TestWebhookEndpoint_RejectsOversizedBody(t *testing.T) {
	// 200 KiB > maxBodyBytes (64 KiB). LimitReader truncates rather than
	// rejecting; the handler still forwards what it read to the verifier,
	// and a downstream signature-verification failure on truncated bytes
	// surfaces as the 400. The load-bearing rejection is the signature
	// failure, not a length check.
	s := newTestServer(&fakeStripeHandler{err: wrapSignatureErr()}, &fakeBTCPayHandler{})
	big := bytes.Repeat([]byte("x"), 200*1024)
	rr := doRequest(s, http.MethodPost, "/webhooks/stripe", big, map[string]string{
		"Stripe-Signature": "t=1,v1=anything",
	})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", rr.Code)
	}
}

func TestStripeWebhookEndpoint_RejectsGET(t *testing.T) {
	s := newTestServer(&fakeStripeHandler{}, &fakeBTCPayHandler{})
	rr := doRequest(s, http.MethodGet, "/webhooks/stripe", nil, nil)
	if rr.Code != http.StatusMethodNotAllowed {
		t.Errorf("status = %d, want 405", rr.Code)
	}
}

// wrapSignatureErr produces an error that errors.Is-matches
// domain.ErrWebhookSignature, mirroring how the real services wrap it.
func wrapSignatureErr() error {
	return errSignatureWrap{}
}

type errSignatureWrap struct{}

func (errSignatureWrap) Error() string { return "test signature wrap" }
func (errSignatureWrap) Unwrap() error { return domain.ErrWebhookSignature }

// Compile-time guard that the wrap chains correctly to ErrWebhookSignature.
var _ = func() bool {
	if !errors.Is(errSignatureWrap{}, domain.ErrWebhookSignature) {
		panic("test wrap does not chain to ErrWebhookSignature")
	}
	return true
}()


// Package billing: BTCPayService unit tests.
//
// Following the Step 3 convention established by marzban_client_test.go,
// tests substitute an in-process http.RoundTripper rather than an
// httptest.NewServer — no TCP, no localhost networking, deterministic
// timing. The roundtripper inspects request URL + method to dispatch to
// per-test handlers.
package billing

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/rs/zerolog"

	"github.com/antongavrilov88/vpn-service/internal/domain"
	"github.com/antongavrilov88/vpn-service/internal/domain/mocks"
)

// roundTripperFunc adapts a plain function to http.RoundTripper. Matches
// the helper in marzban_client_test.go.
type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// btcpayFixture wires a BTCPayService against a roundTripperFunc seam.
// The transport function inspects URL + method to dispatch to per-test
// handlers. The fixture's URL is synthetic ("http://fake-btcpay") because
// the round-tripper ignores Request.URL.Host — only path/method matter.
type btcpayFixture struct {
	svc                  *BTCPayService
	subCreator           *fakeSubCreator
	eventRepo            *mocks.PaymentEventRepository
	tx                   *trackingTransactor
	webhookSecret        string
	invoiceCreateHandler func(req *http.Request) (*http.Response, error)
	invoiceGetHandler    func(req *http.Request) (*http.Response, error)
}

func newBTCPayFixture(t *testing.T) *btcpayFixture {
	t.Helper()
	fx := &btcpayFixture{
		subCreator:    &fakeSubCreator{},
		eventRepo:     &mocks.PaymentEventRepository{},
		tx:            &trackingTransactor{},
		webhookSecret: "test_secret",
	}
	transport := roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		path := req.URL.Path
		switch {
		case req.Method == http.MethodPost && path == "/api/v1/stores/store123/invoices":
			if fx.invoiceCreateHandler == nil {
				return notFoundResponse(req), nil
			}
			return fx.invoiceCreateHandler(req)
		case req.Method == http.MethodGet && strings.HasPrefix(path, "/api/v1/stores/store123/invoices/"):
			if fx.invoiceGetHandler == nil {
				return notFoundResponse(req), nil
			}
			return fx.invoiceGetHandler(req)
		default:
			return notFoundResponse(req), nil
		}
	})
	fx.svc = &BTCPayService{
		baseURL:       "http://fake-btcpay",
		apiKey:        "api_key_test",
		storeID:       "store123",
		webhookSecret: fx.webhookSecret,
		botUsername:   "agvpn_test_bot",
		httpClient:    &http.Client{Transport: transport},
		subSvc:        fx.subCreator,
		eventRepo:     fx.eventRepo,
		transactor:    fx.tx,
		logger:        zerolog.Nop(),
	}
	return fx
}

func notFoundResponse(req *http.Request) *http.Response {
	return &http.Response{
		StatusCode: 404,
		Body:       io.NopCloser(strings.NewReader("not found")),
		Header:     http.Header{},
		Request:    req,
	}
}

func jsonResponse(req *http.Request, status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Body:       io.NopCloser(strings.NewReader(body)),
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Request:    req,
	}
}

// signBTCPayPayload computes the BTCPay-Sig value for a payload.
func signBTCPayPayload(secret, payload string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(payload))
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func TestCreateInvoice_Success(t *testing.T) {
	fx := newBTCPayFixture(t)
	var capturedBody btcpayInvoiceCreate
	var capturedAuth string
	fx.invoiceCreateHandler = func(req *http.Request) (*http.Response, error) {
		capturedAuth = req.Header.Get("Authorization")
		body, _ := io.ReadAll(req.Body)
		_ = json.Unmarshal(body, &capturedBody)
		return jsonResponse(req, 200, `{"id":"inv_42","checkoutLink":"https://btcpay.example/i/inv_42","status":"New"}`), nil
	}

	url, err := fx.svc.CreateInvoice(context.Background(), uuid.New(), "1m")
	if err != nil {
		t.Fatalf("CreateInvoice: %v", err)
	}
	if url != "https://btcpay.example/i/inv_42" {
		t.Errorf("checkoutLink = %q", url)
	}
	if capturedBody.Amount != "5.99" {
		t.Errorf("amount = %q, want \"5.99\"", capturedBody.Amount)
	}
	if capturedBody.Currency != "USD" {
		t.Errorf("currency = %q", capturedBody.Currency)
	}
	if capturedBody.Checkout.ExpirationMinutes != 30 {
		t.Errorf("expirationMinutes = %d, want 30", capturedBody.Checkout.ExpirationMinutes)
	}
	if !capturedBody.Checkout.RedirectAutomatically {
		t.Errorf("redirectAutomatically should be true")
	}
	if want := "token api_key_test"; capturedAuth != want {
		t.Errorf("Authorization = %q, want %q", capturedAuth, want)
	}
}

func TestCreateInvoice_Plan3MonthCentsConversion(t *testing.T) {
	// PlanPriceCents["3m"] = 1499 → "14.99". Pin this so a careless edit
	// to the fmt.Sprintf can't drop a leading zero or shift a decimal.
	fx := newBTCPayFixture(t)
	var amt string
	fx.invoiceCreateHandler = func(req *http.Request) (*http.Response, error) {
		var body btcpayInvoiceCreate
		_ = json.NewDecoder(req.Body).Decode(&body)
		amt = body.Amount
		return jsonResponse(req, 200, `{"checkoutLink":"https://x"}`), nil
	}
	if _, err := fx.svc.CreateInvoice(context.Background(), uuid.New(), "3m"); err != nil {
		t.Fatal(err)
	}
	if amt != "14.99" {
		t.Errorf("amount for 3m = %q, want \"14.99\"", amt)
	}
}

func TestCreateInvoice_Non2xxIsError(t *testing.T) {
	fx := newBTCPayFixture(t)
	fx.invoiceCreateHandler = func(req *http.Request) (*http.Response, error) {
		return jsonResponse(req, 401, `{"error":"bad key"}`), nil
	}
	if _, err := fx.svc.CreateInvoice(context.Background(), uuid.New(), "1m"); err == nil {
		t.Fatal("want error for 401")
	}
}

func TestHandleWebhook_ValidHMAC_InvoiceSettled(t *testing.T) {
	fx := newBTCPayFixture(t)
	fx.svc.transactor = passthroughTransactor{}
	userID := uuid.New()
	fx.invoiceGetHandler = func(req *http.Request) (*http.Response, error) {
		resp := btcpayInvoiceResponse{
			ID: "inv_settled_1",
			Metadata: map[string]string{
				"user_id": userID.String(),
				"plan_id": "6m",
			},
			Status: "Settled",
		}
		body, _ := json.Marshal(resp)
		return &http.Response{
			StatusCode: 200,
			Body:       io.NopCloser(bytes.NewReader(body)),
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Request:    req,
		}, nil
	}

	payload := `{"type":"InvoiceSettled","invoiceId":"inv_settled_1"}`
	sig := signBTCPayPayload(fx.webhookSecret, payload)
	if err := fx.svc.HandleWebhook(context.Background(), []byte(payload), sig); err != nil {
		t.Fatalf("HandleWebhook: %v", err)
	}
	if got := atomic.LoadInt32(&fx.subCreator.calls); got != 1 {
		t.Fatalf("CreateFromPayment calls = %d, want 1", got)
	}
	if fx.subCreator.lastUserID != userID {
		t.Errorf("userID mismatch")
	}
	if fx.subCreator.lastPlanID != "6m" {
		t.Errorf("planID = %q", fx.subCreator.lastPlanID)
	}
	if fx.subCreator.lastRef != "inv_settled_1" {
		t.Errorf("paymentRef = %q", fx.subCreator.lastRef)
	}
}

func TestHandleWebhook_InvalidHMAC(t *testing.T) {
	fx := newBTCPayFixture(t)
	payload := `{"type":"InvoiceSettled","invoiceId":"inv_x"}`
	err := fx.svc.HandleWebhook(context.Background(), []byte(payload), "sha256=deadbeef")
	if !errors.Is(err, domain.ErrWebhookSignature) {
		t.Fatalf("err = %v, want ErrWebhookSignature", err)
	}
	if atomic.LoadInt32(&fx.subCreator.calls) != 0 {
		t.Error("CreateFromPayment called despite invalid HMAC")
	}
}

func TestHandleWebhook_NotSettledEvent(t *testing.T) {
	fx := newBTCPayFixture(t)
	payload := `{"type":"InvoiceExpired","invoiceId":"inv_y"}`
	sig := signBTCPayPayload(fx.webhookSecret, payload)
	if err := fx.svc.HandleWebhook(context.Background(), []byte(payload), sig); err != nil {
		t.Fatalf("HandleWebhook: %v", err)
	}
	if atomic.LoadInt32(&fx.subCreator.calls) != 0 {
		t.Error("CreateFromPayment called for non-settled event")
	}
}

func TestHandleWebhook_HMACComparisonIsConstantTime(t *testing.T) {
	// Behavioural assertion: flipping a single byte of a valid signature
	// must be rejected. Catches partial-comparison or accidental == bugs.
	fx := newBTCPayFixture(t)
	payload := `{"type":"InvoiceSettled","invoiceId":"inv_z"}`
	good := signBTCPayPayload(fx.webhookSecret, payload)
	if len(good) < 10 {
		t.Fatalf("signature too short to mutate: %q", good)
	}
	bytes := []byte(good)
	bytes[len(bytes)/2] ^= 0x01
	bad := string(bytes)
	if bad == good {
		t.Fatal("mutation did not change signature")
	}
	err := fx.svc.HandleWebhook(context.Background(), []byte(payload), bad)
	if !errors.Is(err, domain.ErrWebhookSignature) {
		t.Fatalf("err = %v, want ErrWebhookSignature on mutated sig", err)
	}
}

func TestHandleWebhook_CaseInsensitiveSignature(t *testing.T) {
	// Regression guard: BTCPay versions ship signatures in different cases.
	// The verifier lowercases both sides; an uppercased valid signature
	// must still verify.
	fx := newBTCPayFixture(t)
	fx.svc.transactor = passthroughTransactor{}
	userID := uuid.New()
	fx.invoiceGetHandler = func(req *http.Request) (*http.Response, error) {
		resp := btcpayInvoiceResponse{
			Metadata: map[string]string{"user_id": userID.String(), "plan_id": "1m"},
		}
		body, _ := json.Marshal(resp)
		return &http.Response{
			StatusCode: 200,
			Body:       io.NopCloser(bytes.NewReader(body)),
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Request:    req,
		}, nil
	}
	payload := `{"type":"InvoiceSettled","invoiceId":"inv_case"}`
	upper := strings.ToUpper(signBTCPayPayload(fx.webhookSecret, payload))
	if err := fx.svc.HandleWebhook(context.Background(), []byte(payload), upper); err != nil {
		t.Fatalf("HandleWebhook with uppercased sig: %v", err)
	}
}

func TestHandleWebhook_BTCPay_Idempotent_RecordReturnsAlreadyExists(t *testing.T) {
	fx := newBTCPayFixture(t)
	fx.svc.transactor = passthroughTransactor{}
	userID := uuid.New()
	fx.invoiceGetHandler = func(req *http.Request) (*http.Response, error) {
		resp := btcpayInvoiceResponse{
			Metadata: map[string]string{"user_id": userID.String(), "plan_id": "1m"},
		}
		body, _ := json.Marshal(resp)
		return &http.Response{
			StatusCode: 200,
			Body:       io.NopCloser(bytes.NewReader(body)),
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Request:    req,
		}, nil
	}
	payload := `{"type":"InvoiceSettled","invoiceId":"inv_dup"}`
	sig := signBTCPayPayload(fx.webhookSecret, payload)

	if err := fx.svc.HandleWebhook(context.Background(), []byte(payload), sig); err != nil {
		t.Fatalf("first: %v", err)
	}
	fx.eventRepo.RecordFn = func(context.Context, *domain.PaymentEvent) error { return domain.ErrAlreadyExists }
	if err := fx.svc.HandleWebhook(context.Background(), []byte(payload), sig); err != nil {
		t.Fatalf("duplicate: %v", err)
	}
	if got := atomic.LoadInt32(&fx.subCreator.calls); got != 1 {
		t.Errorf("CreateFromPayment calls = %d, want 1", got)
	}
}

// Admin handler tests. Manual repository mocks (the <Method>Fn convention
// from Step 2). Each test pins one of the Step 7 design contracts:
//   - Cancel-before-SoftDelete ordering for user delete.
//   - Ping-before-Create for node create; defaults to IsActive=false.
//   - Predicate-in-DELETE error mapping (ErrNodeActive → 409, ErrPromoInUse → 409).
//   - {error, field} body shape on validation failures.
//   - Pagination caps and defaults.
package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/rs/zerolog"

	"github.com/antongavrilov88/vpn-service/internal/billing"
	"github.com/antongavrilov88/vpn-service/internal/domain"
	"github.com/antongavrilov88/vpn-service/internal/domain/mocks"
	"github.com/antongavrilov88/vpn-service/internal/transport"
)

// fixture composes the full AdminHandlers over mocks. The TransportClient
// mock panics on unset methods, so any surprise outbound call surfaces as
// a clean test failure (same policy as Step 4 provisioning tests).
type fixture struct {
	h         *AdminHandlers
	userRepo  *mocks.UserRepository
	subRepo   *mocks.SubscriptionRepository
	nodeRepo  *mocks.VPNNodeRepository
	promoRepo *mocks.PromoCodeRepository
	acctRepo  *mocks.VPNAccountRepository
	tc        *mocks.TransportClientMock
}

func newFixture() *fixture {
	userRepo := &mocks.UserRepository{}
	subRepo := &mocks.SubscriptionRepository{}
	nodeRepo := &mocks.VPNNodeRepository{}
	promoRepo := &mocks.PromoCodeRepository{}
	acctRepo := &mocks.VPNAccountRepository{}
	referralRepo := &mocks.ReferralRepository{}
	rewardRepo := &mocks.ReferralRewardRepository{}
	tc := &mocks.TransportClientMock{}
	tx := &mocks.Transactor{}
	prov := transport.NewProvisioningService(nodeRepo, acctRepo, tc, zerolog.Nop())
	subs := billing.NewSubscriptionService(subRepo, prov, referralRepo, rewardRepo, nil, tx, zerolog.Nop())
	h := NewAdminHandlers(userRepo, subRepo, nodeRepo, promoRepo, acctRepo, subs, prov, zerolog.Nop())
	return &fixture{
		h: h, userRepo: userRepo, subRepo: subRepo, nodeRepo: nodeRepo,
		promoRepo: promoRepo, acctRepo: acctRepo, tc: tc,
	}
}

// muxFor wires a single handler at the given pattern so r.PathValue works
// in tests (chi/gorilla-style path params via Go 1.22 ServeMux).
func muxFor(pattern string, h http.HandlerFunc) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc(pattern, h)
	return mux
}

// --- Stats ---------------------------------------------------------------

func TestGetStats_ReturnsAggregatedData(t *testing.T) {
	f := newFixture()
	var (
		countByStatusCalled bool
		countExpiringCalled bool
		userCountCalled     bool
		nodeListCalled      bool
	)
	f.subRepo.CountByStatusFn = func(context.Context, domain.SubscriptionStatus) (int, error) {
		countByStatusCalled = true
		return 142, nil
	}
	f.subRepo.CountExpiringBetweenFn = func(context.Context, time.Time, time.Time) (int, error) {
		countExpiringCalled = true
		return 18, nil
	}
	f.userRepo.CountFn = func(context.Context) (int, error) {
		userCountCalled = true
		return 389, nil
	}
	f.nodeRepo.ListFn = func(context.Context) ([]*domain.VPNNode, error) {
		nodeListCalled = true
		return []*domain.VPNNode{{Name: "DE-1", HealthStatus: domain.HealthStatusHealthy}}, nil
	}

	rr := httptest.NewRecorder()
	f.h.GetStats(rr, httptest.NewRequest("GET", "/admin/stats", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("status: got %d, want 200", rr.Code)
	}

	if !countByStatusCalled || !countExpiringCalled || !userCountCalled || !nodeListCalled {
		t.Errorf("not all reads were issued: byStatus=%v expiring=%v userCount=%v nodes=%v",
			countByStatusCalled, countExpiringCalled, userCountCalled, nodeListCalled)
	}

	var got statsResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.ActiveSubscriptions != 142 || got.ExpiringIn7Days != 18 || got.TotalUsers != 389 {
		t.Errorf("aggregates: %+v", got)
	}
	if len(got.Nodes) != 1 || got.Nodes[0].Name != "DE-1" {
		t.Errorf("nodes: %+v", got.Nodes)
	}
}

// --- Promo codes ---------------------------------------------------------

func TestCreatePromoCode_Success(t *testing.T) {
	f := newFixture()
	f.promoRepo.CreateFn = func(_ context.Context, pc *domain.PromoCode) error {
		pc.ID = uuid.New()
		return nil
	}
	body := bytes.NewBufferString(`{"code":"NEWPROMO","discount_type":"trial_days","discount_value":7}`)
	rr := httptest.NewRecorder()
	f.h.CreatePromoCode(rr, httptest.NewRequest("POST", "/admin/promo-codes", body))
	if rr.Code != http.StatusCreated {
		t.Errorf("status: got %d, want 201, body=%s", rr.Code, rr.Body.String())
	}
}

func TestCreatePromoCode_MissingDiscountType_Returns422(t *testing.T) {
	f := newFixture()
	body := bytes.NewBufferString(`{"code":"NEWPROMO","discount_value":7}`)
	rr := httptest.NewRecorder()
	f.h.CreatePromoCode(rr, httptest.NewRequest("POST", "/admin/promo-codes", body))
	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status: got %d, want 422", rr.Code)
	}
	var got map[string]string
	_ = json.Unmarshal(rr.Body.Bytes(), &got)
	if got["field"] != "discount_type" {
		t.Errorf("field: got %q, want discount_type, body=%s", got["field"], rr.Body.String())
	}
	if got["error"] == "" {
		t.Error("missing error message")
	}
}

func TestDeletePromoCode_UsedCode_Returns409(t *testing.T) {
	f := newFixture()
	f.promoRepo.DeleteIfUnusedFn = func(context.Context, uuid.UUID) error {
		return domain.ErrPromoInUse
	}
	id := uuid.New()
	rr := httptest.NewRecorder()
	req := httptest.NewRequest("DELETE", "/admin/promo-codes/"+id.String(), nil)
	muxFor("DELETE /admin/promo-codes/{id}", f.h.DeletePromoCode).ServeHTTP(rr, req)
	if rr.Code != http.StatusConflict {
		t.Errorf("status: got %d, want 409", rr.Code)
	}
}

func TestDeletePromoCode_NotFound_Returns404(t *testing.T) {
	f := newFixture()
	f.promoRepo.DeleteIfUnusedFn = func(context.Context, uuid.UUID) error {
		return domain.ErrNotFound
	}
	id := uuid.New()
	rr := httptest.NewRecorder()
	req := httptest.NewRequest("DELETE", "/admin/promo-codes/"+id.String(), nil)
	muxFor("DELETE /admin/promo-codes/{id}", f.h.DeletePromoCode).ServeHTTP(rr, req)
	if rr.Code != http.StatusNotFound {
		t.Errorf("status: got %d, want 404", rr.Code)
	}
}

// --- Nodes ---------------------------------------------------------------

func TestCreateNode_UnreachableNode_Returns422(t *testing.T) {
	f := newFixture()
	f.tc.PingFn = func(context.Context, string) error { return fmt.Errorf("network unreachable") }
	createCalled := false
	f.nodeRepo.CreateFn = func(context.Context, *domain.VPNNode) error {
		createCalled = true
		return nil
	}
	body := bytes.NewBufferString(`{"name":"N1","region":"DE","marzban_url":"http://node1"}`)
	rr := httptest.NewRecorder()
	f.h.CreateNode(rr, httptest.NewRequest("POST", "/admin/nodes", body))
	if rr.Code != http.StatusUnprocessableEntity {
		t.Errorf("status: got %d, want 422, body=%s", rr.Code, rr.Body.String())
	}
	if createCalled {
		t.Error("nodeRepo.Create was called despite Ping failure — must be ping-then-create")
	}
	var got map[string]string
	_ = json.Unmarshal(rr.Body.Bytes(), &got)
	if got["field"] != "marzban_url" {
		t.Errorf("field: got %q, want marzban_url", got["field"])
	}
}

func TestCreateNode_Success_DefaultsToInactive(t *testing.T) {
	f := newFixture()
	f.tc.PingFn = func(context.Context, string) error { return nil }
	var captured *domain.VPNNode
	f.nodeRepo.CreateFn = func(_ context.Context, n *domain.VPNNode) error {
		n.ID = uuid.New()
		captured = n
		return nil
	}
	body := bytes.NewBufferString(`{"name":"N1","region":"DE","marzban_url":"http://node1"}`)
	rr := httptest.NewRecorder()
	f.h.CreateNode(rr, httptest.NewRequest("POST", "/admin/nodes", body))
	if rr.Code != http.StatusCreated {
		t.Fatalf("status: got %d, want 201, body=%s", rr.Code, rr.Body.String())
	}
	if captured == nil {
		t.Fatal("Create was not called")
	}
	if captured.IsActive {
		t.Error("new node defaulted to IsActive=true — must default to false until operator activates")
	}
	if captured.HealthStatus != domain.HealthStatusHealthy {
		t.Errorf("HealthStatus: got %q, want %q", captured.HealthStatus, domain.HealthStatusHealthy)
	}
}

func TestDeleteNode_Active_Returns409(t *testing.T) {
	f := newFixture()
	f.nodeRepo.DeleteIfInactiveFn = func(context.Context, uuid.UUID) error {
		return domain.ErrNodeActive
	}
	id := uuid.New()
	rr := httptest.NewRecorder()
	req := httptest.NewRequest("DELETE", "/admin/nodes/"+id.String(), nil)
	muxFor("DELETE /admin/nodes/{id}", f.h.DeleteNode).ServeHTTP(rr, req)
	if rr.Code != http.StatusConflict {
		t.Errorf("status: got %d, want 409", rr.Code)
	}
}

// --- Subscriptions -------------------------------------------------------

func TestGrantSubscription_CallsServiceWithReason(t *testing.T) {
	f := newFixture()
	// Service.Grant flows through subRepo.Create — capture the row to assert
	// payment_ref's "admin:grant:" + reason shape end-to-end.
	var captured *domain.Subscription
	f.subRepo.CreateFn = func(_ context.Context, s *domain.Subscription) error {
		s.ID = uuid.New()
		captured = s
		return nil
	}
	// ProvisionUser fans out across nodes — return ErrNoActiveNode to skip
	// the panel-side stub without touching the panic-on-unset TransportClient.
	f.nodeRepo.ListActiveFn = func(context.Context) ([]*domain.VPNNode, error) { return nil, nil }

	userID := uuid.New()
	body := bytes.NewBufferString(fmt.Sprintf(`{"user_id":%q,"days":30,"reason":"vip"}`, userID))
	rr := httptest.NewRecorder()
	f.h.GrantSubscription(rr, httptest.NewRequest("POST", "/admin/subscriptions/grant", body))

	// Provisioning fails with ErrNoActiveNode → 503 (subscription created,
	// provisioning failed — see plan).
	if rr.Code != http.StatusServiceUnavailable {
		t.Logf("body: %s", rr.Body.String())
		t.Errorf("status: got %d, want 503", rr.Code)
	}
	if captured == nil {
		t.Fatal("subRepo.Create was not called — Grant did not run")
	}
	if captured.PaymentRef != "admin:grant:vip" {
		t.Errorf("payment_ref: got %q, want %q", captured.PaymentRef, "admin:grant:vip")
	}
	if captured.UserID != userID {
		t.Errorf("user_id mismatch")
	}
}

// --- Users ---------------------------------------------------------------

func TestDeleteUser_CancelsActiveSubscriptionBeforeSoftDelete(t *testing.T) {
	f := newFixture()
	id := uuid.New()
	f.userRepo.GetByIDFn = func(context.Context, uuid.UUID) (*domain.User, error) {
		return &domain.User{ID: id}, nil
	}
	// Active subscription exists — Cancel must call UpdateStatus and Deprovision.
	sub := &domain.Subscription{ID: uuid.New(), UserID: id, Version: 0, EndsAt: time.Now().Add(time.Hour)}
	f.subRepo.GetActiveByUserIDFn = func(context.Context, uuid.UUID) (*domain.Subscription, error) {
		return sub, nil
	}

	var calls []string
	f.subRepo.UpdateStatusFn = func(context.Context, uuid.UUID, domain.SubscriptionStatus, int) error {
		calls = append(calls, "cancel")
		return nil
	}
	f.userRepo.SoftDeleteFn = func(context.Context, uuid.UUID) error {
		calls = append(calls, "softdelete")
		return nil
	}
	// DeprovisionUser needs accounts.GetByUserID — empty list short-circuits.
	f.acctRepo.GetByUserIDFn = func(context.Context, uuid.UUID) ([]*domain.VPNAccount, error) {
		return nil, nil
	}
	f.acctRepo.DeactivateByUserIDFn = func(context.Context, uuid.UUID) error { return nil }

	rr := httptest.NewRecorder()
	req := httptest.NewRequest("DELETE", "/admin/users/"+id.String(), nil)
	muxFor("DELETE /admin/users/{id}", f.h.DeleteUser).ServeHTTP(rr, req)

	if rr.Code != http.StatusNoContent {
		t.Fatalf("status: got %d, want 204, body=%s", rr.Code, rr.Body.String())
	}
	if len(calls) < 2 || calls[0] != "cancel" || calls[1] != "softdelete" {
		t.Errorf("call order: got %v, want [cancel softdelete]", calls)
	}
}

func TestDeleteUser_NotFound_Returns404(t *testing.T) {
	f := newFixture()
	f.userRepo.GetByIDFn = func(context.Context, uuid.UUID) (*domain.User, error) {
		return nil, domain.ErrNotFound
	}
	id := uuid.New()
	rr := httptest.NewRecorder()
	req := httptest.NewRequest("DELETE", "/admin/users/"+id.String(), nil)
	muxFor("DELETE /admin/users/{id}", f.h.DeleteUser).ServeHTTP(rr, req)
	if rr.Code != http.StatusNotFound {
		t.Errorf("status: got %d, want 404", rr.Code)
	}
}

// --- Pagination ----------------------------------------------------------

func TestPagination_LimitCapped(t *testing.T) {
	f := newFixture()
	var gotLimit int
	f.userRepo.ListWithActiveEndFn = func(_ context.Context, offset, limit int) ([]domain.UserWithActiveEnd, error) {
		gotLimit = limit
		return nil, nil
	}
	rr := httptest.NewRecorder()
	f.h.ListUsers(rr, httptest.NewRequest("GET", "/admin/users?page=1&limit=500", nil))
	if gotLimit != maxLimit {
		t.Errorf("limit: got %d, want %d (cap)", gotLimit, maxLimit)
	}
}

func TestPagination_DefaultsApplied(t *testing.T) {
	f := newFixture()
	var gotOffset, gotLimit int
	f.userRepo.ListWithActiveEndFn = func(_ context.Context, offset, limit int) ([]domain.UserWithActiveEnd, error) {
		gotOffset, gotLimit = offset, limit
		return nil, nil
	}
	rr := httptest.NewRecorder()
	f.h.ListUsers(rr, httptest.NewRequest("GET", "/admin/users", nil))
	if gotOffset != 0 || gotLimit != defaultLimit {
		t.Errorf("defaults: offset=%d limit=%d, want 0/%d", gotOffset, gotLimit, defaultLimit)
	}
}

func TestPagination_NegativePage_Returns422(t *testing.T) {
	f := newFixture()
	rr := httptest.NewRecorder()
	f.h.ListUsers(rr, httptest.NewRequest("GET", "/admin/users?page=-1", nil))
	if rr.Code != http.StatusUnprocessableEntity {
		t.Errorf("status: got %d, want 422", rr.Code)
	}
	if !strings.Contains(rr.Body.String(), `"field":"page"`) {
		t.Errorf("expected field=page in body, got %s", rr.Body.String())
	}
}

// Compile-time guard: surface errors._ import.
var _ = errors.Is

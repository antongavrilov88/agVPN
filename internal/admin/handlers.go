// Admin HTTP handlers: users, subscriptions, nodes, promo codes, stats.
// Every handler writes JSON, every validation failure carries {error,field},
// and the read-heavy /admin/stats fans out with errgroup so the four counts
// don't run serially.
package admin

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/rs/zerolog"
	"golang.org/x/sync/errgroup"

	"github.com/antongavrilov88/vpn-service/internal/billing"
	"github.com/antongavrilov88/vpn-service/internal/domain"
	"github.com/antongavrilov88/vpn-service/internal/transport"
)

// adminBodyLimit caps request bodies. The admin API receives small JSON
// bodies (UUIDs, plan ids, reason strings) — 32 KiB is generous and bounds
// memory if a client misbehaves.
const adminBodyLimit = 32 * 1024

// AdminHandlers owns the operator-facing endpoint set. It deliberately does
// NOT inject PromoService — admin promo-code Create/List/Delete go through
// the repository directly (redemption is the bot's job, not the operator's).
type AdminHandlers struct {
	userRepo    domain.UserRepository
	subRepo     domain.SubscriptionRepository
	nodeRepo    domain.VPNNodeRepository
	promoRepo   domain.PromoCodeRepository
	accountRepo domain.VPNAccountRepository
	subSvc      *billing.SubscriptionService
	provSvc     *transport.ProvisioningService
	logger      zerolog.Logger
}

// NewAdminHandlers wires every dependency. Constructor order matches the
// struct field order so cmd/admin's call site reads naturally.
func NewAdminHandlers(
	userRepo domain.UserRepository,
	subRepo domain.SubscriptionRepository,
	nodeRepo domain.VPNNodeRepository,
	promoRepo domain.PromoCodeRepository,
	accountRepo domain.VPNAccountRepository,
	subSvc *billing.SubscriptionService,
	provSvc *transport.ProvisioningService,
	logger zerolog.Logger,
) *AdminHandlers {
	return &AdminHandlers{
		userRepo:    userRepo,
		subRepo:     subRepo,
		nodeRepo:    nodeRepo,
		promoRepo:   promoRepo,
		accountRepo: accountRepo,
		subSvc:      subSvc,
		provSvc:     provSvc,
		logger:      logger.With().Str("component", "admin").Logger(),
	}
}

// --- Users ---------------------------------------------------------------

// userListItem is the response shape for GET /admin/users. Nullable
// active_subscription_ends_at is *time.Time so the JSON null reflects "no
// active sub" cleanly.
type userListItem struct {
	ID                       uuid.UUID  `json:"id"`
	TelegramID               int64      `json:"telegram_id"`
	Username                 string     `json:"username"`
	CreatedAt                time.Time  `json:"created_at"`
	ActiveSubscriptionEndsAt *time.Time `json:"active_subscription_ends_at"`
}

// ListUsers handles GET /admin/users. Uses ListWithActiveEnd to avoid the
// N+1 a naive "List + per-row GetActive" implementation would produce.
func (h *AdminHandlers) ListUsers(w http.ResponseWriter, r *http.Request) {
	offset, limit, field, err := parsePagination(r)
	if err != nil {
		writeFieldError(w, err.Error(), field)
		return
	}
	users, err := h.userRepo.ListWithActiveEnd(r.Context(), offset, limit)
	if err != nil {
		h.logger.Error().Err(err).Msg("list users")
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	items := make([]userListItem, 0, len(users))
	for _, u := range users {
		items = append(items, userListItem{
			ID:                       u.ID,
			TelegramID:               u.TelegramID,
			Username:                 u.Username,
			CreatedAt:                u.CreatedAt,
			ActiveSubscriptionEndsAt: u.ActiveEndsAt,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"users": items})
}

// userDetail is the response shape for GET /admin/users/{id}.
type userDetail struct {
	User             *domain.User         `json:"user"`
	ActiveSubscription *domain.Subscription `json:"active_subscription"`
	Accounts         []*domain.VPNAccount `json:"accounts"`
}

// GetUser handles GET /admin/users/{id}.
func (h *AdminHandlers) GetUser(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeFieldError(w, "invalid uuid", "id")
		return
	}
	u, err := h.userRepo.GetByID(r.Context(), id)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			writeError(w, http.StatusNotFound, "user not found")
			return
		}
		h.logger.Error().Err(err).Msg("get user")
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	sub, err := h.subRepo.GetActiveByUserID(r.Context(), id)
	if err != nil && !errors.Is(err, domain.ErrNotFound) {
		h.logger.Error().Err(err).Msg("get user active sub")
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	accounts, err := h.accountRepo.GetByUserID(r.Context(), id)
	if err != nil {
		h.logger.Error().Err(err).Msg("get user accounts")
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, userDetail{User: u, ActiveSubscription: sub, Accounts: accounts})
}

// DeleteUser handles DELETE /admin/users/{id}. The Cancel-before-SoftDelete
// ordering is load-bearing: without it the active subscription would
// continue being counted by the ActiveSubscriptions gauge until ends_at
// naturally passes. Plan Part 0.3 made Cancel idempotent specifically so
// callers without an active sub still get a clean 204.
func (h *AdminHandlers) DeleteUser(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeFieldError(w, "invalid uuid", "id")
		return
	}
	// Verify user exists first so we can 404 cleanly instead of silently
	// "cancelling nothing then soft-deleting nothing".
	if _, err := h.userRepo.GetByID(r.Context(), id); err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			writeError(w, http.StatusNotFound, "user not found")
			return
		}
		h.logger.Error().Err(err).Msg("get user for delete")
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if err := h.subSvc.Cancel(r.Context(), id); err != nil {
		h.logger.Error().Err(err).Msg("cancel before delete")
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if err := h.userRepo.SoftDelete(r.Context(), id); err != nil {
		h.logger.Error().Err(err).Msg("soft delete user")
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- Subscriptions -------------------------------------------------------

// ListSubscriptions handles GET /admin/subscriptions?status=active.
// Status is optional — empty string passes through to the repo which then
// drops the WHERE clause.
func (h *AdminHandlers) ListSubscriptions(w http.ResponseWriter, r *http.Request) {
	offset, limit, field, err := parsePagination(r)
	if err != nil {
		writeFieldError(w, err.Error(), field)
		return
	}
	status := domain.SubscriptionStatus(r.URL.Query().Get("status"))
	if status != "" &&
		status != domain.SubscriptionStatusActive &&
		status != domain.SubscriptionStatusExpired &&
		status != domain.SubscriptionStatusCancelled {
		writeFieldError(w, "unknown status", "status")
		return
	}
	subs, err := h.subRepo.List(r.Context(), status, offset, limit)
	if err != nil {
		h.logger.Error().Err(err).Msg("list subscriptions")
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"subscriptions": subs})
}

// grantRequest is the body shape for POST /admin/subscriptions/grant.
type grantRequest struct {
	UserID string `json:"user_id"`
	Days   int    `json:"days"`
	Reason string `json:"reason"`
}

// GrantSubscription handles POST /admin/subscriptions/grant. Service-layer
// validation (Grant returns ErrGrantInvalid) is the source of truth — the
// handler does only the parse step. ErrNoActiveNode → 503 mirrors the
// CreateFromPromo error mapping (the subscription was created; provisioning
// failed; recovery worker will retry).
func (h *AdminHandlers) GrantSubscription(w http.ResponseWriter, r *http.Request) {
	var req grantRequest
	if err := readJSONBody(w, r, &req); err != nil {
		writeJSONBodyError(w, err)
		return
	}
	userID, err := uuid.Parse(req.UserID)
	if err != nil {
		writeFieldError(w, "invalid uuid", "user_id")
		return
	}
	sub, err := h.subSvc.Grant(r.Context(), userID, req.Days, strings.TrimSpace(req.Reason))
	switch {
	case errors.Is(err, domain.ErrGrantInvalid):
		// The service returns one error for "days <= 0" and another for
		// "empty reason"; surface a generic "field" on the 422 since the
		// service does not signal which one. Operators see both in the
		// error message.
		writeFieldError(w, err.Error(), "days_or_reason")
		return
	case errors.Is(err, domain.ErrNoActiveNode):
		// Subscription row WAS created; provisioning fanout failed because
		// no node is currently healthy. The recovery worker will retry —
		// 503 tells the operator to look at node health.
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"error":        "no active node — subscription created but not provisioned",
			"subscription": sub,
		})
		return
	case err != nil:
		h.logger.Error().Err(err).Msg("grant subscription")
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusCreated, sub)
}

// --- Nodes ---------------------------------------------------------------

// nodeListItem mirrors domain.VPNNode, kept as a separate type so the JSON
// representation can drift from the DB shape without rippling.
type nodeListItem struct {
	ID                uuid.UUID    `json:"id"`
	Name              string       `json:"name"`
	Region            string       `json:"region"`
	MarzbanURL        string       `json:"marzban_url"`
	IsActive          bool         `json:"is_active"`
	HealthStatus      domain.HealthStatus `json:"health_status"`
	LastHealthCheckAt *time.Time   `json:"last_health_check_at"`
}

// ListNodes handles GET /admin/nodes. Uses VPNNodeRepository.List (NOT
// ListActive) so the admin sees inactive rows too.
func (h *AdminHandlers) ListNodes(w http.ResponseWriter, r *http.Request) {
	nodes, err := h.nodeRepo.List(r.Context())
	if err != nil {
		h.logger.Error().Err(err).Msg("list nodes")
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	items := make([]nodeListItem, 0, len(nodes))
	for _, n := range nodes {
		items = append(items, nodeListItem{
			ID: n.ID, Name: n.Name, Region: n.Region,
			MarzbanURL: n.MarzbanURL, IsActive: n.IsActive,
			HealthStatus: n.HealthStatus, LastHealthCheckAt: n.LastHealthCheckAt,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"nodes": items})
}

// createNodeRequest is the body shape for POST /admin/nodes.
type createNodeRequest struct {
	Name       string `json:"name"`
	Region     string `json:"region"`
	MarzbanURL string `json:"marzban_url"`
}

// CreateNode handles POST /admin/nodes. Ping happens BEFORE save (so a
// dead URL never ends up in the database). Default IsActive=false is
// defensive — operator must explicitly flip the node Active via
// PUT /admin/nodes/{id}/active. Avoids "Ping succeeded but the panel is
// otherwise broken" hits the production fleet.
func (h *AdminHandlers) CreateNode(w http.ResponseWriter, r *http.Request) {
	var req createNodeRequest
	if err := readJSONBody(w, r, &req); err != nil {
		writeJSONBodyError(w, err)
		return
	}
	name := strings.TrimSpace(req.Name)
	region := strings.TrimSpace(req.Region)
	url := strings.TrimSpace(req.MarzbanURL)
	if name == "" {
		writeFieldError(w, "name is required", "name")
		return
	}
	if region == "" {
		writeFieldError(w, "region is required", "region")
		return
	}
	if url == "" {
		writeFieldError(w, "marzban_url is required", "marzban_url")
		return
	}

	// PingNode is the ONLY way admin code reaches TransportClient.Ping —
	// preserves "ProvisioningService is the only type holding repo+transport".
	if err := h.provSvc.PingNode(r.Context(), url); err != nil {
		h.logger.Warn().Err(err).Str("marzban_url", url).Msg("ping node before create")
		writeFieldError(w, "node unreachable", "marzban_url")
		return
	}

	node := &domain.VPNNode{
		Name: name, Region: region, MarzbanURL: url,
		IsActive:     false, // operator must flip to active explicitly
		HealthStatus: domain.HealthStatusHealthy,
	}
	if err := h.nodeRepo.Create(r.Context(), node); err != nil {
		if errors.Is(err, domain.ErrAlreadyExists) {
			writeError(w, http.StatusConflict, "node already exists")
			return
		}
		h.logger.Error().Err(err).Msg("create node")
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusCreated, node)
}

// setNodeActiveRequest is the body shape for PUT /admin/nodes/{id}/active.
type setNodeActiveRequest struct {
	Active bool `json:"active"`
}

// SetNodeActive handles PUT /admin/nodes/{id}/active.
func (h *AdminHandlers) SetNodeActive(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeFieldError(w, "invalid uuid", "id")
		return
	}
	var req setNodeActiveRequest
	if err := readJSONBody(w, r, &req); err != nil {
		writeJSONBodyError(w, err)
		return
	}
	if err := h.nodeRepo.SetActive(r.Context(), id, req.Active); err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			writeError(w, http.StatusNotFound, "node not found")
			return
		}
		h.logger.Error().Err(err).Msg("set node active")
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// DeleteNode handles DELETE /admin/nodes/{id}. Routes through DeleteIfInactive
// — predicate-in-DELETE means we don't need to check is_active first; the
// SQL refuses the delete atomically when the row is active.
func (h *AdminHandlers) DeleteNode(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeFieldError(w, "invalid uuid", "id")
		return
	}
	err = h.nodeRepo.DeleteIfInactive(r.Context(), id)
	switch {
	case errors.Is(err, domain.ErrNodeActive):
		writeError(w, http.StatusConflict, "node is active, deactivate first")
		return
	case errors.Is(err, domain.ErrNotFound):
		writeError(w, http.StatusNotFound, "node not found")
		return
	case err != nil:
		h.logger.Error().Err(err).Msg("delete node")
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- Promo codes ---------------------------------------------------------

// ListPromoCodes handles GET /admin/promo-codes.
func (h *AdminHandlers) ListPromoCodes(w http.ResponseWriter, r *http.Request) {
	offset, limit, field, err := parsePagination(r)
	if err != nil {
		writeFieldError(w, err.Error(), field)
		return
	}
	codes, err := h.promoRepo.List(r.Context(), offset, limit)
	if err != nil {
		h.logger.Error().Err(err).Msg("list promo codes")
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"promo_codes": codes})
}

// createPromoCodeRequest is the body shape for POST /admin/promo-codes.
type createPromoCodeRequest struct {
	Code          string     `json:"code"`
	DiscountType  string     `json:"discount_type"`
	DiscountValue int        `json:"discount_value"`
	MaxUses       *int       `json:"max_uses"`
	ExpiresAt     *time.Time `json:"expires_at"`
}

// CreatePromoCode handles POST /admin/promo-codes. created_by_user_id is
// always nil — admin-issued codes are distinguished from referral-issued
// codes by the absence of that field.
func (h *AdminHandlers) CreatePromoCode(w http.ResponseWriter, r *http.Request) {
	var req createPromoCodeRequest
	if err := readJSONBody(w, r, &req); err != nil {
		writeJSONBodyError(w, err)
		return
	}
	code := strings.TrimSpace(req.Code)
	if code == "" {
		writeFieldError(w, "code is required", "code")
		return
	}
	dt := domain.DiscountType(req.DiscountType)
	if dt != domain.DiscountTypeTrialDays && dt != domain.DiscountTypeCreditDays {
		writeFieldError(w, "discount_type must be trial_days or credit_days", "discount_type")
		return
	}
	if req.DiscountValue <= 0 {
		writeFieldError(w, "discount_value must be > 0", "discount_value")
		return
	}
	if req.MaxUses != nil && *req.MaxUses <= 0 {
		writeFieldError(w, "max_uses must be > 0 when provided", "max_uses")
		return
	}

	pc := &domain.PromoCode{
		Code:          code,
		DiscountType:  dt,
		DiscountValue: req.DiscountValue,
		MaxUses:       req.MaxUses,
		ExpiresAt:     req.ExpiresAt,
	}
	if err := h.promoRepo.Create(r.Context(), pc); err != nil {
		if errors.Is(err, domain.ErrAlreadyExists) {
			writeError(w, http.StatusConflict, "code already exists")
			return
		}
		h.logger.Error().Err(err).Msg("create promo code")
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusCreated, pc)
}

// DeletePromoCode handles DELETE /admin/promo-codes/{id}. DeleteIfUnused
// runs the predicate inside the DELETE — no handler-side check-then-delete,
// no TOCTOU race with concurrent redemptions.
func (h *AdminHandlers) DeletePromoCode(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeFieldError(w, "invalid uuid", "id")
		return
	}
	err = h.promoRepo.DeleteIfUnused(r.Context(), id)
	switch {
	case errors.Is(err, domain.ErrPromoInUse):
		writeError(w, http.StatusConflict, "code has been used, cannot delete")
		return
	case errors.Is(err, domain.ErrNotFound):
		writeError(w, http.StatusNotFound, "promo code not found")
		return
	case err != nil:
		h.logger.Error().Err(err).Msg("delete promo code")
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- Stats ---------------------------------------------------------------

// statsNode is the trimmed node shape returned in /admin/stats.
type statsNode struct {
	Name   string              `json:"name"`
	Status domain.HealthStatus `json:"status"`
}

// statsResponse is the body shape for GET /admin/stats.
type statsResponse struct {
	ActiveSubscriptions int         `json:"active_subscriptions"`
	ExpiringIn7Days     int         `json:"expiring_in_7_days"`
	TotalUsers          int         `json:"total_users"`
	Nodes               []statsNode `json:"nodes"`
}

// GetStats handles GET /admin/stats. Four parallel reads under errgroup —
// any failure cancels the rest and surfaces a 500. The fan-out is mostly
// to keep page load snappy; on a healthy DB the serial version would be
// fine, but the errgroup form makes the dependency explicit AND defends
// against a single slow query starving the others.
func (h *AdminHandlers) GetStats(w http.ResponseWriter, r *http.Request) {
	g, ctx := errgroup.WithContext(r.Context())
	var (
		active    int
		expiring  int
		total     int
		nodes     []*domain.VPNNode
	)
	now := time.Now().UTC()
	cutoff := now.Add(7 * 24 * time.Hour)

	g.Go(func() error {
		v, err := h.subRepo.CountByStatus(ctx, domain.SubscriptionStatusActive)
		active = v
		return err
	})
	g.Go(func() error {
		v, err := h.subRepo.CountExpiringBetween(ctx, now, cutoff)
		expiring = v
		return err
	})
	g.Go(func() error {
		v, err := h.userRepo.Count(ctx)
		total = v
		return err
	})
	g.Go(func() error {
		v, err := h.nodeRepo.List(ctx)
		nodes = v
		return err
	})

	if err := g.Wait(); err != nil {
		h.logger.Error().Err(err).Msg("stats fanout")
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}

	statsNodes := make([]statsNode, 0, len(nodes))
	for _, n := range nodes {
		statsNodes = append(statsNodes, statsNode{Name: n.Name, Status: n.HealthStatus})
	}
	writeJSON(w, http.StatusOK, statsResponse{
		ActiveSubscriptions: active,
		ExpiringIn7Days:     expiring,
		TotalUsers:          total,
		Nodes:               statsNodes,
	})
}

// readJSONBody decodes r.Body into v with a size cap enforced by
// http.MaxBytesReader (not io.LimitReader) so an oversize body surfaces
// as *http.MaxBytesError instead of silently truncating into a confusing
// JSON parse error. Callers translate the returned error via
// writeJSONBodyError to get the right 400/413 split.
func readJSONBody(w http.ResponseWriter, r *http.Request, v any) error {
	r.Body = http.MaxBytesReader(w, r.Body, adminBodyLimit)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return err
	}
	if len(body) == 0 {
		return errors.New("empty body")
	}
	return json.Unmarshal(body, v)
}

// Ensure the unused-import check stays satisfied even if errors gets
// trimmed out of view during edits.
var _ = context.Background

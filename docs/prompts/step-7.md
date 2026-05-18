# Step 7 — Admin API + Observability

> Paste this as the seed message in a fresh thread. It is self-contained:
> it names every contract Steps 1–6 left for this step to consume, calls
> out the AGENTS.md invariants this step crosses, and corrects four
> design-level mistakes the first draft made — the *transport-blast-radius
> break* in the node-add flow, the *missing Grant service method* under
> `/admin/subscriptions/grant`, the *orphaned active subscription* in the
> user-delete flow, and the *promo-code delete TOCTOU race* the first draft
> reintroduced. Part 0 captures the service- and repo-layer additions that
> everything else depends on — do not skip it.

---

**Project context:** Go VPN service monorepo. Steps 1–6 are complete. The system has: domain models, repository layer, Marzban ACL, service layer (`UserService`, `SubscriptionService`, `PromoService`, `ReferralService`, `ProvisioningService`), Telegram bot (telebot v3), Stripe + BTCPay webhooks, expiry + referral workers. `cmd/admin/main.go` runs the webhook HTTP server on port 8080 with three routes: `POST /webhooks/stripe`, `POST /webhooks/btcpay`, `GET /health`.

**Task:** Step 7 — Admin HTTP API and Observability (Prometheus metrics + node health checker).

**Project rules (AGENTS.md — read §5 plus the "Step 4 / 5 / 6 — Key design notes" blocks):** five constraints this step crosses and you MUST not break:

- **`ProvisioningService` is the ONLY type that combines `domain.VPNNodeRepository` with `domain.TransportClient`.** No other service may hold both. Step 7 needs node-reachability checks at admin-create time and per-tick Pings in the health checker — both go through new methods on `ProvisioningService`, not by injecting `TransportClient` elsewhere.
- **`Subscription.UpdateStatus` is the only way to mutate subscription state**, and it carries the optimistic-lock contract. The admin user-delete flow MUST cancel the active subscription, not leave it dangling — the gauge in Part D depends on this.
- **Race-safe predicates-in-UPDATE, not check-then-mutate.** `PromoCodeRepository.AtomicIncrement` enforces this pattern for redemption. The admin promo-code delete MUST follow the same shape (`DELETE ... WHERE id=$1 AND uses_count=0`), not handler-side TOCTOU.
- **Domain packages (`identity`, `billing`, `promotions`) coordinate through `transport`/`bot`/`worker` — not by importing each other directly.** Step 7 introduces `internal/admin/` as a fourth coordinating tier; the AGENTS.md update in Part I makes this explicit. Domain packages still don't import one another.
- **Workers belong in `cmd/worker`.** The new health checker is a worker. The bot crashing must not stop scheduled jobs.

**Key existing contracts** (Steps 1–6 — these exist today, do NOT redefine them):

- `billing.SubscriptionService` — `CreateFromPromo(ctx, userID, *domain.PromoCode)`, `CreateFromPayment(ctx, userID, planID, provider, paymentRef)`, `Expire(ctx, sub)`, `GetActive(ctx, userID)`, `ListExpiring(ctx, before)`. Optimistic-lock retry budget is 3.
- `transport.ProvisioningService` — `ProvisionUser`, `DeprovisionUser`, `ExtendUser`, `GetSubscriptionURLs`. Sole owner of `VPNNodeRepository + TransportClient`. Constructor in `cmd/admin/main.go` already builds it.
- `domain.TransportClient.Ping(ctx, nodeURL) error` — exists; the marzban client implements it. The health checker drives it; admins call it indirectly via `ProvisioningService.PingNode` (Part 0).
- `domain.Transactor.WithTx` — supports nested calls via `TxFromContext` (Step 6 contract). The admin-grant flow can wrap its work in `WithTx` even though `SubscriptionService` may internally also wrap.
- `domain.SubscriptionStatus` — `active | expired | cancelled`. `domain.PaymentProvider` — `stripe | btcpay | promo`.
- `cmd/admin/main.go` (Step 6) already wires `pgxpool`, all repos, `marzban`, `provisioning`, `subs` (`SubscriptionService`), `stripeSvc`, `btcpaySvc`. The `webhook.Server` it constructs gets folded into the new unified router in Part C — `internal/webhook/server.go` is deleted; lifecycle moves into `cmd/admin/main.go`.
- `cmd/worker/main.go` (Step 6) runs `ExpiryChecker` + `ReferralCron`. Part E adds a third worker (`HealthChecker`) to it.
- `pkg/config/config.go` — `AdminConfig{Port, BotUsername, BTCPayWebhookSecret}` exists. Part A appends `APIKey`.
- `internal/bot/middleware.go` (Step 5) — chain order `RecoverPanic → RateLimit → AutoRegister → <handler>`. Bot metrics in Part D go in at the *handler-registration* site (in `bot.go`), NOT as a fourth middleware — middleware can't label by handler.

**Tool-use note for the implementer:** before Part D, run a context7 lookup against `prometheus/client_golang` to confirm the current idioms for `prometheus.NewRegistry()`, `promhttp.HandlerFor`, and `prometheus.NewTimer`. The package is stable but the canonical examples shifted around the v1.19 release.

---

## Part 0 — Preflight: service- and repository-layer additions

These contracts are referenced by every subsequent part. Spec them first, implement them first, with their unit tests. Nothing in Parts B–F works without these.

### 0.1 `transport.ProvisioningService.PingNode`

```go
func (s *ProvisioningService) PingNode(ctx context.Context, marzbanURL string) error
```

Thin pass-through to `s.transport.Ping(ctx, marzbanURL)`, wrapped error: `fmt.Errorf("provisioning: ping node: %w", err)`. **The reason this method exists at all** is to keep `domain.TransportClient` out of `AdminHandlers` — preserving the "ProvisioningService is the only type holding both repo+transport" invariant from AGENTS.md.

Used by:
- `internal/admin/handlers.go` `POST /admin/nodes` — verifies a new node is reachable before saving the row.
- `internal/worker/health_checker.go` — per-tick reachability probe.

### 0.2 `billing.SubscriptionService.Grant`

```go
func (s *SubscriptionService) Grant(
    ctx context.Context,
    userID uuid.UUID,
    days int,
    reason string,
) (*domain.Subscription, error)
```

Creates a subscription row directly: `Status=Active`, `PlanID="promo"`, `StartsAt=now`, `EndsAt=now+days*24h`, `PaymentProvider=PaymentProviderPromo`, `PaymentRef="admin:grant:"+reason`. Wraps the `Create` in `transactor.WithTx`, then calls `provisioning.ProvisionUser` post-commit (mirroring `CreateFromPromo`'s shape). Does NOT fire the milestone callback — admin grants are not "paid". Validates `days > 0` and `reason != ""`, returning a sentinel `ErrGrantInvalid` (new error in `domain/errors.go`).

**Why a separate method rather than reusing `CreateFromPromo`:** `CreateFromPromo` takes a `*domain.PromoCode` and uses `code.Code` as the `PaymentRef`. Synthesizing a fake unsaved `*PromoCode` to call it would be a code smell and tightly couple admin tooling to the promo-redemption shape. `Grant` is the named intent.

### 0.3 `billing.SubscriptionService.Cancel`

```go
func (s *SubscriptionService) Cancel(ctx context.Context, userID uuid.UUID) error
```

Finds the user's active subscription via `GetActiveByUserID`; if none, returns nil (idempotent). Otherwise calls `subRepo.UpdateStatus(ctx, sub.ID, SubscriptionStatusCancelled, sub.Version)`, then `provisioning.DeprovisionUser(ctx, userID)` best-effort (log on failure, return nil — same pattern as `Expire`).

Used by:
- `internal/admin/handlers.go` `DELETE /admin/users/{id}` — cancels the active subscription before soft-deleting the user, so the user-delete flow doesn't orphan an `active` subscription row that the gauge in Part D would keep counting.

### 0.4 Repository additions (interface + pgx impl + mock for each)

| Repo | Method | Behavior |
|---|---|---|
| `UserRepository` | `ListWithActiveEnd(ctx, offset, limit int) ([]UserWithActiveEnd, error)` | Single SQL query: `LEFT JOIN subscriptions ON user_id AND status='active' AND ends_at > NOW()` → returns a value type `domain.UserWithActiveEnd{User; ActiveEndsAt *time.Time}`. **Avoids the N+1 the obvious "List + per-row GetActiveByUserID" implementation would produce.** |
| `UserRepository` | `Count(ctx) (int, error)` | `SELECT COUNT(*) FROM users WHERE deleted_at IS NULL`. |
| `SubscriptionRepository` | `List(ctx, status SubscriptionStatus, offset, limit int) ([]*Subscription, error)` | `WHERE status=$1` if non-empty; if empty status, no filter. Ordered by `created_at DESC`. |
| `SubscriptionRepository` | `CountByStatus(ctx, status SubscriptionStatus) (int, error)` | `WHERE status=$1`. |
| `SubscriptionRepository` | `CountExpiringBetween(ctx, from, to time.Time) (int, error)` | `WHERE status='active' AND ends_at BETWEEN $1 AND $2`. |
| `PromoCodeRepository` | `List(ctx, offset, limit int) ([]*PromoCode, error)` | Ordered by `created_at DESC`. Includes `uses_count`. |
| `PromoCodeRepository` | `DeleteIfUnused(ctx, id uuid.UUID) error` | **Predicate in UPDATE/DELETE, NOT handler-side check-then-delete.** `DELETE FROM promo_codes WHERE id=$1 AND uses_count=0`. Returns new sentinel `ErrPromoInUse` if 0 rows affected AND the code exists (do a single follow-up `SELECT 1 WHERE id=$1` to distinguish "in use" from `ErrNotFound`). This mirrors `AtomicIncrement`'s predicate-in-UPDATE pattern from Step 2; the alternative (handler reads `uses_count`, then deletes) has a TOCTOU race with concurrent redemptions. |
| `VPNNodeRepository` | `Create(ctx, node *VPNNode) error` | Standard insert. |
| `VPNNodeRepository` | `List(ctx) ([]*VPNNode, error)` | All nodes (active and inactive); ordered by `name`. The existing `ListActive` is kept for provisioning. |
| `VPNNodeRepository` | `SetActive(ctx, id uuid.UUID, active bool) error` | `UPDATE vpn_nodes SET is_active=$2 WHERE id=$1`. |
| `VPNNodeRepository` | `DeleteIfInactive(ctx, id uuid.UUID) error` | `DELETE FROM vpn_nodes WHERE id=$1 AND is_active=false`. Returns new sentinel `ErrNodeActive` if 0 rows affected AND the node exists. Same predicate-in-DELETE pattern as `DeleteIfUnused`. |

New sentinel errors in `internal/domain/errors.go`: `ErrPromoInUse`, `ErrNodeActive`, `ErrGrantInvalid`.

New value type in `internal/domain/models.go`: `UserWithActiveEnd { User; ActiveEndsAt *time.Time }` (or in a dedicated `admin_views.go` if you prefer separation — but `models.go` is fine, it's domain-owned).

Mocks in `internal/domain/mocks/` follow the existing `<Method>Fn` convention.

---

## Part A — Admin API key middleware (`internal/admin/middleware.go`)

```go
// RequireAPIKey returns a middleware that enforces Authorization: Bearer <key>.
// expectedKey MUST NOT be empty — empty key at startup panics. The comparison
// is constant-time (subtle.ConstantTimeCompare) so the key length cannot be
// extracted from response timing. Single-admin internal API, low real risk,
// one-line habit worth keeping.
func RequireAPIKey(expectedKey string) func(http.Handler) http.Handler
```

- Reads `Authorization` header, expects `Bearer {key}`.
- Constant-time compare via `subtle.ConstantTimeCompare` — the comment in code MUST call this out (per AGENTS.md "comments explain why").
- Missing header / wrong prefix / wrong key → `401` JSON `{"error":"unauthorized"}`.
- Empty `expectedKey` at constructor time → panic with `"admin: RequireAPIKey: ADMIN_API_KEY must not be empty"`. Fail-fast — same idiom as `config.MustLoad`.

Append to `pkg/config/config.go` `AdminConfig`:

```go
APIKey string `env:"ADMIN_API_KEY" env-required:"true"`
```

`.env.example` gets a corresponding entry.

---

## Part B — Admin API handlers (`internal/admin/handlers.go`)

```go
type AdminHandlers struct {
    userRepo    domain.UserRepository
    subRepo     domain.SubscriptionRepository
    nodeRepo    domain.VPNNodeRepository
    promoRepo   domain.PromoCodeRepository
    accountRepo domain.VPNAccountRepository
    subSvc      *billing.SubscriptionService
    provSvc     *transport.ProvisioningService  // exposes Grant/Cancel via subSvc; PingNode directly
    logger      zerolog.Logger
}
```

Note: `PromoService` is intentionally NOT injected — none of the admin endpoints redeem codes (Create/List/Delete go via repo directly).

All routes return `application/json` with `Content-Type` always set. Validation errors return `422` with body shape `{"error":"...","field":"..."}` — never a bare status code. Pagination params validated: `limit` capped at 200, `page ≥ 1`, defaults applied if absent.

### Users
- `GET /admin/users?page=1&limit=50` — backed by `UserRepository.ListWithActiveEnd`. Response items: `{id, telegram_id, username, created_at, active_subscription_ends_at}` (last field nullable).
- `GET /admin/users/{id}` — user detail + active subscription (may be null) + vpn accounts (may be empty).
- `DELETE /admin/users/{id}` — calls `subSvc.Cancel(ctx, id)` (cancels active sub + deprovisions), then `userRepo.SoftDelete(ctx, id)`. Returns 204. If user not found → 404.

### Subscriptions
- `GET /admin/subscriptions?status=active&page=1&limit=50` — `status` optional; missing/empty means all.
- `POST /admin/subscriptions/grant` — body `{"user_id": "...", "days": 30, "reason": "..."}` — calls `subSvc.Grant(ctx, userID, days, reason)`. `ErrGrantInvalid` → 422. `ErrNoActiveNode` (from provisioning) → 503 (subscription was created; provisioning failed; the recovery worker will retry — this is the same shape `CreateFromPromo` already returns).

### Nodes
- `GET /admin/nodes` — `VPNNodeRepository.List` (includes inactive); response includes `is_active`, `health_status`, `last_health_check_at`.
- `POST /admin/nodes` — body `{"name","region","marzban_url"}` — calls `provSvc.PingNode(ctx, marzbanURL)` BEFORE saving. On Ping failure → 422 `{"error":"node unreachable","field":"marzban_url"}`. On success → `nodeRepo.Create` with **`IsActive: false, HealthStatus: HealthStatusHealthy`** (defensive: a newly-added node is dark until the operator flips it active via `PUT .../active`, avoiding flaky-Ping-but-broken-panel pile-up).
- `PUT /admin/nodes/{id}/active` — body `{"active": true|false}` — `nodeRepo.SetActive`.
- `DELETE /admin/nodes/{id}` — `nodeRepo.DeleteIfInactive`. `ErrNodeActive` → 409 `{"error":"node is active, deactivate first"}`. `ErrNotFound` → 404.

### Promo codes
- `GET /admin/promo-codes?page=1&limit=50` — paginated list with `uses_count`.
- `POST /admin/promo-codes` — body `{"code","discount_type","discount_value","max_uses","expires_at"}` — `created_by_user_id` is null (admin-issued). `expires_at` and `max_uses` are optional/nullable. Validation: `discount_type` must be `trial_days` or `credit_days`; `discount_value > 0`; `code` non-empty after trim. `ErrAlreadyExists` from repo → 409.
- `DELETE /admin/promo-codes/{id}` — `promoRepo.DeleteIfUnused`. `ErrPromoInUse` → 409 `{"error":"code has been used, cannot delete"}`. `ErrNotFound` → 404.

### Stats dashboard
- `GET /admin/stats` — response:
  ```json
  {
    "active_subscriptions": 142,
    "expiring_in_7_days": 18,
    "total_users": 389,
    "nodes": [{"name":"DE-1","status":"healthy"},...]
  }
  ```
  Implemented with `errgroup.Group` running four parallel reads: `subRepo.CountByStatus(active)`, `subRepo.CountExpiringBetween(now, now+7d)`, `userRepo.Count`, `nodeRepo.List` (then map to `{name,status}`). Any error from the group → 500.

---

## Part C — Router (`internal/admin/router.go`)

Pure `net/http` with `http.ServeMux` (Go 1.22 pattern-matching mux — supports `GET /admin/users/{id}` natively; no external router dep).

```go
type RouterDeps struct {
    Cfg           config.AdminConfig
    Handlers      *AdminHandlers
    Metrics       http.Handler        // promhttp handler from internal/metrics
    StripeHandler http.Handler        // POST /webhooks/stripe
    BTCPayHandler http.Handler        // POST /webhooks/btcpay
}

func NewRouter(deps RouterDeps) http.Handler
```

Routes:

| Path | Auth | Notes |
|---|---|---|
| `POST /webhooks/stripe` | none (signature-verified internally) | wrapped by `requestLogger` |
| `POST /webhooks/btcpay` | none (signature-verified internally) | wrapped by `requestLogger` |
| `GET  /health` | none | wrapped by `requestLogger` |
| `GET  /metrics` | none | Prometheus scrapes this — must remain unauthenticated for in-cluster scraping. Restrict at network level (compose network / firewall), not application level. |
| `GET  /admin/...` | `RequireAPIKey` | every admin route wrapped by `RequireAPIKey` THEN `requestLogger` |

**`requestLogger` wraps ALL routes (admin + webhooks + health), not admin-only.** Webhooks are the loudest, most failure-prone routes; losing method/path/status/duration there is precisely the visibility you need. The `/metrics` path is optionally excluded from logging (it's hit every 15s by Prometheus and would spam logs) — that's the only carve-out.

Migrate Stripe and BTCPay webhook handlers out of `internal/webhook/server.go`. They become `http.HandlerFunc` values inside `internal/admin/webhooks.go` (or stay as methods on a small `webhookHandlers` struct in the same package). **Delete `internal/webhook/server.go` and its tests** — the `Server` struct's lifecycle wrap was thin; fold `http.Server` + `srv.Shutdown` directly into `cmd/admin/main.go` (less ceremony, one fewer half-empty package).

---

## Part D — Prometheus metrics (`internal/metrics/metrics.go`)

Use `github.com/prometheus/client_golang/prometheus` + `promhttp`.

```go
type Metrics struct {
    ActiveSubscriptions  prometheus.Gauge
    WebhookEvents        *prometheus.CounterVec    // labels: provider, status (success|error|duplicate)
    NodeHealthStatus     *prometheus.GaugeVec      // labels: node (1=healthy 0=down)
    BotHandlerDuration   *prometheus.HistogramVec  // labels: handler
    ExpiryCheckerRuns    *prometheus.CounterVec    // labels: status
    ReferralCronRuns     *prometheus.CounterVec    // labels: status
    HealthCheckerRuns    *prometheus.CounterVec    // labels: status
    Registry             *prometheus.Registry
}

func New() *Metrics                  // registers all collectors against a NEW registry
func (m *Metrics) Handler() http.Handler  // returns promhttp.HandlerFor(m.Registry, ...)
```

**Custom registry, not the global default.** `prometheus.NewRegistry()` — NOT `prometheus.MustRegister` on the package-global default registry. The default global auto-registers Go runtime collectors (`go_goroutines`, `go_memstats_*`); those pollute test snapshots and make `TestMetrics_WebhookEventCounter` brittle. A scoped registry is deterministic in tests and gives explicit control over what `/metrics` exposes. Add a `// scoped registry — see Step 7 design note` comment.

Label names are consistent across the metric and the gauge struct: `node` for `NodeHealthStatus`, `handler` for `BotHandlerDuration`, `status` for all `*Runs`/`WebhookEvents` counters.

### Gauge freshness: a dedicated 30-second refresh ticker

`ActiveSubscriptions` is updated by a **separate, fast ticker in `cmd/admin/main.go`** (or in `internal/metrics/refresher.go` as a standalone struct), NOT by the hourly `ExpiryChecker`. Tying it to the expiry sweep gives a 60-minute staleness window — too long for a "right now" gauge. The refresher just calls `subRepo.CountByStatus(ctx, SubscriptionStatusActive)` every 30 seconds and `metrics.ActiveSubscriptions.Set(float64(n))`. Cheap query, dedicated purpose.

```go
type SubscriptionGaugeRefresher struct {
    subRepo  domain.SubscriptionRepository
    metrics  *metrics.Metrics
    logger   zerolog.Logger
    done     chan struct{}
}
// Start/Stop follow the same shape as worker.ExpiryChecker.
// Interval: 30 seconds. No jitter (only one instance, no fleet alignment).
```

Place this in `internal/metrics/refresher.go` (same package as the metrics). It's a metrics-concern that happens to need a repo; it doesn't belong in `internal/worker`.

### Instrumentation sites

| Site | Metric | Pattern |
|---|---|---|
| `billing.StripeService.HandleWebhook` | `WebhookEvents{provider="stripe", status=...}` | `success` on full processing, `duplicate` on `ErrAlreadyExists` from `PaymentEventRepository.Record`, `error` otherwise. Increment AFTER the work — never increment in a `defer` that fires on panic. |
| `billing.BTCPayService.HandleWebhook` | `WebhookEvents{provider="btcpay", status=...}` | same shape |
| `worker.ExpiryChecker.runOnce` | `ExpiryCheckerRuns{status=...}` | one increment per tick |
| `worker.ReferralCron.runOnce` | `ReferralCronRuns{status=...}` | one increment per tick |
| `worker.HealthChecker.runOnce` (Part E) | `HealthCheckerRuns{status=...}` + `NodeHealthStatus{node=name}` set per node |
| Bot handler registration sites in `internal/bot/bot.go` | `BotHandlerDuration{handler=...}` | wrap each `b.Handle("/start", h, ...)` call with `withMetrics("start", h, m)` — see below |

**Bot handler metrics: instrument at registration, not in middleware.** A middleware sees `telebot.Context` but doesn't know which handler will run — that's resolved by telebot's dispatcher after middleware. The clean approach is a one-line helper:

```go
// withMetrics decorates a telebot.HandlerFunc with a duration histogram
// observation labelled by handler name. Wrap at b.Handle(...) registration
// sites so the label is known statically.
func withMetrics(name string, h telebot.HandlerFunc, m *metrics.Metrics) telebot.HandlerFunc {
    return func(c telebot.Context) error {
        timer := prometheus.NewTimer(m.BotHandlerDuration.WithLabelValues(name))
        defer timer.ObserveDuration()
        return h(c)
    }
}
```

Apply per route in `bot.go`: `b.Handle("/start", withMetrics("start", h.HandleStart, m), m_autoreg)`. The middleware chain stays untouched.

The Step 6 docstring at the top of `internal/bot/middleware.go` should grow a sibling note explaining why metrics live at the registration site, not in the chain.

---

## Part E — Health checker worker (`internal/worker/health_checker.go`)

New worker, joins `ExpiryChecker` and `ReferralCron` in `cmd/worker/main.go`. Uses `ProvisioningService.PingNode` (per the §0.1 contract) to keep the transport-blast-radius invariant intact — `HealthChecker` does NOT hold `domain.TransportClient` directly.

```go
type HealthChecker struct {
    nodeRepo domain.VPNNodeRepository
    provSvc  *transport.ProvisioningService
    metrics  *metrics.Metrics
    logger   zerolog.Logger
    done     chan struct{}
    wg       sync.WaitGroup

    // failures and successes track consecutive same-result counts per node.
    // Symmetric thresholds prevent flapping in BOTH directions: 3 consecutive
    // failures to flip healthy→down, 3 consecutive successes to flip down→healthy.
    // The map is in-memory and per-process; worker restarts reset the counters
    // (acceptable — restart noise is far less common than steady state).
    failures  map[uuid.UUID]int
    successes map[uuid.UUID]int
}
```

- Ticker interval: 60 seconds (no jitter — only one instance, no fleet alignment to defend against).
- Each tick: `nodeRepo.ListActive` → for each node, `provSvc.PingNode(ctx, node.MarzbanURL)`.
  - Success: clear `failures[id]`; `successes[id]++`. If `successes[id] >= 3` AND current `HealthStatus != Healthy`, call `nodeRepo.UpdateHealth(id, Healthy, now)` and reset `successes`.
  - Failure: clear `successes[id]`; `failures[id]++`. If `failures[id] >= 3` AND current `HealthStatus != Down`, call `nodeRepo.UpdateHealth(id, Down, now)` and reset `failures`; log at Warn with node name and last error.
  - In both cases set `metrics.NodeHealthStatus.WithLabelValues(node.Name).Set(...)` (1=healthy, 0=down).
- `HealthCheckerRuns{status=success|error}` counter incremented per tick.

Add `HealthChecker` to `cmd/worker/main.go` alongside the existing two. Shutdown order: `cron.Stop() → expiry.Stop() → health.Stop()` (health last; it has the shortest per-tick work).

**Operational invariant (worth documenting in AGENTS.md Part I):** all Marzban panels in the fleet share the same admin credentials (`cfg.Marzban.Username/Password`). `ProvisioningService.PingNode` will return success on a panel whose admin credentials differ from the cluster's — because the network path is up — and the first real `CreateUser` to that panel will then `401-after-retry`. Either operators keep credentials in sync, or a future step adds per-node credentials.

---

## Part F — Wiring (`cmd/admin/main.go`)

The existing Step 6 wiring stays; this part extends it. Replace the `webhook.Server` block at the bottom with the unified router and an inline `http.Server`. Order of additions:

1. `metrics := metrics.New()` after the logger is built.
2. New repos that Part 0 introduced get constructed alongside the existing ones (`userRepo`, `promoRepo` — these were skipped in the Step 6 wiring because `cmd/admin` didn't need them then; now it does).
3. `adminHandlers := admin.NewAdminHandlers(userRepo, subRepo, nodeRepo, promoRepo, accountRepo, subs, provisioning, zl)`.
4. Stripe + BTCPay handlers become `http.HandlerFunc` values constructed inline (or via `admin.NewWebhookHandlers(stripeSvc, btcpaySvc, zl)`).
5. `router := admin.NewRouter(admin.RouterDeps{Cfg: cfg.Admin, Handlers: adminHandlers, Metrics: metrics.Handler(), StripeHandler: ..., BTCPayHandler: ...})`.
6. `gaugeRefresher := metrics.NewSubscriptionGaugeRefresher(subRepo, metrics, zl); gaugeRefresher.Start(); defer gaugeRefresher.Stop()`.
7. `srv := &http.Server{Addr: ":"+strconv.Itoa(cfg.Admin.Port), Handler: router, ReadHeaderTimeout: 10*time.Second}`.
8. `go func() { if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) { log.Fatal(err, "listen and serve") } }()`.
9. Graceful shutdown on SIGINT/SIGTERM: `srv.Shutdown(ctx)` with a 15-second timeout. Stop the gauge refresher first; HTTP server second.

`internal/webhook/server.go` and `internal/webhook/server_test.go` are deleted in this step. Move any reusable helpers (e.g. `writeJSON`, `writeError`, `maxBodyBytes` constant, signature header constants) into `internal/admin/`.

---

## Part G — Tests

**`internal/admin/handlers_test.go`** — use `net/http/httptest` throughout; manual mocks for all repos (the `<Method>Fn` convention from Step 2). Required cases:

- `TestGetStats_ReturnsAggregatedData` — mocks return counts, verify JSON shape and that all four reads were issued.
- `TestCreatePromoCode_Success`.
- `TestCreatePromoCode_MissingDiscountType_Returns422` — body `{"error":"...","field":"discount_type"}`.
- `TestDeletePromoCode_UsedCode_Returns409` — mock returns `ErrPromoInUse`.
- `TestDeletePromoCode_NotFound_Returns404`.
- `TestCreateNode_UnreachableNode_Returns422` — `TransportClientMock.PingFn` returns error; node is NOT saved (assert `nodeRepo.CreateFn` was not called).
- `TestCreateNode_Success_DefaultsToInactive` — pin the `IsActive: false` default explicitly.
- `TestDeleteNode_Active_Returns409` — mock returns `ErrNodeActive`.
- `TestRequireAPIKey_MissingHeader_Returns401`.
- `TestRequireAPIKey_WrongKey_Returns401`.
- `TestRequireAPIKey_CorrectKey_Passes`.
- `TestRequireAPIKey_EmptyExpectedKey_Panics` — pins the Part A panic contract.
- `TestGrantSubscription_CallsServiceWithReason` — assert `subSvc.Grant` was called with the parsed args; assert `PaymentRef == "admin:grant:reason-value"` via a mock or a `Grant` test in the billing package.
- `TestDeleteUser_CancelsActiveSubscriptionBeforeSoftDelete` — assert call order: `subSvc.Cancel` precedes `userRepo.SoftDelete`.
- `TestPagination_LimitCapped` — request `limit=500`; verify repo received `200`.
- `TestPagination_DefaultsApplied` — request with no params; verify repo received `offset=0, limit=50`.
- `TestPagination_NegativePage_Returns422`.

**`internal/billing/service_grant_test.go`** — new file (or appended to `service_test.go`):
- `TestGrant_Success_PaymentRefShape` — pin `"admin:grant:"+reason`.
- `TestGrant_InvalidDays_ReturnsErrGrantInvalid`.
- `TestGrant_EmptyReason_ReturnsErrGrantInvalid`.
- `TestGrant_ProvisionsAfterCommit` — assert `ProvisionUser` called with the right `endsAt`.

**`internal/billing/service_cancel_test.go`** — similar:
- `TestCancel_ActiveSub_SetsCancelledAndDeprovisions`.
- `TestCancel_NoActiveSub_ReturnsNil` (idempotent).

**`internal/store/admin_repos_test.go`** — testcontainers, real Postgres (matches existing `internal/store/*_test.go` style):
- `TestDeleteIfUnused_AtomicWithConcurrentIncrement` — start two goroutines: one calls `AtomicIncrement`, the other calls `DeleteIfUnused`. Verify exactly one wins; if delete wins, increment returns `ErrPromoExhausted` (no row to update); if increment wins, delete returns `ErrPromoInUse`. **This test pins the predicate-in-UPDATE/DELETE invariant.**
- `TestDeleteIfInactive_ActiveNode_ReturnsErrNodeActive`.
- `TestListWithActiveEnd_LeftJoinShape` — user with active sub returns populated `ActiveEndsAt`; user without returns nil.

**`internal/metrics/metrics_test.go`**:
- `TestMetrics_WebhookEventCounter` — increment stripe success twice, scrape `/metrics`, regex `vpn_webhook_events_total{provider="stripe",status="success"} 2`.
- `TestMetrics_NodeHealthGauge_Transitions` — set node A to 1, then 0; verify both transitions visible.
- `TestMetrics_CustomRegistry_NoRuntimeCollectors` — scrape `/metrics`, assert `go_goroutines` is NOT present (pins the scoped-registry invariant — if someone "fixes" this by switching to the default registry, this test fails immediately).

**`internal/worker/health_checker_test.go`**:
- `TestHealthChecker_ThreeConsecutiveFailures_FlipsToDown`.
- `TestHealthChecker_SingleFailure_DoesNotFlip` — pins the threshold.
- `TestHealthChecker_RecoveryRequiresThreeSuccesses` — pins the symmetric recovery rule.
- `TestHealthChecker_UpdatesGaugeEachTick`.

---

## Part H — docker-compose + Prometheus config

Append to `deploy/docker-compose.yml`:

```yaml
prometheus:
  image: prom/prometheus:v2.51.0
  volumes:
    - ./deploy/prometheus.yml:/etc/prometheus/prometheus.yml
    - prometheus_data:/prometheus
  ports: ["9090:9090"]
  networks: [vpn-net]

grafana:
  image: grafana/grafana:10.4.0
  volumes:
    - grafana_data:/var/lib/grafana
  ports: ["3000:3000"]
  environment:
    GF_SECURITY_ADMIN_PASSWORD: admin
  networks: [vpn-net]
```

Named volumes `prometheus_data` and `grafana_data` go in the top-level `volumes:` block.

Create `deploy/prometheus.yml`:

```yaml
global:
  scrape_interval: 15s
scrape_configs:
  - job_name: vpn-admin
    static_configs:
      - targets: ['admin:8080']
```

---

## Part I — AGENTS.md updates

Append a "Step 7 — Key design notes" block to `AGENTS.md` covering:

- **`internal/admin` is the fourth coordinating tier** alongside `transport`/`bot`/`worker`. Domain packages still don't import one another. Update the §3 Repo layout bullet to add `admin/`.
- **The unified router pattern.** `internal/webhook` is deleted; webhooks + admin + health + metrics all live behind one `http.ServeMux` in `internal/admin/router.go`. Auth split is route-pattern-driven (`/admin/*` requires `RequireAPIKey`; everything else is public, with webhooks self-authenticating via payload signature).
- **`ProvisioningService.PingNode` is the only way to call `TransportClient.Ping` from outside the worker/provisioning code.** Preserves the "ProvisioningService is the only type holding repo+transport" invariant.
- **Custom Prometheus registry, never the global default.** Cite the test isolation argument; the `TestMetrics_CustomRegistry_NoRuntimeCollectors` test fails if this is ever "fixed" the wrong way.
- **Bot handler metrics live at the registration site (`internal/bot/bot.go`), not in middleware.** Telebot's dispatcher resolves handler identity after middleware; instrumenting in middleware would lose the label.
- **`HealthChecker` symmetric 3-tick thresholds + in-memory counter caveat.** Restart resets to 0; acceptable.
- **All panels in the Marzban fleet share `cfg.Marzban.Username/Password`.** Per-node credentials are out of scope until a future step.
- **`ActiveSubscriptions` gauge refresh is a dedicated 30s ticker**, NOT coupled to `ExpiryChecker`'s hourly sweep. Freshness bound is 30 seconds.
- **Predicate-in-UPDATE/DELETE pattern extended.** `PromoCodeRepository.DeleteIfUnused` and `VPNNodeRepository.DeleteIfInactive` follow the same pattern `AtomicIncrement` established in Step 2. Pinning tests prove it.
- **`SubscriptionService.Grant` exists for admin grants, separate from `CreateFromPromo`.** `PaymentRef = "admin:grant:" + reason`. Does NOT fire the milestone callback.
- **`DELETE /admin/users/{id}` cancels the active subscription before soft-deleting.** The `ActiveSubscriptions` gauge is purely status-based; without the cancel, a deleted user would keep being counted until `ends_at` passes.

Update §8 "Where we are / where we're going" — move Step 7 to DONE; the "Not yet built" list shrinks to (1) per-node Marzban credentials, (2) operator UI on top of the admin API, (3) tracing.

---

## Quality requirements (must hold)

- Go 1.22 `http.ServeMux` with method+path patterns. No external router dep.
- All admin responses are JSON; `Content-Type: application/json` always set.
- 422 responses include `{"error":"...","field":"..."}`. Never a bare status code.
- Pagination params validated: `limit` capped at 200, `page ≥ 1`, defaults applied if absent.
- Custom Prometheus registry — no `prometheus.MustRegister` on the package default.
- `subtle.ConstantTimeCompare` for the API key — code comment must call out why.
- `errgroup` for `/admin/stats`.
- Predicate-in-UPDATE/DELETE for `DeleteIfUnused` and `DeleteIfInactive`. NO handler-side check-then-mutate.
- `ProvisioningService.PingNode` is the only entry point from admin/worker code into `TransportClient.Ping`.
- `SubscriptionService.{Grant,Cancel}` are the named entry points for admin subscription operations; no direct `subRepo.Create`/`UpdateStatus` from `AdminHandlers`.
- `BotHandlerDuration` instrumentation is per-handler at the registration site in `bot.go`, NOT a middleware in `middleware.go`.
- `requestLogger` wraps webhook + health + admin routes; only `/metrics` is excluded.
- Every new file has a package comment (or, for files in an existing package, a file-top comment if the file owns a distinct concept).

# agVPN — Agent Briefing

Read this first. It's the fastest way to come up to speed on what we're building, how the code is organised, and what the next agent should and shouldn't do.

---

## 1. What this is

A production VPN service sold to retail users through a Telegram bot. The bot is the **only** user-facing surface — no web frontend, no mobile app. Payment runs through Stripe (cards) and BTCPay (crypto). Actual VPN provisioning sits behind [Marzban](https://github.com/Gozargah/Marzban), an X-Ray panel we talk to over its HTTP API.

The architecture follows Kleppmann's *Designing Data-Intensive Applications* principles: a single Go monolith broken into clearly bounded contexts, with a relational system of record (PostgreSQL) and Redis used only for transient state (cache, rate-limit, idempotency keys). External systems (Marzban, Stripe, BTCPay) are treated as untrusted edges — every interaction is logged, every write is reconciled.

---

## 2. Tech stack (fixed — do not swap without discussion)

| Layer            | Choice                                  |
|------------------|------------------------------------------|
| Language         | Go 1.22                                  |
| Datastore        | PostgreSQL 16                            |
| Cache / queue    | Redis 7                                  |
| HTTP             | stdlib `net/http`                        |
| Postgres driver  | `github.com/jackc/pgx/v5` (+ `pgxpool`)  |
| Redis driver     | `github.com/redis/go-redis/v9`           |
| Config           | `github.com/ilyakaznacheev/cleanenv`     |
| Logging          | `github.com/rs/zerolog`                  |
| Migrations       | `golang-migrate` (CLI, not a Go dep)     |
| Lint             | `golangci-lint`                          |
| VPN backend      | Marzban (`gozargah/marzban`, HTTP API)   |
| Payments         | Stripe + BTCPay                          |
| Frontend         | Telegram bot (single channel)            |

---

## 3. Repo layout

```
cmd/
  bot/      Telegram bot service entrypoint
  worker/   Background worker entrypoint (cron-like jobs, queues)
  admin/    Admin HTTP service entrypoint
internal/
  domain/      Shared value types and status enums (mirrors DB CHECK constraints)
  identity/    User lifecycle, Telegram ↔ internal-UUID mapping
  billing/     Subscriptions, plans, Stripe + BTCPay integrations
  promotions/  Promo codes, referrals, referral rewards
  transport/   Panel client (Marzban) + ProvisioningService (the only repo+transport seam)
  admin/       Operator HTTP edge: /admin/*, webhooks, /health, /metrics (Step 7)
  bot/         Telegram bot front-end (commands, menus, conversational flows)
  worker/      Background jobs (expiry sweeps, node health checks, reward materialisation)
  metrics/     Prometheus collectors + SubscriptionGaugeRefresher (Step 7)
  store/       Persistence layer: pgxpool, redis.Client, transactional helpers
pkg/
  config/      cleanenv-backed config loader (MustLoad, fails fast)
  logger/      zerolog wrapper (JSON in prod, console in dev)
migrations/    golang-migrate SQL pairs
deploy/        docker-compose for local stack (postgres, redis, marzban)
.github/workflows/  CI (vet, golangci-lint, race tests)
```

**Boundaries to respect**:
- `internal/*` is the project; `pkg/*` is reusable infrastructure with no project-specific knowledge.
- Domain packages (`identity`, `billing`, `promotions`) must not import each other directly. They coordinate through interfaces or through `transport`/`bot`/`worker`.
- Only `internal/store` touches pgx and go-redis. Everything else takes repository interfaces.
- `internal/domain` is the home for status enums and other types shared across multiple bounded contexts. Don't put logic here — types and constants only.

---

## 4. Domain model (initial schema — migration 001)

| Table              | Purpose                                                                                   |
|--------------------|-------------------------------------------------------------------------------------------|
| `users`            | Internal user record keyed by UUID, mapped to a Telegram ID. Soft-deletable.              |
| `subscriptions`    | One row per paid period. `status` ∈ active/expired/cancelled, `payment_provider` ∈ stripe/btcpay/promo. |
| `promo_codes`      | Unique code + discount type (`trial_days` or `credit_days`) + cap (`max_uses`, `expires_at`). May be user-generated (referral codes). |
| `referrals`        | Edge from referrer → referee, attached to the promo code that mediated it. `converted_at` = first paid subscription. |
| `referral_rewards` | Credit-day grants given to a referrer. `trigger_type` ∈ milestone/recurring.              |
| `vpn_nodes`        | A Marzban panel instance. Health is polled; `health_status` ∈ healthy/degraded/down.      |
| `vpn_accounts`     | A user's account on a specific node. Holds the Marzban username and subscription URL.     |

All status enums are also defined as Go constants in `internal/domain/status.go`. **The DB CHECK constraints and the Go constants must move together** — change one, change the other in the same PR. All timestamps are `TIMESTAMPTZ`. UUIDs come from `uuid_generate_v4()`.

Index inventory (already in migration 001): `users.telegram_id`, `subscriptions.user_id`, `subscriptions.status`, `promo_codes.code`, `referrals.referrer_user_id`, `referrals.referee_user_id`, `referral_rewards.user_id`, `vpn_accounts.user_id`.

---

## 5. Coding conventions (enforced)

1. **Every file has a package comment.** No exceptions.
2. **No magic strings for enum-like values.** Use the typed constants in `internal/domain`.
3. **Config fails fast.** `config.MustLoad()` panics on missing required env vars — never log-and-continue.
4. **All SQL is parameterised.** No `fmt.Sprintf` into queries. Ever.
5. **Migrations are idempotent.** `CREATE … IF NOT EXISTS`, `DROP … IF EXISTS`. Re-running a migration must be a no-op.
6. **Wrap errors with `fmt.Errorf("layer: action: %w", err)`.** The "layer" prefix names the package (e.g. `store: ping postgres`).
7. **Domain packages depend on the store via interfaces, not concrete types.** Concrete pgx code lives only in `internal/store`.
8. **No comments that restate code.** Comments explain *why* — invariants, surprises, links to specs. Identifier names carry the *what*.

Anti-patterns to avoid in this codebase:
- Reaching into another bounded context's tables directly. Use the owning package's API.
- Storing money as `float`. When prices land, use minor units (`int64` cents/sats) or `pgtype.Numeric`.
- Treating Marzban/Stripe/BTCPay calls as infallible. Every external call needs a timeout and a retry/idempotency story.

---

## 6. Local development

```bash
cp .env.example .env       # fill in TELEGRAM_BOT_TOKEN, Stripe keys, BTCPay creds
make dev                   # postgres + redis + marzban via docker compose
make migrate-up            # apply migrations against $DATABASE_URL
make build                 # build cmd/bot, cmd/worker, cmd/admin into ./bin
make test                  # go test ./... (race detector on in CI)
make lint                  # golangci-lint
make stop                  # tear the local stack down
```

Required tools on the developer's machine:
- Go 1.22+
- Docker + Docker Compose v2 (`docker compose`, not `docker-compose`)
- [`golang-migrate`](https://github.com/golang-migrate/migrate) CLI (`brew install golang-migrate`)
- `golangci-lint` (`brew install golangci-lint`)

Service ports on `localhost`: Postgres 5432, Redis 6379, Marzban 8000.

`.env` is git-ignored. `.env.example` is the source of truth for which variables exist.

---

## 7. Configuration contract

`pkg/config/config.go` is the single source of truth for environment variables. The top-level struct has these sections:

- `Server` — `SERVER_HOST`, `SERVER_PORT`
- `Database` — `DATABASE_URL` (required), `DATABASE_MAX_CONNS`, `DATABASE_IDLE_CONNS`, `DATABASE_MAX_LIFETIME`
- `Redis` — `REDIS_ADDR` (required), `REDIS_PASSWORD`, `REDIS_DB`
- `Telegram` — `TELEGRAM_BOT_TOKEN` (required)
- `Marzban` — `MARZBAN_BASE_URL`, `MARZBAN_USERNAME`, `MARZBAN_PASSWORD` (all required; OAuth2 password flow — client exchanges these for a JWT per node)
- `Stripe` — `STRIPE_SECRET_KEY`, `STRIPE_WEBHOOK_SECRET` (both required)
- `BTCPay` — `BTCPAY_URL`, `BTCPAY_API_KEY`, `BTCPAY_STORE_ID` (all required)

Plus `APP_ENV` (defaults to `development`; set to `production` to switch zerolog to JSON output).

When you add a new env var: update the struct, update `.env.example`, and add the variable to the `docker-compose.yml` `env_file` block if a containerised service needs it.

---

## 8. Where we are / where we're going

**Step 1 — DONE.** Scaffold + infrastructure foundation. Three buildable binaries with graceful shutdown skeletons, full schema migration, docker-compose stack, CI pipeline, typed domain constants.

**Step 2 — DONE.** Domain models and repository layer.
- `internal/domain/models.go` — 7 structs aligned to schema (with `db` tags for pgx scan), plus `Subscription.IsActive()` and `PromoCode.IsUsable()` helpers.
- `internal/domain/errors.go` — 7 sentinel errors (`ErrNotFound`, `ErrAlreadyExists`, `ErrPromoExpired`, `ErrPromoExhausted`, `ErrPromoInvalid`, `ErrVersionConflict`, `ErrNoActiveNode`).
- `internal/domain/repository.go` — 7 repository interfaces; concrete types live only in `internal/store`.
- `internal/store/*_repo.go` — 7 pgx-backed implementations, all using `pgx.RowToAddrOfStructByName` with `db` tags, unique-violation translation, parameterised SQL.
- `internal/store/cache.go` — `UserCache` (Redis look-aside, never authoritative; 5-minute default TTL).
- `internal/domain/mocks/*` — 7 hand-written test doubles with `<Method>Fn` function fields and compile-time interface assertions.
- `migrations/002_add_subscription_version.sql` — adds `version INT NOT NULL DEFAULT 0` for the optimistic lock.
- Integration tests via testcontainers-go (`internal/store/*_test.go`) — every repo exercised against a real Postgres 16-alpine container; tests skip cleanly if Docker is absent. Three critical tests cover create/get, the optimistic-lock race (concurrent UpdateStatus → exactly one success + one `ErrVersionConflict`), and atomic promo-code redemption exhaustion.

**Key invariants introduced in Step 2 — preserve these going forward:**
- `Subscription.UpdateStatus` is the *only* way to mutate subscription state; it requires the expected `version` and returns `ErrVersionConflict` on mismatch. Don't add a status setter that bypasses it.
- `PromoCodeRepository.AtomicIncrement` validates `max_uses` and `expires_at` inside the same UPDATE — callers must not pre-check and then increment; that reintroduces a redemption race.
- The `UserCache` is look-aside and lossy. Repositories are the source of truth; writers must call `InvalidateUser` after any user mutation.
- Domain status enums and DB CHECK constraints move together. Adding a new `SubscriptionStatus` value requires a migration that widens the CHECK.
- Nullable text columns (`users.username`, `subscriptions.payment_ref`) are projected via `COALESCE(..., '')` in SELECTs so the Go `string` scan targets never receive NULL. New nullable text columns should follow the same pattern.

**Step 3 — DONE.** Marzban Anti-Corruption Layer.
- `internal/domain/transport.go` — `TransportClient` interface + `CreateUserRequest` value type. **The interface lives in the domain on purpose**: domain depends on it, `internal/transport` implements it. Domain stays panel-agnostic — the word "Marzban" doesn't appear in `internal/domain/` at all.
- `internal/transport/marzban_types.go` — unexported request/response structs that mirror Marzban's JSON shapes (`marzbanUserCreateRequest`, `marzbanUserUpdateRequest`, `marzbanUserResponse`, `marzbanTokenResponse`, `marzbanCoreResponse`, `marzbanErrorResponse`). Plus `defaultCreateBody()` builder that hard-codes the VLESS Reality wiring; rename the inbound name there if the operator's Marzban panel uses a different tag.
- `internal/transport/marzban_client.go` — `MarzbanClient` with per-node `tokenCache map[string]string` guarded by `sync.RWMutex`. Constructor signature is `NewMarzbanClient(cfg config.MarzbanConfig, logger zerolog.Logger) domain.TransportClient`. The `do()` helper has signature `do(ctx, nodeURL, method, path string, body any, target any) error` and implements the 401-retry-once contract.
- `internal/domain/mocks/transport_client.go` — strict mock (panics on un-set `Fn`), compile-time interface assertion. Different policy than the repo mocks deliberately — see "Step 3 — Key design notes" below.
- `internal/transport/marzban_client_test.go` — 12 tests covering the spec's 5 required cases plus extras (success, single-401 retry, double-401 fail, ping up/down/engine-not-started, delete 404 → `ErrNotFound`, zero-time → `expire: 0`, future time → unix, traffic counters, enable/disable status, per-node token isolation).
- `pkg/config/config.go` — `MarzbanConfig.Token` removed; `MarzbanConfig.Username` + `MarzbanConfig.Password` added (OAuth2 password flow). `.env.example` updated accordingly.

**Step 3 — Key design notes (preserve these going forward):**
- **The 401-retry budget is exactly 1.** `do()` calls `authenticate()` once proactively when the cache misses, executes the request, and if it returns 401 re-authenticates + retries exactly once. A second 401 falls through to `decodeResponse` as `"unauthorized after retry"`. Don't add backoff or wider retry loops here — the health checker decides node fate, not the client.
- **Request body is marshalled to bytes once, reused across attempts.** Forgetting this means the retry reads from a drained `io.Reader` and sends an empty body. The `payload []byte` variable in `do()` is the contract — keep it that way.
- **Per-node token cache, not per-client.** Different `VPNNode` rows = different Marzban panels = different tokens. Credentials (username/password) are shared across the panel cluster, but JWTs aren't. Keying the map by `nodeURL` is what makes a single `*MarzbanClient` instance correct for a fleet.
- **Pointer trick for nullable update fields.** `marzbanUserUpdateRequest.Expire` is `*int64` (not `int64`) with `omitempty` so that nil → "leave alone" and pointer-to-0 → "set unlimited". Value-typed `int64` with `omitempty` would silently drop a meaningful zero.
- **Ping does NOT map non-2xx to `ErrNotFound`.** `ErrNotFound` is for missing entities (users, nodes by id). A 500 from `/api/core` is a "node is unhealthy" signal; the worker's health checker is responsible for translating that to `HealthStatusDown` and writing it via `VPNNodeRepository.UpdateHealth`.
- **The TransportClient mock is strict (panic-on-nil).** Unlike the Step 2 repo mocks, an un-set `Fn` panics with a descriptive message naming the method. Outbound side-effects on Marzban are too consequential to silently no-op.
- **Tests use an in-process `http.RoundTripper`, not `httptest.NewServer`.** Tests dispatch into a `*http.ServeMux` via a `roundTripperFunc` swapped into the client's `httpClient.Transport`. No TCP, deterministic timing, runs even in sandboxes that forbid localhost networking. The trade-off: we don't exercise the actual HTTP transport layer (timeouts, connection pooling) — but that's `net/http`'s problem, not ours.

**Step 4 — DONE.** Application service layer.
- `internal/domain/transactor.go` — `Transactor` port (`WithTx(ctx, fn)`). Lives in domain so business code never imports pgx.
- `internal/store/transactor.go` — `PgxTransactor` + `ContextWithTx` / `TxFromContext` plumbing. Every repo now has a tiny `q(ctx) querier` helper: if a tx is on the context use it, otherwise the pool. The `querier` interface is the structural glue both `*pgxpool.Pool` and `pgx.Tx` already satisfy (`Query` / `QueryRow` / `Exec`).
- Two new repository methods added in this step — not refactors of existing signatures:
  - `SubscriptionRepository.ExtendEndsAt(ctx, id, newEndsAt, version)` — mirrors `UpdateStatus`'s optimistic-lock contract, used for renewal-on-payment.
  - `ReferralRepository.ListReferrers(ctx)` — distinct referrers with converted referrals, drives the monthly recurring drip.
- `internal/identity/service.go` — `UserService` with `RegisterOrGet` (tx-wrapped user+referral create) and cache-aside `GetByTelegramID`. Cache writes happen AFTER the tx commits (Redis is a side-channel; coupling it to the tx would hold DB locks across network I/O and can't be rolled back anyway).
- `internal/promotions/service.go` — `PromoService` with `RedeemCode` (GetByCode → IsUsable pre-check for error specificity → `AtomicIncrement` for the race-safe claim) and idempotent `GenerateUserCode` (deterministic code from `(UUID-prefix, sanitised-username-uppercase)`, recover via `GetByCode` on `ErrAlreadyExists`).
- `internal/promotions/referral_service.go` — `ReferralService` with delta-based `ProcessMilestone` (idempotent: diffs `MilestoneRules`'s cumulative target against `SumGrantedDaysByUserID`) and `ProcessRecurring` (fan-out over `ListReferrers`).
- `internal/transport/provisioning.go` — `ProvisioningService`. THE single bridge between `TransportClient` and the store layer. Partial-success on `ProvisionUser` (one bad node doesn't deny service), best-effort on `DeprovisionUser`/`ExtendUser` (DB-side state stays authoritative).
- `internal/billing/plans.go` — plan ID constants (`Plan1Month`/`3`/`6`/`12`) + `PlanDuration(planID)`. Adding a plan = one const + one map row.
- `internal/billing/service.go` — `SubscriptionService` with `CreateFromPromo`, `CreateFromPayment` (extends active sub via `ExtendEndsAt` under optimistic-lock retry, otherwise creates fresh; marks pending referral converted + fires milestone), `Expire`, `GetActive`. The milestone trigger is held as a `MilestoneProcessor` interface, not a concrete `*promotions.ReferralService` — that breaks an otherwise circular `billing ↔ promotions` import.
- `internal/promotions/milestones.go` — `MilestoneRules` table + `RecurringMonthlyDaysPerReferral` constant. No magic numbers anywhere in service code.
- `internal/domain/mocks/transactor.go` — `Transactor` mock with a passthrough default (`WithTxFn` nil → run `fn(ctx)` directly). Service tests can ignore the transactor entirely until they want to assert on rollback semantics.
- Tests use `github.com/alicebob/miniredis/v2` (new test-only dep) where a real `*store.UserCache` is needed. No testcontainers, no Docker — pure unit tests, fast.
- `cmd/bot/main.go` + `cmd/worker/main.go` — manual DI of the full service graph; worker uses `nil` for `MilestoneProcessor` because it doesn't process payments.
- `pkg/logger/logger.go` — gained `Zerolog()` accessor so service constructors (which take raw `zerolog.Logger`, matching `marzban_client`'s pattern) can be wired from the `*logger.Logger` wrapper used in cmd.

**Step 4 — Key design notes (preserve these going forward):**
- **The transactor is "tx in context", not a passed-around handle.** `Transactor.WithTx(ctx, fn)` stashes the `pgx.Tx` on the ctx via `ContextWithTx`; repos check `TxFromContext(ctx)` and route through the tx if one is present. fn MUST use the ctx it receives — passing a sibling ctx silently runs the queries outside the transaction.
- **Repo signatures did not change** when the transactor landed. Every repo grew exactly one helper (`q(ctx) querier`) and a body-level `r.pool.X` → `r.q(ctx).X` substitution. New code should keep this discipline: never branch on tx-vs-pool at the call site, always go through `q(ctx)`.
- **ProvisioningService is the only type with both `domain.VPNNodeRepository` and `domain.TransportClient`.** No other service should combine these two — that's how we keep the transport blast radius local. If a flow needs both, route it through `ProvisioningService`.
- **`billing.SubscriptionService.CreateFromPayment` fires `MilestoneProcessor` ONLY on the conversion flip** (`ref.ConvertedAt == nil` → just marked). The promo path (`CreateFromPromo`) deliberately does NOT trigger the referral milestone — promo trials are not "paid" for the program. If we later want trial subs to count, change the rule here, not in `ReferralService`.
- **Optimistic-lock retry budget is exactly 3 (`maxOptimisticRetries` in billing).** Sized for the realistic worst case of two concurrent writers; raising it would mask pathological contention rather than fix it. There is a sanity test (`TestRetryBudgetIsAtLeastThree`) that fails loudly if someone drops it.
- **`ProcessMilestone` is delta-based and idempotent by construction.** It diffs `highestUnlockedDays(converted)` against `SumGrantedDaysByUserID` — re-running with no new conversions inserts nothing. New tiers go in `MilestoneRules` (sorted by `Count` ascending); no service code changes.
- **`PromoService.GenerateUserCode` is idempotent via create-then-recover** (Create → on `ErrAlreadyExists` → `GetByCode`). Avoids the SELECT-then-INSERT race a "check first" approach would carry, AND keeps `PromoCodeRepository` minimal (no `GetByCreatedByUserID` needed). New idempotent-create flows should adopt the same pattern.
- **Plan ID constants live in `internal/billing/plans.go`** (`Plan1Month`/`3`/`6`/`12`). Don't inline plan strings in service code. `PlanDuration` errors on unknown IDs — that's the validation seam at the payment-intake boundary.
- **Services accept `zerolog.Logger` directly, not `*logger.Logger`.** Matches `marzban_client`'s pattern. The cmd layer pulls the underlying zerolog via `log.Zerolog()` once at startup.

**Step 5 — DONE.** Telegram bot (`gopkg.in/telebot.v3`).
- `internal/bot/state.go` — `StateStore` over `*redis.Client`. Keys are `bot:state:{chatID}` with a **10-minute TTL**; `Get` returns `&ConversationState{Key: StateIdle}` on a miss (handlers never see `ErrNotFound` from this layer); `Reset` is idempotent. FSM keys: `idle`, `awaiting_promo_code`, `awaiting_plan_select`, `awaiting_pay_method`.
- `internal/bot/middleware.go` — three middlewares:
  - **`RecoverPanic`** wraps everything, logs `debug.Stack()` at Error level, sends `PanicMessage`, returns nil. Never re-panics.
  - **`RateLimit`** keys on `bot:rl:{chatID}`, `INCR`+`EXPIRE` (only on first hit), default 20/minute. **Fail-open on Redis errors** — rate limiting is not a security boundary; a Redis outage shouldn't take the bot down.
  - **`AutoRegister`** resolves Telegram sender → `*domain.User` and stashes it on `c.Set("user", user)`. Channel posts (`c.Sender() == nil`) pass through unchanged.
- `internal/bot/handlers.go` — one method per route + `HandleMenuCallback` / `HandlePlanCallback` / `HandlePayMethodCallback` dispatchers; `handlePromoCodeInput` ALWAYS resets state in a `defer` so a bad code can't pin a user in `StateAwaitingPromoCode`.
- `internal/bot/keyboards.go` — every `*telebot.ReplyMarkup` constructor; handlers never build markup inline. The plan keyboard reads `billing.PlanPriceCents` for labels so adding a plan stays a one-file edit in `billing/plans.go`.
- `internal/bot/messages.go` — every user-facing string; handler files contain ZERO string literals. HTML parse mode is project-wide; user-supplied substrings are HTML-escaped via the local `escapeHTML` helper (the formatters in this file only consume internal data and therefore don't escape).
- `internal/bot/bot.go` — telebot setup. Global middleware via `b.Use(RecoverPanic, RateLimit)`; per-route `AutoRegister` is applied to every handler EXCEPT `/start` (see referral note below). Callback routing uses three dispatchers keyed on `"\f<unique>"` (one per `unique` prefix: `menu`, `plan`, `pay`).
- `internal/billing/plans.go` — added `PlanPriceCents` (int64 cents) + `FormatUSD`. Money stays int64 cents project-wide; `PlanPriceCents` is the catalogue.
- `internal/promotions/referral_service.go` — added `GetStats(ctx, userID) (refs int, days int, err error)` for the bot's `/referral` screen.
- `pkg/config/config.go` — `TelegramConfig` gained `UseWebhook` / `WebhookURL` / `WebhookPort` (default 8443). `MustLoad` panics on boot when `UseWebhook=true && WebhookURL==""` — fail-fast, not at the first incoming update.
- `.env.example` + `deploy/docker-compose.yml` — three new env vars documented; compose stanza adds an explanatory comment for the (still host-run) bot binary.
- `cmd/bot/main.go` — replaced the placeholder `<-ctx.Done()` with the wiring: build `StateStore`, build `Handlers`, build `Bot`, `go botSvc.Start()`, wait for signal, `botSvc.Stop()`.

**Step 5 — Key design notes (preserve these going forward):**
- **`/start` does NOT carry `AutoRegister`.** telebot v3's `b.Handle(endpoint, h, m...)` only APPENDS middleware to the global `b.Use(...)` chain — there is no opt-out. So instead of registering `AutoRegister` globally, it's attached as a per-route middleware on every handler except `/start`. `/start` owns its own `userSvc.RegisterOrGet` so it can bind the referral code on first contact. If you ever add a new route, remember to pass `autoReg` to `b.Handle` for it — forgetting will leave handlers nil-derefing on `c.Get("user")`.
- **Middleware chain order: `RecoverPanic → RateLimit → AutoRegister`.** Panic recovery wraps everything so a downstream middleware crash still surfaces as a polite apology, not a goroutine exit. RateLimit precedes AutoRegister so a flooder cannot exhaust the user-creation path (which writes to Postgres + Redis); INCR+EXPIRE is bounded, RegisterOrGet is not.
- **Telebot v3 middleware aborts by returning `nil` WITHOUT calling `next(c)`.** There is no `StopReplyingTo` or similar helper — the v2 API the original Step 5 draft referenced no longer exists.
- **Telebot callback routing uses `"\f<unique>"` endpoints.** `m.Data(text, unique, data...)` produces a `Btn` whose `Unique` is what telebot dispatches on; the per-button `Data` is read off `c.Callback().Data`. One handler per `unique` prefix scales to N buttons without N handler registrations — the bot uses three (`menu`, `plan`, `pay`).
- **State is reset in a `defer`** at the top of `handlePromoCodeInput`. Putting it on the happy path only would strand a user in `StateAwaitingPromoCode` after an invalid code, blocking every command until the 10-minute TTL.
- **Webhook vs polling is config-driven.** `TELEGRAM_USE_WEBHOOK=false` → `telebot.LongPoller{Timeout: 10s}`. `=true` → `telebot.Webhook{Listen: ":<port>", Endpoint: &WebhookEndpoint{PublicURL: cfg.WebhookURL}}`. `MustLoad` refuses `UseWebhook=true && WebhookURL==""` — fail at boot, not at the first update.
- **`PaymentLinkPlaceholder` is an intentional Step 6 stub.** The message text includes the literal phrase `"Step 6 stub: payment integration coming soon"` so neither users nor operators mistake it for a real payment link. `TestPaymentLinkPlaceholder_AnnouncesStub` pins that marker — removing it without removing the stub will fail tests. The real payment URL replaces this in Step 6.
- **Money is int64 cents, full stop.** `PlanPriceCents` is the catalogue, `FormatUSD` is the renderer, and the plan keyboard reads `PlanPriceCents` directly so labels never drift from the source of truth. No `float64` for prices anywhere.
- **The `fakeContext` test double embeds `telebot.Context` as a nil field.** Any method we haven't overridden nil-panics with the method name in the stack — same loud-failure policy as `TransportClientMock`. Tests that need `c.Bot().Me.Username` build a real `*telebot.Bot` via `telebot.NewBot(Settings{Offline: true})` and set `Me` manually; no network, no token, no Telegram API.

**Step 6 — DONE.** Payments + workers.
- `internal/billing/stripe_service.go` — Stripe Checkout session creation + `checkout.session.completed` webhook ingestion. Uses `github.com/stripe/stripe-go/v82`. `ExpiresAt` pinned to 30 minutes to match the bot copy and BTCPay's `expirationMinutes`.
- `internal/billing/btcpay_service.go` — BTCPay Greenfield-v1 invoice creation + `InvoiceSettled` webhook ingestion. No SDK — direct `net/http` against `/api/v1/stores/{storeId}/invoices`. BTCPay does NOT echo invoice metadata on the webhook payload, so the handler GETs the invoice by ID to retrieve `user_id` / `plan_id`. HMAC verification is constant-time via `hmac.Equal`; both sides lowercased before compare (versions vary on signature case).
- `internal/store/payment_event_repo.go` + `migrations/003_payment_events.{up,down}.sql` — `payment_events` table with `UNIQUE (provider, event_id)` constraint as the idempotency lock. Repository translates unique-violation → `domain.ErrAlreadyExists`.
- `internal/store/transactor.go` — `PgxTransactor.WithTx` gained a nested-call passthrough: if `TxFromContext(ctx)` returns a tx, fn runs against the existing tx; the outer caller owns commit/rollback. Without this, the Step 6 webhook idempotency contract is silently broken (inner `CreateFromPayment.WithTx` would start its own tx and commit independently of the outer `Record` tx).
- `internal/webhook/server.go` + `cmd/admin/main.go` — `net/http` webhook receiver behind `cmd/admin`. Routes: `POST /webhooks/stripe`, `POST /webhooks/btcpay`, `GET /health`. `ErrWebhookSignature` → 400; everything else → 500.
- `internal/worker/{expiry_checker,referral_cron,worker}.go` + `cmd/worker/main.go` — two ticker-loop workers with `done chan struct{}` shutdown and a mid-loop `select-default` for shutdown responsiveness. `jittered(base, spread)` randomises each tick.
- `internal/bot/{handlers,messages,keyboards}.go` — `HandlePayMethodCallback` now calls `StripeService.CreateCheckoutSession` / `BTCPayService.CreateInvoice` and renders a URL button via `m.URL` (NOT `m.Data` — `m.Data` routes through the callback dispatcher and never opens the browser). `PaymentLinkPlaceholder` and its `TestPaymentLinkPlaceholder_AnnouncesStub` guard are removed.
- `pkg/config/config.go` — new `AdminConfig{Port, BotUsername, BTCPayWebhookSecret}`. `TELEGRAM_BOT_USERNAME` is needed at config-load time for return URLs; admin doesn't connect to Telegram.
- `internal/billing/service.go` — added one-line `SubscriptionService.ListExpiring` pass-through so the expiry worker depends on the service (not the repo).

**Step 6 — Key design notes (preserve these going forward):**
- **Webhook idempotency is `Record → CreateFromPayment` inside a single `transactor.WithTx`.** The `UNIQUE (provider, event_id)` constraint on `payment_events` is the lock. Any other ordering — including the naive `IsProcessed → CreateFromPayment → Record` — has a window where two webhook deliveries both pass the check and both create subscriptions. `IsProcessed` on the repo exists for diagnostic lookups only; the hot path MUST use Record + ErrAlreadyExists.
- **The transactor's nested-WithTx passthrough is load-bearing.** `SubscriptionService.CreateFromPayment` wraps its own work in `WithTx`; the webhook handler also wraps its work in `WithTx`. Without the passthrough (which checks `TxFromContext` at the top of `WithTx`), nested calls would start independent transactions and the idempotency invariant would break silently. Adding savepoints would be the gold-plated answer; the passthrough is sufficient because Step 4's contract is "outer caller owns the tx".
- **Workers belong in `cmd/worker`, NOT as goroutines in `cmd/bot`.** The bot crashing must not stop scheduled jobs. Ticker loops use `done chan struct{}` shutdown (not `context.WithCancel`); a mid-loop `select { case <-done: return; default: }` between items keeps shutdown responsive on long work lists. Jitter (±5min on the hourly expiry sweep, ±30min on the daily referral cron) defends against thundering-herd alignment.
- **No BTCPay Go SDK.** The official one is not production-ready. `net/http` directly with a 10-second-timeout client (same pattern as `MarzbanClient`) is sufficient. The `Authorization: token <apiKey>` scheme is API-key-specific — `Bearer` will return 401.
- **BTCPay webhook payload does NOT echo invoice metadata.** It carries only `{type, invoiceId}`. The handler GETs the invoice by ID via the same `httpClient` to retrieve `user_id` / `plan_id`. Don't try to read metadata off the webhook body — it isn't there.
- **`cmd/admin` route split: public `/webhooks/*` + `/health` today; future `/admin/*` routes will gate on auth middleware.** Webhooks authenticate via payload signature, not transport-level auth — don't accidentally add an unauthenticated `/admin/*` route by following the existing handler pattern.
- **Stripe checkout `ExpiresAt = 30 min` must stay in sync with three things:** `PaymentLinkMessage`'s "⏱️ The link expires in 30 minutes" copy, BTCPay's `checkout.expirationMinutes = 30`, and the `stripeCheckoutExpiryMins` constant. Drift between any of these and the bot lies to the user about how long the link works.
- **Money is int64 cents project-wide — reinforced.** `PlanPriceCents` is the catalogue, `FormatUSD` is the renderer, and BTCPay's HTTP body uses a decimal string built from integer division (`fmt.Sprintf("%d.%02d", cents/100, cents%100)`). That fmt.Sprintf is the ONLY conversion site — no floats anywhere else in the money path.
- **Two-source-of-truth bot username drift.** `TELEGRAM_BOT_USERNAME` (env, read by `cmd/admin` for return URLs) and `c.Bot().Me.Username` (live, read by `cmd/bot` for referral share URLs) are independent. Rename the bot in BotFather without updating the env var and Stripe/BTCPay redirects point at the stale username while referral share URLs keep working. Operators must keep these in sync.
- **HMAC verification is constant-time.** Stripe uses the SDK's `webhook.ConstructEvent`; BTCPay uses `hmac.Equal`. `==` on signatures leaks timing. Both BTCPay sides are lowercased before compare because `hex.EncodeToString` returns lowercase and some BTCPay versions ship mixed-case signature headers.
- **`io.LimitReader(r.Body, 65536)` on every webhook route.** Prevents memory exhaustion if a hostile or buggy client opens a connection and streams indefinitely. `LimitReader` silently truncates rather than rejecting — the load-bearing rejection is the signature verification failing on truncated bytes (which surfaces as `ErrWebhookSignature` → 400).
- **Never log raw webhook payloads.** Log event IDs, user IDs, plan IDs — never the body. May contain PII or partial card data (Stripe `customer_details`, etc).
- **Function-value seams over `stripe.SetBackend`.** `StripeService` holds `createSession` and `verifyEvent` as typed function values; tests inject stubs directly. Avoids Stripe's global SetBackend machinery and keeps the test surface narrow. Same idiom as Step 3's per-node token cache: the testable thing is the function call, not the package state.
- **Tests use `http.RoundTripper`, NOT `httptest.NewServer`.** The project-wide convention from Step 3 (`marzban_client_test.go`) extends to all client-side HTTP tests in this codebase: localhost binding hangs in some sandboxes. For server-side handler tests (the webhook server), `httptest.NewRecorder` + direct `ServeHTTP` is the equivalent — no listener, no port.
- **The `defer` state-reset pattern from Step 5 carries over to `HandlePayMethodCallback`.** Reset is at the top of the function, not on the happy path. Early errors mid-handler would otherwise pin the user in `StateAwaitingPayMethod` until the 10-minute TTL.

**Step 7 — DONE.** Admin HTTP API + observability.
- `internal/admin/` — fourth coordinating tier alongside `transport`/`bot`/`worker`. `AdminHandlers` (users, subscriptions, nodes, promo codes, stats), `RequireAPIKey` middleware (constant-time Bearer compare, panic on empty key), `requestLogger`, the unified router via Go 1.22 `http.ServeMux`, and the migrated Stripe + BTCPay webhook receivers.
- `internal/webhook/` — DELETED. The lifecycle wrap was thin; folded into `cmd/admin/main.go` and `internal/admin/router.go`. Shared helpers (`writeJSON`, `writeError`, `maxBodyBytes`, signature header constants) moved into `internal/admin/`.
- `internal/metrics/` — `Metrics` struct with scoped `prometheus.NewRegistry()`, `Handler()` (via `promhttp.HandlerFor`), and `SubscriptionGaugeRefresher` (its own 30s ticker, not piggybacking on `ExpiryChecker`).
- `internal/worker/health_checker.go` — third worker joining `ExpiryChecker` and `ReferralCron`. 60s ticker, no jitter, symmetric 3-tick flap-suppression for healthy↔down transitions. Goes through `provSvc.PingNode` (not `TransportClient` directly).
- `internal/transport/provisioning.go` — added `PingNode(ctx, marzbanURL) error`. This is the ONLY way for admin/worker code to reach `TransportClient.Ping`; it preserves the "ProvisioningService is the only type holding repo+transport" invariant.
- `internal/billing/service.go` — added `Grant(userID, days, reason)` and `Cancel(userID)`. `Grant` writes `PaymentRef = "admin:grant:"+reason` and does NOT fire the milestone callback (admin grants are not "paid"). `Cancel` is idempotent (nil on no active sub) so the user-delete flow doesn't need to special-case "never subscribed".
- Repository additions (interface + pgx impl + mock): `UserRepository.{ListWithActiveEnd, Count}` (single LEFT JOIN avoids N+1), `SubscriptionRepository.{List, CountByStatus, CountExpiringBetween}`, `PromoCodeRepository.{List, DeleteIfUnused}`, `VPNNodeRepository.{Create, List, SetActive, DeleteIfInactive}`.
- New sentinel errors: `ErrPromoInUse`, `ErrNodeActive`, `ErrGrantInvalid`. New value type: `UserWithActiveEnd`.
- `pkg/config/config.go` — `AdminConfig.APIKey` (`ADMIN_API_KEY`, `env-required:"true"`); `.env.example` updated.
- Bot handler metrics: per-route `withMetrics(name, h, m)` wrap at the `b.Handle(...)` registration site in `internal/bot/bot.go`. NOT a fourth middleware — telebot's dispatcher resolves handler identity after the middleware chain (see Step 7 design notes).
- `deploy/docker-compose.yml` — added `prometheus` (2.51.0) and `grafana` (10.4.0); `deploy/prometheus.yml` ships the scrape config.

**Step 8A — DONE.** Transport-plane configuration. Caddy-fronted Marzban + X-Ray on Ubuntu 24.04. No new Go feature work; one Go constant aligned to the inbound tag the node config now ships with.
- `deploy/xray/xray_config.json.template` — VLESS over XHTTP inbound, listening on `127.0.0.1:10001` with `security: none`. Caddy terminates TLS in front; the inbound itself is plain HTTP.
- `deploy/marzban/marzban.env.template` — Uvicorn bound to loopback, `XRAY_SUBSCRIPTION_URL_PREFIX=https://${NODE_DOMAIN}` (without this, subscription links Marzban hands back are unreachable), `DASHBOARD_PATH=/${PANEL_PATH}` (panel hidden from default `/dashboard/`), `DOCS=false`.
- `deploy/caddy/Caddyfile.template` — three handlers: `/${SECRET_PATH}/*` reverse-proxies to X-Ray with `flush_interval -1` (XHTTP is streaming, buffering breaks it), `/${PANEL_PATH}/*` reverse-proxies to Marzban, default handler serves the fake site. Access log excludes the secret path. HTTP→HTTPS redirect.
- `deploy/fake-site/index.html` + `robots.txt` — plausible tech-consulting cover site (pure HTML + inline CSS, no JS, no external deps). `robots.txt` disallows indexing so the cover site never shows up in search.
- `deploy/scripts/provision_node.sh` — single-file cloud-init provisioner; idempotent; embeds Caddyfile / X-Ray config / Marzban env / fake-site as heredocs so no second-stage upload is needed. Installs Docker + Caddy from official repos, brings up Marzban via docker compose, hardens SSH.
- `docs/TRANSPORT_VERIFY.md` — 8-step verification runbook. Step 8 (actual VPN client connecting through the node) is the only real proof; steps 1–7 are necessary but not sufficient.
- `internal/transport/marzban_types.go` — `marzbanInboundVLESS` constant changed from `"VLESS TCP REALITY"` to `"VLESS_XHTTP_INBOUND"` to match the inbound tag the node ships with. Test pin in `marzban_client_test.go` updated.

**Step 7 — Key design notes (preserve these going forward):**
- **`internal/admin` is the fourth coordinating tier.** Domain packages (`identity`, `billing`, `promotions`) still don't import each other directly; the admin package composes services and repos to drive operator endpoints. If you find yourself adding a cross-domain import inside `internal/<domain>/`, the right answer is almost always to route through `internal/admin/`, `bot`, `worker`, or `transport`.
- **Unified router pattern.** `internal/webhook` is deleted; webhooks + admin + health + metrics all live behind one `http.ServeMux` in `internal/admin/router.go`. Auth split is route-pattern-driven (`/admin/*` requires `RequireAPIKey`; everything else is public, with webhooks self-authenticating via payload signature). Don't add an unauthenticated `/admin/*` route by mistake — every admin row in `NewRouter` goes through `adminMW`.
- **`ProvisioningService.PingNode` is the ONLY way to call `TransportClient.Ping` from outside the worker/provisioning code.** If you're tempted to inject `TransportClient` into `AdminHandlers` or a worker, add another wrapper method on `ProvisioningService` instead. This is what keeps the transport blast radius local.
- **Custom Prometheus registry, never the global default.** `prometheus.NewRegistry()` — NOT `prometheus.MustRegister` on the package-global default registry. The default global auto-registers Go runtime collectors (`go_goroutines`, `go_memstats_*`); those pollute test snapshots and make `TestMetrics_WebhookEventCounter` brittle. `TestMetrics_CustomRegistry_NoRuntimeCollectors` fails if anyone "fixes" this back to the default.
- **Bot handler metrics live at the registration site (`internal/bot/bot.go`), not in middleware.** Telebot's dispatcher resolves handler identity AFTER the middleware chain; instrumenting in middleware would lose the handler label. The `withMetrics(name, h, m)` helper is wrapped at every `b.Handle(...)` call site so the label is statically known.
- **`HealthChecker` symmetric 3-tick thresholds + in-memory counter caveat.** Three consecutive failures flip healthy→down; three consecutive successes flip down→healthy. The flap counters are per-process and reset on worker restart (acceptable — restart noise is far less common than steady state). The transition writes go through `VPNNodeRepository.UpdateHealth`; the live observation gauge (`NodeHealthStatus`) is updated EVERY tick regardless of threshold so dashboards reflect the latest probe, not just persisted state.
- **All panels in the Marzban fleet share `cfg.Marzban.Username/Password`.** `ProvisioningService.PingNode` will return success on a panel whose admin credentials differ from the cluster's — because the network path is up — and the first real `CreateUser` to that panel will then `401-after-retry`. Either operators keep credentials in sync, or a future step adds per-node credentials.
- **`ActiveSubscriptions` gauge refresh is a dedicated 30s ticker (`internal/metrics/refresher.go`), NOT coupled to `ExpiryChecker`'s hourly sweep.** Tying it to the expiry sweep gives a 60-minute staleness window — too long for a "right now" gauge. The refresher just calls `subRepo.CountByStatus(active)` and sets the gauge.
- **Predicate-in-UPDATE/DELETE pattern extended.** `PromoCodeRepository.DeleteIfUnused` and `VPNNodeRepository.DeleteIfInactive` follow the same pattern `AtomicIncrement` established in Step 2: the predicate is enforced inside the same SQL statement, so concurrent operations can't both win. Handler-side check-then-delete has a TOCTOU race — don't add that pattern back.
- **`SubscriptionService.Grant` exists for admin grants, separate from `CreateFromPromo`.** `PaymentRef = "admin:grant:" + reason`; `PlanID = "promo"`; `PaymentProvider = promo`. Does NOT fire the milestone callback (admin grants are not "paid" for the referral program — same rule as `CreateFromPromo`). Synthesising a fake `*PromoCode` to reuse `CreateFromPromo` would couple admin tooling to the promo-redemption shape and store a misleading `PaymentRef`.
- **`DELETE /admin/users/{id}` cancels the active subscription before soft-deleting.** The `ActiveSubscriptions` gauge is status-based, not deleted-flag-based; without the explicit `subSvc.Cancel`, a deleted user would keep being counted until `ends_at` naturally passes. `Cancel` is idempotent so users with no active sub still get a clean 204.
- **Webhook outcome counter (`vpn_webhook_events_total`) is incremented INSIDE the billing service**, not at the HTTP layer. Only the service can distinguish "duplicate webhook" (ErrAlreadyExists from `PaymentEventRepository.Record`, swallowed and returned as nil) from "first delivery, processed cleanly". The HTTP layer only sees nil-or-error, so it can't produce the three-way `success|duplicate|error` split alone.
- **The increment is NOT in a defer.** A panic mid-`HandleWebhook` would leave the outcome undefined; a defer would record one bucket erroneously. Workers follow the same rule.
- **New node defaults: `IsActive=false, HealthStatus=Healthy`.** A successful `PingNode` before `Create` proves the URL is reachable; defaulting to inactive forces the operator to explicitly `PUT /admin/nodes/{id}/active` after they've confirmed the panel is otherwise sane. Avoids "Ping succeeded but the panel is misconfigured" from poisoning the active fleet.
- **`/metrics` is unauthenticated by design.** Prometheus in-cluster scrapers can't carry a Bearer token. Restrict at the network layer (compose network, firewall, k8s NetworkPolicy) — never at the application layer.

**Step 8A — Key design notes (preserve these going forward):**
- **Caddy terminates TLS; X-Ray runs with `security: none` on loopback.** The two TLS stacks are NOT interchangeable. The "Marzban + XHTTP standalone" examples in upstream docs use X-Ray's own TLS on `0.0.0.0:443` — that pattern fights Caddy. Our pattern is Caddy at 443 with Let's Encrypt; X-Ray plain HTTP on `127.0.0.1:10001`. Don't paste an upstream `security: tls` block in by accident.
- **`flush_interval -1` in the Caddy `reverse_proxy` block is non-negotiable.** XHTTP is a streaming transport — the client reads bytes as the server writes them. Without `flush_interval -1` Caddy buffers responses; the client blocks waiting for the first byte and the connection hangs. There is no error message; tests just time out.
- **`XRAY_SUBSCRIPTION_URL_PREFIX` must be set to the public Caddy domain.** Marzban embeds this prefix into every subscription URL it issues to users. If it defaults to the bind host (`127.0.0.1`), users get an unreachable link and every onboarding flow silently fails. Verification step 6 catches this — the returned `subscription_url` must start with `https://${NODE_DOMAIN}/`.
- **Panel is at `/${PANEL_PATH}/`, never `/dashboard/`.** The default `/dashboard/` path is trivially scannable and a strong fingerprint for "this is a Marzban node." `DASHBOARD_PATH=/${PANEL_PATH}` in the Marzban env, with `${PANEL_PATH}` a high-entropy slug, hides the panel behind a per-node secret. Caddy also routes only `/${PANEL_PATH}/*` to Marzban — any other panel path returns the fake site.
- **Inbound tag is the cross-tier contract.** `marzbanInboundVLESS` in `internal/transport/marzban_types.go` MUST match the `"tag"` field of the inbound in `deploy/xray/xray_config.json.template` (currently `VLESS_XHTTP_INBOUND`). A mismatch surfaces as `Inbound not found` on every user-create attempt — and not at startup, because the bot never enumerates the node's inbounds proactively.
- **`provision_node.sh` is the source of truth for what runs on the node.** The template files under `deploy/{xray,marzban,caddy,fake-site}/` are human-readable references that the script duplicates as heredocs for cloud-init standalone use. Keep them in sync — `provision_node.sh` is what Terraform will actually invoke; the template files are for code review and runbook reference.
- **Verification step 8 is the only real proof.** A green response from every API health endpoint plus a successful subscription URL fetch still doesn't prove traffic flows end-to-end. Only an actual client connecting through the tunnel and observing a node-IP egress (verification step 8 in `docs/TRANSPORT_VERIFY.md`) confirms the transport plane is operational. Always run step 8 before marking a node production-ready.

**Step 8B — IN PROGRESS.** Terraform IaC for the DigitalOcean transport plane. Code and runbook landed; the DONE flip waits on `TRANSPORT_VERIFY.md` step 8 passing against a prod-CA node.
- `deploy/terraform/` — root config at `environments/prod/` (versions.tf, variables.tf, main.tf, outputs.tf, terraform.tfvars.example, .gitignore) consuming the `modules/vpn_node/` module. The module owns the SSH key, Droplet (Ubuntu 24.04, `s-1vcpu-1gb` default), firewall (22 + 8000 → admin_ip only; 80 + 443 → world), DNS A record on the root domain, and uptime check + alert. `user_data` is rendered from `deploy/scripts/provision_node.sh` via `templatefile()`.
- `deploy/scripts/provision_node.sh` — sixth templatefile placeholder `CADDY_ACME_STAGING` added. Renders an `acme_ca https://acme-staging-v02.api.letsencrypt.org/directory` global block before the site block when true; appends to (not overwrites) the Caddyfile so the existing `${NODE_DOMAIN} { ... }` site + `http://${NODE_DOMAIN}` redirect block stay intact.
- `Makefile` — `tf-init`, `tf-plan`, `tf-apply`, `tf-replace-node`, `node-logs`, `verify-transport`. No `tf-destroy` recipe by design. All tf-* targets inherit `AWS_ACCESS_KEY_ID` / `AWS_SECRET_ACCESS_KEY` from the shell — never passed as make vars (would leak to `ps`).
- `docs/DEPLOY.md` — canonical two-phase runbook (staging CA → prod CA), Day-2 ops (Marzban admin-pass rotation, adding/pruning nodes), and a Common-failures table.
- `docs/prompts/step-8b.md` — fixed the prep-thread seed in place: backend now uses the post-1.6 `endpoints = { s3 = … }` + `use_path_style = true` schema; dead `spaces_*_key` variables removed; `node_domain` validation lives directly on the variable (Terraform 1.9+ feature) instead of behind a workaround toggle; Makefile creds inconsistency fixed; `verify-transport` step 3 strictly accepts 200|400; uptime alert config corrected (see KDN below).

**Step 8B — Key design notes (preserve these going forward):**
- **`caddy_acme_staging = true` is the DEFAULT.** Let's Encrypt's prod CA limits 5 certs / registered domain / week. Three failed `tf-replace-node` cycles during iteration can exhaust it. Staging issues unlimited untrusted certs that still prove the ACME wiring works. Flip to false ONLY after a green staging run.
- **`user_data` is one-shot.** Cloud-init runs `provision_node.sh` exactly once on first Droplet boot. Changing `user_data` on an existing Droplet does NOT re-run it. To pick up a script or template change, replace the Droplet — `make tf-replace-node`, which wraps `terraform apply -replace='module.vpn_node.digitalocean_droplet.node'`. (`terraform taint` was deprecated in 1.4; don't bring it back.)
- **`provision_node.sh` is rendered by `templatefile()` — no `${VAR:?}` guards.** Terraform's expression parser treats `:?` as invalid syntax. The prep PR (`chore/step-8b-prep`) removed these; reintroducing one breaks every `terraform plan`. A missing variable surfaces at plan time anyway because the script header lists all six placeholders.
- **The Caddyfile is built in two writes**, not one: a conditional `cat > Caddyfile <<'STAGING_BLOCK'` for the LE-staging global block, then a `cat >> Caddyfile <<EOF` for the site + redirect blocks. Order matters — Caddy requires global config before site blocks. Don't merge them into one heredoc.
- **`node_domain` carries a `validation` block with cross-variable reference to `root_domain`** — that's the only reason `versions.tf` pins `required_version = ">= 1.9"`. The check guards the `locals.subdomain = replace(node_domain, ".${root_domain}", "")` trick from silently producing the wrong DNS record name.
- **DO Spaces backend bucket must be created manually before `tf-init`.** Terraform's s3 backend cannot bootstrap itself. The bucket name (`vpn-tf-state`) and region (`fra1`) are pinned in `versions.tf`.
- **`use_path_style = true` and `endpoints = { s3 = … }`, NOT the pre-1.6 names.** Terraform 1.6 rewrote the s3 backend to match the v5 AWS provider. The old `endpoint`/`force_path_style` are gone. The pinned `required_version >= 1.9` guarantees the new names; a comment in `versions.tf` flags this so a well-meaning copy-paste from an old blog doesn't regress the config.
- **`AWS_ACCESS_KEY_ID` / `AWS_SECRET_ACCESS_KEY` come from the shell, not from tfvars.** They authenticate the s3 backend (DO Spaces). The Makefile recipes inherit them via env — they are NOT declared as Terraform variables (which would imply they flow through HCL) and NOT passed as make vars (would leak to `ps`).
- **DNS propagation is the largest wait in the deploy.** Caddy's ACME challenge fails silently in `/var/log/vpn-provision.log` if the A record hasn't propagated yet; the only visible symptom is a non-200 from `/` later. The runbook polls `dig @8.8.8.8` against the expected IP (not just "any answer") so Phase 2's IP change is caught — a resolver caching the pre-replace IP would let verify-transport succeed against a destroyed Droplet.
- **`digitalocean_uptime_alert` for `type = "down"` requires `threshold = 0, comparison = "greater_than"`.** `threshold = 1, comparison = "less_than"` looks intuitive but NEVER fires with a single-region check (regions-down=1 is not < 1). The provider docs only example a `latency` alert, so this trap is easy to inherit from copy-paste.
- **`tf-destroy` is not a Makefile recipe.** Destroying prod must be intentional — `cd deploy/terraform/environments/prod && terraform destroy -var-file=terraform.tfvars` directly when you actually mean it.
- **`verify-transport` step 3 must FAIL on 404.** `docs/TRANSPORT_VERIFY.md` §3 classifies 404 from `/${SECRET_PATH}/` as a Caddy routing failure; accepting it as "not 502/504" would hide a real misconfiguration. The strict check is 200 or 400, nothing else.
- **Secret paths (`secret_path`, `panel_path`) are recoverable from Terraform state only by decrypting it.** Generate via `uuidgen | tr -d '-' | head -c 32` and store both in a password manager *at generation time*. Treating state as the backup means losing local files is fine; losing the manager entry isn't.
- **Marzban admin password rotation is post-deploy via the panel, not via tfvars.** Editing `marzban_pass` in tfvars triggers a Droplet replace (the value is templated into `user_data`), which destroys the panel database. Day-2 ops: rotate in panel UI, update bot/admin/worker env (`MARZBAN_PASSWORD`), restart — the per-node JWT cache in `internal/transport/marzban_client.go` invalidates on the next 401.

**Not yet built** (likely the order of upcoming steps):
1. Per-node Marzban credentials — today the entire fleet shares one username/password.
2. Operator UI (web) on top of the admin API.
3. Distributed tracing (OpenTelemetry, exported alongside metrics).

When picking up a new task, read this file plus the relevant `internal/<bounded-context>/doc.go`, then look at the latest migration to understand the current schema state.

---

## 9. Gotchas already known

- **`go mod tidy` will strip pgx and go-redis** if nothing in `internal/store` imports them. The scaffold already wires `NewPostgresPool` and `NewRedisClient` to keep them alive — don't delete those without replacing them.
- **Marzban's API token expires.** Handled by `internal/transport/marzban_client.go` via the 401-retry-once pattern (re-authenticate on first 401, retry the original request once). Don't add proactive token refresh or wider retry loops without a strong reason — this codebase deliberately prefers the simpler lazy refresh.
- **Telegram bot tokens are bearer credentials.** Never log them, even at debug level. zerolog redaction is the responsibility of the caller — there is no automatic scrubbing.
- **Stripe and BTCPay webhooks must be idempotent.** Use the event ID as a dedup key in Redis or in a `webhook_events` table when that lands.
- **`docker compose down` keeps the named volumes.** Use `docker compose down -v` only when you actually want to wipe Postgres/Redis/Marzban state — and never in shared environments.
- **Integration tests need Docker.** `internal/store` tests use testcontainers-go and spin up a real Postgres 16-alpine container. They skip with a clear message if Docker isn't reachable, so `go test ./...` succeeds locally even without Docker — but full coverage only runs when Docker is present (which is the case on CI's `ubuntu-latest` runners).
- **The `db` struct tags on domain models are load-bearing.** `pgx.RowToAddrOfStructByName` reads them. If you rename a tag, you must update the corresponding `SELECT` column alias too (e.g., `COALESCE(payment_ref, '') AS payment_ref`).
- **`MarzbanClient.httpClient` is the test seam.** Tests in `internal/transport/` swap in a stub `http.RoundTripper` via direct field assignment after constructing the client. If you make `httpClient` private (it already is) but break the field-assignment pattern by, say, making the struct opaque behind an interface, you'll need a different injection point — don't quietly tighten encapsulation without giving tests a way in.
- **Marzban's `proxies` / `inbounds` vocabulary is wired in `defaultCreateBody()`.** The hard-coded `"VLESS TCP REALITY"` inbound tag must match what the operator configured in the panel. If you add new protocols (Trojan, Shadowsocks), extend `defaultCreateBody` rather than threading panel-specific names through the domain.

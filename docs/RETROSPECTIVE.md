# agVPN — Architecture Retrospective (Steps 1–7)

A consolidated narrative of the load-bearing decisions in this codebase. The
target reader is a future maintainer (or interviewer) who wants to understand
*why* the code is shaped this way, not just *what* it does. AGENTS.md is the
"what" with per-step contracts; this document is the "why" without per-step
chronology.

Steps 1–7 are merged and running. Step 8 (infrastructure-as-code on
DigitalOcean + Caddy/X-Ray transport plane) is designed but not yet built.

---

## 1. What this system is — and what it deliberately isn't

A production VPN service sold to retail users through a Telegram bot. The bot
is the **only** customer surface — no web app, no mobile app, no marketing
site (beyond the per-node fake landing pages that Step 8 introduces for
DPI evasion). Payments run through Stripe (cards) and BTCPay (crypto). Actual
VPN access is provisioned on a fleet of [Marzban](https://github.com/Gozargah/Marzban)
panels — one Marzban instance per `VPNNode` row — over their HTTP API.

What it is *not*:

- **Not a microservices system.** It's a Go monolith broken into three
  binaries (`cmd/bot`, `cmd/worker`, `cmd/admin`) that share a single
  process boundary's worth of code and one Postgres. The split is for
  *crash isolation* (the bot OOM-ing must not stop the expiry sweep)
  and *deployment topology* (workers can scale independently), not for
  team autonomy or polyglot freedom.
- **Not an event-sourced system.** The system of record is a relational
  schema with mutable rows. `payment_events` is the closest thing to
  an event log, and it exists for one specific reason: webhook
  idempotency. Generalising it would be premature.
- **Not a queue-based system.** Redis is used for transient state only
  (rate-limit counters, conversation FSM state, user cache). Workers
  poll Postgres on a ticker; they don't drain a queue. The expiry
  sweep and referral cron are scheduled jobs, not consumers.
- **Not a multi-tenant control plane.** One operator, one Telegram bot,
  one Marzban fleet. Per-node credentials (AGENTS.md §8 gap #1) are
  the most prominent thing this assumption defers.

The DDIA-flavoured framing — bounded contexts, untrusted external edges,
explicit consistency contracts — is what holds this together as a system
without microservice overhead.

---

## 2. The seven invariants

These are the load-bearing decisions. Every step preserves them; if a future
step needs to break one, that's a meaningful event worth its own design note.

### 2.1 `Subscription.UpdateStatus` is the only path that mutates subscription state

The status field carries an optimistic-lock contract: `UPDATE ... WHERE id=$1
AND version=$2 RETURNING version`, with `version` bumped on every write. Two
concurrent writers see one success and one `ErrVersionConflict`; the loser
retries with the fresh version. `SubscriptionService` does this up to 3 times
(`maxOptimisticRetries`) — sized for the realistic worst case (the expiry
worker and a webhook handler both touching the same row), not for pathological
contention.

The alternative — pessimistic row locks (`SELECT ... FOR UPDATE`) — would
serialize at the database. Optimistic locking puts the contention where it
belongs (in the conflicting writer's retry budget), and the version column
costs one `int`. The pinning test (`TestRetryBudgetIsAtLeastThree`) fails
loudly if someone drops the budget below three under the misapprehension that
"retries are bad."

### 2.2 Race-safe predicates live inside UPDATE/DELETE statements

`PromoCodeRepository.AtomicIncrement` was the first instance of this pattern:
the `max_uses` and `expires_at` checks live inside the SQL `WHERE` clause, not
in Go code that reads then writes. Step 7 extended the pattern to
`PromoCodeRepository.DeleteIfUnused` (`WHERE id=$1 AND uses_count=0`) and
`VPNNodeRepository.DeleteIfInactive` (`WHERE id=$1 AND is_active=false`).

The handler-side alternative — "read row, check predicate in Go, then mutate"
— is correct in serial execution and wrong under concurrency. The TOCTOU
window is small, but `TestDeleteIfUnused_AtomicWithConcurrentIncrement`
demonstrates that it's exploitable: two goroutines hit the row simultaneously
and one wins, with the loser getting a sentinel error (`ErrPromoInUse` or
`ErrPromoExhausted`) rather than corrupting state.

### 2.3 `ProvisioningService` is the only type that holds both `VPNNodeRepository` and `TransportClient`

This is the *transport blast radius* invariant. If we let any service compose
a repo with a transport client, then every cross-cutting concern that touches
nodes (admin endpoints, the health checker, future audit hooks) would
independently re-derive the connection-management story. By funnelling all
node + transport interactions through `ProvisioningService`, the wiring for
panel auth, retry policy, partial-success semantics, and error mapping has
exactly one home.

Step 7's `PingNode(ctx, marzbanURL)` exists *only* to preserve this invariant.
The admin "create node" handler and the `HealthChecker` worker both need to
ping a panel; neither holds `TransportClient` directly. They go through
`ProvisioningService.PingNode`, which is a one-line wrapper. The shape of
that wrapper is deliberate — it would have been cheaper to inject
`TransportClient` directly, but cheaper-now means worse-later when the
fourth ping site shows up.

### 2.4 Webhook idempotency is `Record → CreateFromPayment` inside one `WithTx`

The naïve ordering — `IsProcessed(eventID) → CreateFromPayment → Record` —
has a window where two webhook redeliveries both pass the check and both
create subscriptions. The fix is to invert: try to `Record(eventID)` first
(which fails with `ErrAlreadyExists` on the `UNIQUE (provider, event_id)`
constraint), and only then do the work. Both happen inside a single
`transactor.WithTx`, so a crash between Record and the side effects rolls
back the dedup entry too — we don't get stuck with a "processed" marker for
work that never happened.

This relies on Step 6's nested-`WithTx` passthrough: `CreateFromPayment`
internally calls `WithTx`, and so does the outer webhook handler. Without
the passthrough, the inner tx would commit independently and the
idempotency invariant would break silently. The passthrough — check
`TxFromContext`, reuse if present — is sufficient because the outer caller
owns the commit. Savepoints would be the gold-plated answer; they aren't
needed here.

### 2.5 Money is `int64` cents, end to end

No `float64` anywhere in the money path. `PlanPriceCents` is the catalogue.
`FormatUSD(cents) string` is the only renderer. BTCPay's HTTP body uses
`fmt.Sprintf("%d.%02d", cents/100, cents%100)` — the *only* int→decimal
conversion site in the codebase. The bot keyboard reads `PlanPriceCents`
directly so labels never drift from the source of truth.

This is one decision but it touches a lot of code. The discipline is worth
the friction every time someone is tempted to add a price as `9.99`.

### 2.6 Domain packages don't import each other directly

`identity`, `billing`, `promotions` coordinate through one of four
*coordinating tiers*: `transport`, `bot`, `worker`, and (as of Step 7)
`admin`. When a cross-domain concern shows up — e.g., "payment success
should trigger a referral milestone" — the wiring lives in the
coordinating tier. `billing.SubscriptionService` holds a
`MilestoneProcessor` *interface*, not a `*promotions.ReferralService` —
which is what breaks the otherwise-circular `billing ↔ promotions`
import.

This is the rule that keeps the dependency graph a DAG. Every time you
catch yourself wanting to `import "internal/promotions"` from inside
`internal/billing/`, the right answer is almost always "the caller in
`cmd/` should hold both and wire them together."

### 2.7 The DB schema and Go constants move together

`SubscriptionStatus` in Go and the CHECK constraint on
`subscriptions.status` in SQL are two halves of the same truth.
Adding a new status value requires a migration that widens the
CHECK and a const that names the value, in the *same PR*. Nullable
text columns are projected via `COALESCE(..., '')` so Go's `string`
scan targets never see NULL. The `db` struct tags on domain models
are load-bearing because `pgx.RowToAddrOfStructByName` reads them.

This is the kind of invariant that's invisible until someone violates
it, and then you spend a weekend debugging a NULL crash in production.
Pinning it as a rule (and as a code review reflex) is cheaper than
discovering each instance the hard way.

---

## 3. Decisions that someone might push back on

These are the choices most likely to attract "wait, why didn't you just…"
questions. Each is defensible; the defence is worth rehearsing.

### Optimistic locking with a 3-retry budget — why not pessimistic?

Pessimistic (`SELECT ... FOR UPDATE`) serializes writers at the database.
In a system where the dominant write pattern is "one webhook per user per
month" plus "one expiry-sweep update per user per day", lock contention is
near zero — but pessimistic locks pay the round-trip-and-hold cost on
*every* write, not just the contending ones. Optimistic locking pays the
retry cost *only* when there's an actual conflict, which is rare. The
3-retry budget is what makes this safe: real conflicts get resolved;
pathological retry storms (which would indicate a bug) trip
`ErrVersionConflict` after three tries and surface as an error.

### Telebot v3 middleware chain with `/start` opt-out — why not register `AutoRegister` globally?

Because telebot v3's `b.Use(...)` *appends* middleware to every route; there's
no opt-out per route. `/start` is the route where the user might not exist
yet (first contact, possibly with a referral code in the deep-link payload),
so it owns its own `userSvc.RegisterOrGet` call. Every other route needs the
user already to exist, so `AutoRegister` runs there. Attaching it
per-route (as a `m ...telebot.MiddlewareFunc` arg on each `b.Handle`) is
slightly more verbose at the registration site but exactly captures the
asymmetry. The alternative — running `AutoRegister` globally and special-
casing `/start` inside the middleware — pushes the asymmetry into the
middleware body, where it's less visible.

### Custom Prometheus registry instead of the default

`prometheus.NewRegistry()` instead of `prometheus.MustRegister` on the
package-global default. The default registry auto-registers Go runtime
collectors (`go_goroutines`, `go_memstats_*`), which pollute test
snapshots and would make every metrics test flaky. The scoped registry
gives explicit control over what `/metrics` exposes and what tests
assert on. `TestMetrics_CustomRegistry_NoRuntimeCollectors` fails the
moment anyone "fixes" this back to the default — that test is the
forcing function that keeps the invariant alive.

### Webhook outcome counter instrumented in the service layer, not the HTTP layer

The HTTP handler only sees `nil` or `error`. Only the billing service
can distinguish "first delivery, processed cleanly" (success) from
"duplicate redelivery, swallowed via `ErrAlreadyExists`" (duplicate)
from "real failure" (error). Instrumenting in the handler would collapse
the first two into "success" and the team's dashboard would lie about
how often Stripe/BTCPay redeliver. Putting the counter where the
distinction is visible is the only way to get an honest signal.

The same principle drove the choice to update `ActiveSubscriptions`
via a dedicated 30-second ticker rather than piggybacking on the
hourly expiry sweep — a "right now" gauge needs a refresh cadence
that matches "right now", not "within the last hour."

### `defer` state reset at the top of FSM handlers

`handlePromoCodeInput` and `HandlePayMethodCallback` both `defer
stateStore.Reset(chatID)` at the top of the function — *not* on the
happy path. The reason: if validation fails or the service returns an
error mid-handler, the user would otherwise stay pinned in
`StateAwaitingPromoCode` for the 10-minute TTL, with every subsequent
command interpreted as another promo code attempt. The defer makes
the reset a property of "the handler ran" rather than "the handler
succeeded." This pattern is worth being explicit about because the
intuitive placement (after the success branch) silently strands users.

### Bot handler metrics at the registration site, not in middleware

Telebot's dispatcher resolves which handler will run *after* the
middleware chain completes. A middleware that wants to label a
histogram with `handler="start"` has no way to know that label yet.
The clean answer is `withMetrics(name, h, m)` wrapped at every
`b.Handle("/start", withMetrics("start", h.HandleStart, m), ...)`
call site, where the name is a string literal known statically.
The middleware chain stays focused on cross-cutting concerns
(panic recovery, rate limiting, user resolution) that genuinely
don't care which handler runs.

---

## 4. The shape of the dependency graph

```
                 ┌────────────────────────────────────────┐
                 │  cmd/bot     cmd/worker     cmd/admin  │  composition root
                 └────────────────────────────────────────┘
                              │           │           │
                              ▼           ▼           ▼
            ┌──────────┬──────────┬──────────┬─────────────┐
            │   bot    │  worker  │transport │    admin    │  coordinating tiers
            └──────────┴──────────┴──────────┴─────────────┘
                  │         │         │            │
                  └─────────┼─────────┼────────────┘
                            ▼         ▼
                ┌──────────┬──────────┬────────────┐
                │ identity │ billing  │ promotions │  bounded domain contexts
                └──────────┴──────────┴────────────┘
                            │         │         │
                            └─────────┼─────────┘
                                      ▼
                          ┌────────────────────────┐
                          │  store + domain        │  persistence + types
                          │  (pgx, redis lives     │
                          │   only here)           │
                          └────────────────────────┘
```

Three rules govern this graph:

1. **No same-layer imports.** `billing` doesn't import `promotions`;
   `bot` doesn't import `admin`; etc. Same-layer needs are resolved by
   defining an interface in the consumer's package (`billing.MilestoneProcessor`)
   and wiring the concrete implementation at the composition root.

2. **Coordinating tiers compose; domain tiers don't.** A coordinating tier
   (`bot`, `admin`, `worker`, `transport`) is allowed — expected — to import
   multiple domain packages and wire them together. A domain package
   (`identity`, `billing`, `promotions`) only ever imports from `domain`,
   `store` (via interfaces in `domain`), and standard infrastructure.

3. **Only `store` touches pgx and redis.** Everything above takes
   repository interfaces declared in `domain`. This is what makes the
   service layer unit-testable without testcontainers — mocks fully
   substitute the persistence layer.

The fourth coordinating tier (`admin`, added in Step 7) is the most
recent example of the pattern paying off. When the admin API needed
read-only views that crossed `identity` and `billing`, the answer
wasn't "let one import the other" but "add the wiring to `admin`
and a join-aware repo method (`ListWithActiveEnd`) to `UserRepository`."

---

## 5. What's deliberately absent

Each of these is a "we considered it, chose not to, and the choice is part
of the architecture":

- **An ORM.** pgx with `RowToAddrOfStructByName` and parameterised SQL is
  the entire persistence story. No GORM, no sqlc-generated code, no
  ent. The cost is more typing; the benefit is that every SQL statement
  is in the codebase, greppable, and obviously the thing executing.
- **A message queue.** Redis is cache + rate-limit + FSM state only.
  Workers poll Postgres on a ticker. Adding a queue is justified when
  fan-out, retries-with-backoff, or cross-service decoupling pay for
  its operational weight; none of those apply here yet.
- **Distributed tracing.** Metrics (Prometheus) and structured logs
  (zerolog → JSON in prod) cover the current debugging surface. OTel
  is on AGENTS.md §8 as a future step; until cross-service request
  flows exist, traces would be expensive single-process traces of
  one Go binary — log fields do the same job.
- **Per-node Marzban credentials.** The whole fleet shares one
  username/password. `PingNode` will report a healthy network path to
  a panel whose creds drifted; the first real `CreateUser` to that
  panel will then 401-after-retry. AGENTS.md §8 calls this out as
  gap #1, and Step 7's design notes document it explicitly so the
  next failure surfacing this is obvious in the postmortem.
- **gRPC anywhere.** All internal coordination is in-process function
  calls; the only network surfaces are Telegram (webhook/long-poll),
  Marzban API, Stripe API, BTCPay API, the admin REST API, and
  `/metrics`. gRPC would add value at a microservices boundary that
  doesn't exist.
- **An audit log table.** Admin actions don't currently write to a
  dedicated `audit_events` table. The `requestLogger` middleware logs
  every admin call with method/path/status/duration, and the API key
  is single-operator — so "who did this" is unambiguous. Multi-
  operator auth + a real audit table would be a meaningful step.

---

## 6. Honest weaknesses

The points above defend choices that *I'd defend*. The points below are
genuinely soft spots — places where I'd push back on myself in a code
review.

- **The `MarzbanClient` token cache is per-process and unbounded.** It's
  a `map[string]string` keyed by `nodeURL`, guarded by a `sync.RWMutex`.
  In a fleet of dozens of nodes this is fine. At hundreds it's still
  fine. At thousands the map grows and we'd want eviction. There's no
  current pressure to fix this, but the assumption is undocumented.
- **The `HealthChecker` flap counters reset on worker restart.** A
  worker pod cycling during a partial-outage window means we'd start
  the 3-tick countdown over for every node, potentially keeping a
  degraded node marked "healthy" for an extra ~3 minutes. The fix is
  persisting counters to Redis with a short TTL; the current code is
  simpler and accepts the bounded staleness on restart.
- **`io.LimitReader(r.Body, 65536)` silently truncates rather than
  rejecting.** Webhook payloads exceeding 64 KiB get cut off; the
  signature verification then fails (because the truncated bytes
  don't match the HMAC) and the request returns 400. This is the
  right outcome, but the failure mode is "signature error" rather
  than "payload too large" — a future operator chasing why a
  legitimately large Stripe event keeps failing might waste an hour
  before realising. A `MaxBytesReader` would be more honest.
- **The "two-source-of-truth bot username" hazard from Step 6 is real
  and undefended.** `TELEGRAM_BOT_USERNAME` (env, used by admin for
  return URLs) and `c.Bot().Me.Username` (live, used by bot for
  referral share URLs) can drift if an operator renames the bot in
  BotFather without updating the env var. There's no startup check
  that compares the two. That's a 10-line fix in `cmd/bot/main.go`
  that just hasn't been done.
- **No backpressure on `provSvc.ProvisionUser` partial-success paths.**
  If 4 of 5 nodes are down, every provision call hits all 5, fails
  on 4, succeeds on 1 — that's wasteful in absolute terms. The fix
  is letting the health checker influence the `ListActive` query, or
  caching active-node membership for ~30 seconds. Both are reasonable;
  neither is justified by current load.
- **The webhook idempotency contract assumes Postgres is the only
  arbiter.** If a future step adds a second sink (e.g., a Kafka
  publisher for analytics), the dedup window doesn't extend to it.
  This isn't wrong today — it's just a sharp edge waiting for the
  step that introduces the second consumer.

None of these are bugs. They're places where the current design is
"good enough for the scope" and a future scope-change would force
a revisit.

---

## 7. Three lessons that generalise

Stripping the project specifics away, these are the principles that
proved load-bearing and that I'd carry to the next system.

1. **Put concurrency invariants inside the SQL statement, not in Go.**
   `UPDATE ... WHERE version=$1 RETURNING version`, `DELETE ... WHERE
   uses_count=0` — every time the predicate is enforced by the
   database, the race goes away. Every time you "read, check in Go,
   write", you reintroduce it. The single most reliable pattern in
   this codebase.

2. **Identify the one type that owns each cross-cutting seam, and make
   it lonely.** `ProvisioningService` is the only type with
   repo+transport. `SubscriptionService.UpdateStatus` is the only
   writer to `subscriptions.status`. `Record + CreateFromPayment in
   WithTx` is the only webhook idempotency path. Lonely seams are
   defensible seams.

3. **Instrument where the truth lives.** Webhook outcomes belong in
   the service (only the service can tell duplicates from successes).
   The active-subscription gauge belongs in its own 30-second ticker
   (only a dedicated refresher gives "right now" semantics). Bot
   handler durations belong at the registration site (only that site
   knows the handler name statically). The HTTP layer, the middleware
   layer, and the ticker that already runs are all *tempting* places
   to instrument, and almost always the wrong ones.

The thread connecting all three: *put the load-bearing thing in the
place where its precondition holds, and only there*. Convenience
locations (handler-side validation, middleware-based labelling,
piggyback tickers) seem cheaper at write time and cost more for
the rest of the project's life.

---

## 8. Where this leaves us

Steps 1–7: production-ready application code with a coherent
architecture and explicit invariants. Step 8 (designed, not built):
real infrastructure on DigitalOcean with the Caddy/X-Ray transport
plane that makes the service actually shippable. After Step 8 the
repo is genuinely end-to-end deployable.

The most valuable next moves, ranked:

1. Build Step 8 (with the design fixes flagged in the Step 8
   pre-review: `digitalocean_uptime_alert` schema, Marzban
   compose `network_mode: host` vs `ports:` conflict, secret-path
   recoverability beyond Terraform state alone).
2. Fix the soft spots from §6 that have the lowest cost-to-fix:
   bot username drift check, `MaxBytesReader` swap on webhooks.
3. Address AGENTS.md §8 gap #1 (per-node Marzban credentials) —
   that's the one undocumented assumption most likely to cause a
   production surprise.
4. Operator UI on top of the admin API — high visibility, modest
   effort once Step 8 is up.

CI/CD hardening, distributed tracing, and a Kafka analytics path
are reasonable later additions but don't pay back at the current
scope.

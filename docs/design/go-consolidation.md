# Consolidating quota routing into one Go module

Status: implemented. Every node through N16 has landed, the expiring spare (N7) last: `quota`,
`supply/...`, `demand/...`, the `headroom` facade and the `cmd/` tools are Go, and the JavaScript
reference is removed. The conformance fixtures stay as JSON and the Go runners read them. N17 tags
`v0.1.0`.

## Goal

One public Go module, `github.com/usestring/headroom-routing`, holding the algorithms for spending
quota-limited subscriptions, in two parts:

1. **Supply** ("sub maxxing", server to upstream). A holder of many subscription accounts, such as a
   proxy, spends each account fully by its reset without any account hitting its limit, while
   serving many consumers.
2. **Demand** (client to server). A producer of agent work decides where each launch goes: a
   supplier's pool, an account it holds itself, or a pay-per-use key. It also decides when to hold
   work and what to try next when a destination refuses.

The module ports algorithms and maths only, stated over abstract readings. It is the method, not an
implementation for any particular upstream. Reading an upstream's quota format, persistence, shared
state between replicas, metrics and configuration stay in the applications that import it.

## Inventory

"Proxy" is the private supplier that implements Part 1 today. "Harness" is a private agent runner
that leases subscription credentials directly. Gate Inbox is the public session board.

| Mechanism | Where it lives today | Part | Target |
| --- | --- | --- | --- |
| Window reading: utilization, reset, length, freshness, optional windows | proxy `routing/reading.go`; Go `headroom/headroom.go`; JS `src/quota.mjs` | shared | `quota` |
| Tapering reserve ceiling (wide after a reset, narrow before the next) | Go `headroom.Ceiling`; JS `quota.mjs` | shared | `quota.Taper` |
| Account admission and reasons (`unread`, `stale`, `limit`, `reserve`, ...) | Go `headroom.Assess`; JS `calculateHeadroom` | shared | `quota.Assess` |
| Overage state (`off`, `available`, `in_use`, `unknown`) | proxy `routing/overage.go` | shared | `quota.Overage` |
| Free tier without a quota reading | Go `headroom/free_tier.go`; JS `src/free-tier.mjs` | shared | `quota.AssessFreeTier` |
| Pool and consumer-budget report a supplier publishes | proxy usage endpoint (`keyusage/report.go`) | bridge | `quota.PoolReport`, `quota.ConsumerBudget` |
| One-off reset offers: which to redeem and when | Go `headroom/resets.go`; JS `quota.mjs` | 1 | `supply.RecommendReset` |
| Pace `rho`, committed burn `C` with decay `tau`, learned window capacity | proxy `routing/router.go`, `learners.go` | 1 | `supply/place` |
| Placement: tiers, sampling by `(rho - C)+`, deficit and overflow regimes | proxy `router.go` (`sampleWeights`) | 1 | `supply/place` |
| Over-target and drain hysteresis | proxy `router.go` (`placeable`) | 1 | `supply/place` |
| Session ledger: bounded LRU with a per-scope share, idle expiry, cold-only eviction, unconfirmed moves; export and restore of it and of learned capacity | proxy `router.go` | 1 | `supply/place` |
| Migration rules M0 to M3, subagent affinity, rendezvous hashing for untracked sessions | proxy `router.go` | 1 | `supply/place` |
| Keep-alive decision and check | proxy `keepalive.go`, `keepalive_check.go` | 1 | `supply/place` |
| Credit windows: lead factor, hard cap with in-flight reservation | proxy `credit.go`, `router.go` | 1 | `supply/place` (maths); the credit usage store stays private |
| Protected-account reserves, lose-it tiers, owner-need margin | proxy `reserve.go`, `glide.go` | 1 | `supply/reserve` |
| Emergency buffer classes, activation expiry and rest | proxy `reserve.go` | 1 | `supply/reserve` |
| Overage guard | proxy `reserve.go` | 1 | `supply/reserve` |
| Owner slowdown scale | proxy `ownerslow.go` | 1 | `supply/reserve` |
| Hourly increments, owner/supplier use split, trust test | proxy `forecast/usage.go` | 1 | `supply/forecast` |
| Forecast models (Holt-Winters, profile), selection, calibrated quantiles | proxy `forecast/forecast.go`, `models.go` | 1 | `supply/forecast` |
| Pooled owner baseline | proxy `forecast/ownerneed.go` | 1 | `supply/forecast` |
| Seasonal model, Monte Carlo outlook, backtest | proxy `forecast/seasonal.go`, `montecarlo.go` | 1 | `supply/forecast` |
| Pool capacity simulation, short-window limits, refusal start | proxy `forecast/capacity.go` and its short-window and group files | 1 | `supply/forecast` |
| Lending room (`Lend.Keep`, `Lend.Room`) | proxy `forecast/lend.go` | 1 | `supply/forecast` |
| Window value per cost class (cost that fills one account-window) | proxy `forecast/seatweek.go` | 1 | `supply/forecast` (generalized) |
| Consumer caps over sliding spans, enforcement trigger, retry time | proxy `routing/budget.go`, `keyusage/budget.go` | 1 | `supply/budget` |
| Expiring spare (outdating formula, max-min water-fill, hysteresis) | proxy `keyusage/spare.go` | 1 | `supply/budget` |
| Quota poll schedule (active, idle, dormant, cooling, backoff, jitter) | proxy `quotapoll/poller.go` | 1 | `supply/poll` |
| Forecast planner (exact DP, beam) and score order | JS `src/model.mjs` | 2 | `demand/plan` |
| Reservation ledger, allocation with revision CAS, usage snapshots | JS `src/reservations.mjs`, `allocation.mjs` | 2 | `demand/plan` |
| Agent cost estimate from history | JS `src/cost.mjs` | 2 | `demand/plan` |
| Inverse-square urgency ranking and switching margin | Go `headroom/rank.go`, `WorthSwitching` | 2 | `demand` |
| Smooth weighted round-robin paced on reset, burst knee, bench cap | harness credential pool | 2 | `demand.Selector` |
| Fallback chain: only credential failures move on, paid stages last | harness fallback | 2 | `demand.Fallback` |
| Hold-or-launch from pool run-out, burst headroom and consumer budget | Gate Inbox launcher checks, goal-session slot gate | 2 | `demand.Admit` |
| Caller-chosen pool order sent to a supplier | Gate Inbox proxy routing | 2 | `demand.Choice.Order` |
| Replay evaluation against baseline policies | JS `evaluation/` | 2 | `cmd/headroom-replay` |
| Command line (`quota --select`) | JS `bin/`, `src/cli.mjs` | shared | `cmd/headroom` |

## Package layout

```text
github.com/usestring/headroom-routing
├── quota/            shared vocabulary: windows, readings, policy, standing, supplier reports
├── supply/           Part 1; root holds reset-offer redemption
│   ├── place/        session placement, pace, burn, drain, migration, keep-alive
│   ├── reserve/      protected capacity, lose-it, buffer, overage guard, owner slowdown
│   ├── forecast/     time-series forecasts, Monte Carlo, capacity, lending, window value
│   ├── budget/       consumer caps, enforcement trigger, expiring spare
│   └── poll/         quota read schedule
├── demand/           Part 2: admission, destination selection, fallback, switching
│   └── plan/         forecast planner, reservation ledger, cost estimate
├── headroom/         existing API, kept as a deprecated facade until v1
├── cmd/headroom/         CLI (replaces bin/headroom-routing.mjs)
├── cmd/headroom-replay/  replay evaluation (replaces evaluation/)
└── conformance/      language-neutral fixtures, the spec every port is tested against
```

Rules:

- One module, one version. `supply/...` and `demand/...` import `quota` and never each other.
  `supply/forecast` imports nothing from the module; `supply/reserve` imports it for the owner fits. `quota` imports only the standard library.
- The module has no third-party dependencies.
- No package reads a clock, a network, a file or an environment variable. Callers pass `now`.
  Randomness comes in as an interface or a seed.
- Utilization is a share (0 to 1). The `headroom` facade converts its percentage points.
- Every constant measured on a particular fleet is a parameter. The module ships neutral defaults
  or none. This covers calibration ratios, forecast priors, window values, and class names and caps.
- No upstream is named anywhere in the module: not in an exported identifier, a default, a constant
  or a comment. Callers pass abstract readings, each window with a kind, a share used, a reset and a
  length. Account, window, pool, class and provider names are opaque labels the module compares but
  never interprets. Where upstreams differ, the difference is an input: window lengths, which
  windows a reading must carry, prompt-cache lifetimes, prior capacities, and when a reset offer may
  be redeemed.

## Public API

The skeleton defines every type below. Each port adds the code behind its signatures, which may
change during that port; the PR that changes one updates this section.

### quota

```go
func DefaultPolicy() Policy
func (t Taper) Reserve(untilReset, length time.Duration) float64
func (p Policy) Ceiling(w Window, now time.Time) float64
func Assess(r Reading, now time.Time, p Policy) Standing
func AssessFreeTier(obs []FreeTierObservation, now time.Time, maxAge time.Duration) FreeTierStanding
```

### supply

```go
func (o ResetOffer) Clears(window string) bool
func RecommendReset(now time.Time, readings map[string]quota.Reading, offers []ResetOffer,
	p quota.Policy) *ResetRecommendation
```

Pass every account the caller can route to, with an empty reading for an unread one, so it is never
mistaken for confirmed exhaustion. The planning span and the gap projection use the budget window's
own `Length` and `Kind`, not a window name. `ResetOffer.MinUsed` carries an upstream that refuses a
reset while most of a window is left.

### supply/place

```go
func DefaultParams() Params
func NewPlacer(p Params, rng Rand, remote RemoteLoad) *Placer
func (p *Placer) Route(now time.Time, req Request, cands []Candidate) Decision
func (p *Placer) Keepalive(now time.Time, req Request, cands []Candidate) (int, Decline)
func (p *Placer) CheckKeepalive(now time.Time, req Request, cands []Candidate) Decline
func (p *Placer) Settle(now time.Time, session, account string, ok bool)
func (p *Placer) Forget(account string, now time.Time)
func (p *Placer) Observe(account string, windows []quota.Window, weight float64)
func (p *Placer) Committed(account string, now time.Time) float64
func (p *Placer) AddServed(account string, n float64)
func (p *Placer) Lookup(scope, partition, session string) (Binding, bool)
func (p *Placer) Bindings() []Binding
func (p *Placer) Restore(bs []Binding, now time.Time) int
func (p *Placer) Learned() []Learned
func (p *Placer) RestoreLearned(ls []Learned) int
func Pace(c Candidate, capacity func(window string) float64, now time.Time) float64
```

The port added what the proxy's behaviour needs and the skeleton lacked: `AddServed` counts
other replicas' requests in capacity learning; `Lookup` lets a caller that admits a request only on
some accounts refuse a session bound elsewhere instead of moving it; `Candidate.Capacity` carries a
window's known capacity, such as a credit allowance; `Candidate.Unsteered` exempts an account never
read by design from the fresh ramp; `Request.StrictTierOrder` honours a caller-chosen tier order;
`Decision.Warm` and `Decision.ReadNow` report a move that left a hot cache and the first blind
session on a new account; `Params.FreshGrace`; `Binding.Started` and `Binding.Count`; and the
keep-alive declines `unavailable`, `draining` and `over_target`. `Committed` is this process's
burn only, the value a replica reports to the others; `Restore` also takes another replica's
binding when it was bound later.

The package publishes the whole session ledger, not only the pace and sampling maths. A session to a
bound account follows M0 to M3: a hot session stays (M0) unless its account is gone, cooling or at
its hard limit (M1, and it does not move back on recovery); a cold one stays while its account is in
the best placeable tier (M3) and is otherwise placed afresh (M2). A move is unconfirmed until
`Settle` reports a result, and returns to the account holding the cache if every attempt fails. The
ledger is an LRU bounded globally and per scope. Expiry drops cold bindings idle past `SessionTTL`;
admission into a full ledger or scope evicts the stalest cold binding, stepping over at most
`EvictScan` hot ones; a hot binding is never evicted. A session the ledger cannot take is
rendezvous-hashed onto the best tier's placeable accounts and remembered for a short span, so it
keeps one account. `Bindings` and `Restore` move the ledger in and out as plain values, and
`Learned` and `RestoreLearned` do the same for learned capacities; storing or sharing them is the
caller's.

### supply/reserve

```go
func DefaultPolicy() Policy
func (p Policy) Keep(l Levels, until time.Duration, ownerNeed float64) (long, short float64)
func Evaluate(p Policy, in Input, now time.Time) Verdict
func OwnerScale(s Slowdown, rate, longPerShort, untilLong, roomLong, untilShort, roomShort float64) (need, scale float64)
func OutsideUse(samples []Sample, from time.Time, kappa float64) float64
func FitOwner(long, short []forecast.Reading, served []float64) (kappa, rho float64)
func (o *OwnerPace) Spend(units float64)
func (o *OwnerPace) Unknown()
func (o *OwnerPace) Read(at time.Time, u float64, reset time.Time, kappa float64, s Slowdown)
func (o *OwnerPace) Rate(s Slowdown, now time.Time) float64
func (b *BufferState) Allow(c BufferClass, buf Buffer, now time.Time) bool
func (b *BufferState) Serve(class string, buf Buffer, now time.Time)
func (b *BufferState) AddTokens(class string, n int64)
func (b *BufferState) End()
func (b *BufferState) Active(buf Buffer, now time.Time) bool
```

`Evaluate` takes what a caller's runtime resolves as inputs: the owner's lose-it need, the
forecast-mode floor needs with their basis, the owner's pace, the long-per-short ratio, an estimate
for a short window the reading leaves out, and the overage requests billed today against the
account's daily allowance. `Input.Protected` and `Input.Unsteered` carry the group's protection
and whether it routes without readings, because the overage guard applies to every account. The
verdict adds `LongTarget` and `ShortTarget` beside the ceilings, since the owner slowdown moves
only the targets. A buffer activation's rest starts when its expiry is first seen, so
`BufferState` is updated in place by its methods and by `Evaluate` through `Input.Buffer`.
`Policy.Keep` is the lending rule `forecast.Lend.Keep` also applies; `supply/forecast` imports
nothing from the module, so N3 keeps its own copy of it.

### supply/forecast

Ported from the proxy with its exported names, plus these generalizations: groups become pools,
model families become caller-indexed cost classes, the embedded weekly prior is removed, and the
owner baseline takes the use rate assumed for a pool with no history as `prior`.

```go
func DefaultModels() []Model
func Select(s Series, models []Model, holdout int) (Model, map[string]float64)
func Predict(s Series, m Model, h int, seed uint64) Forecast
func (f Forecast) Use(q, hours float64) float64
func (f Forecast) Mean(hours float64) float64
func (f Forecast) Crossing(q, level float64) (hours float64, ok bool)
func (f Forecast) Coverage(q, hours float64) (share float64, tests int)
func Increments(rs []Reading) []float64
func LastReset(rs []Reading) int
func OwnerUsage(use, served []float64) (owner []float64, kappa float64, ok bool)
func SplitTrusted(use, served []float64) bool
func WithoutCaps(rs []Reading) []Reading
func FitOwnerBaseline(series []OwnerSeries, prior float64) *OwnerBaseline
func (b *OwnerBaseline) Need(k int, from time.Time, hours, q float64) float64
func Simulate(use func(hours float64) float64, accts []Account, horizon int) Outcome
func RefusalStart(now, until time.Time, accts []ServeAccount, demand float64) (time.Time, bool)
func Usable(longU, longCeiling float64, s ShortLimit, now time.Time) bool
func (l Lend) Keep(until time.Duration) (long, short float64)
func (l Lend) Room(u float64, s ShortLimit, reset, now time.Time) float64
func FitSeasonal(start time.Time, series [][]float64, season Season) SeasonFit
func MonteCarlo(accts []MCAccount, cfg MCConfig) MCResult
func CostBlocks(account string, hours []CostHour, span int) ([]CostBlock, CostSkips)
func FitWindowValue(blocks []CostBlock, prior []float64, draws int, seed uint64) WindowValueFit
```

### supply/budget

```go
func AccountWindows(spend, perWindow []float64) float64
func Used(h Hourly, span time.Duration, now time.Time) float64
func Enforcing(t Trigger, runout time.Duration, burstHeadroom float64) bool
func Check(c Caps, h Hourly, now time.Time, newSession bool) CheckResult
func (p Policy) For(names ...string) Caps
func (p Policy) ForLabel(label string, labelOf func(name string) string) Caps
func ExpiringSpare(lots []Lot, rate float64, s Spare) (spare float64, binding time.Duration)
func WaterFill(spare float64, drawn []float64) (level float64)
func Refresh(prev Release, lots []Lot, rate float64, drawn []float64, s Spare) Release
func (r Release) Share(drawn float64, atCap bool) float64
```

`Check` takes the consumer's hourly use and `now`, since the time until use falls back under a
cap depends on where `now` sits in its hour. A `Policy` holds the default caps and per-consumer
overrides by name; `ForLabel` finds an override written by name for a consumer known only by a
label made from it. The module ships no caps.

`Refresh` recomputes the expiring spare from the caller's lots and demand rate at each refresh and
shares it max-min among the consumers at a cap; `Share` is what one of them may still draw. The
caller measures its demand `Calibration` and builds each `Lot`, leaving out accounts it cannot lend
from or whose reading is too old near the reset. The module ships no calibration.

### supply/poll

```go
func DefaultSchedule() Schedule
func (s Schedule) Next(st State, now time.Time, rng Rand) time.Time
func (s Schedule) Backoff(failures int) time.Duration
func (s Schedule) Draw(rng Rand) Rand
func (s Schedule) Soon(now time.Time, rng Rand) time.Time
func (s Schedule) Due(st State, next time.Time) time.Time
func (s Schedule) Dormant(st State, now time.Time) bool
```

The caller does the reading and keeps each account's next read time. `Next` gives it when a read
ends, `Soon` places a read asked for out of schedule, and `Due` holds the minimum gap and the
cooling bound when the caller picks which accounts to read. `Dormant` tells the caller when a
request should wake an account with `Soon`. Reads end in any order, so the caller takes each read's
jitter with `Draw` when it dispatches the read, in dispatch order, and passes it to `Next`: one seed
then gives one schedule.

### demand

```go
func Urgency(s quota.Standing, now time.Time) float64
func Rank(standings []quota.Standing, now time.Time) []string
func WorthSwitching(from, to float64) bool
func Admit(p AdmitPolicy, d Destination, now time.Time) Admission
func NewSelector(w Weights) *Selector
func (s *Selector) Choose(dests []Destination, now time.Time) Choice
func CanFallback(a Attempt, stage Stage) bool
func Bench(a Attempt, w Weights, now time.Time) time.Time
```

### demand/plan

```go
func Select(in Input) (Selection, error)
func CompareScores(a, b Score) int
func EmptyLedger() Ledger
func (l Ledger) Reserve(id, subscriptionID string, estimatedUnits int) (Ledger, error)
func (l Ledger) RecordSpend(c Charge) (Ledger, error)
func (l Ledger) ReviseFutureSpend(agentID string, futureUnits int) (Ledger, error)
func (l Ledger) Complete(agentID string) (Ledger, error)
func (l Ledger) Acknowledge(burst, budget []string) (Ledger, error)
func (l Ledger) ProjectedSpend(s Subscription) (future, burst, budget int)
func NewState(subs []Subscription, ledger Ledger, observedAt Minute) (State, error)
func Allocate(s State, a Allocation) (Result, error)
func ApplySnapshot(s State, snap Snapshot) (State, error)
func EstimateUnits(history []int, o EstimateOptions) (Estimate, error)
```

The JavaScript planner names its two windows session and weekly and fixes their lengths. The Go
port names them by kind (`Burst`, `Budget`) and takes each window's `Length` as input. The fixtures
carry the lengths, and the Go fixture runner maps the JavaScript field names.

`Score.BurstExposure` and `Score.AdmissionPressure` are `float64`: both are fractional sums, and
`CompareScores` treats differences within 1e-9 as ties. `Subscription.ExpiresAt` and
`EstimateOptions.Quantile` are pointers, because minute 0 and quantile 0 are valid values. The
other zero fields of `Input`, `Request` and `EstimateOptions` take the defaults. `Acknowledge`,
`NewState` and `EstimateUnits` return errors for the inputs the reference rejects.

## What stays private

These stay in the proxy and are not ported:

- Every upstream adapter: reading an upstream's responses into `quota.Window`, assigning each
  window its `Kind` and `Length`, the upstream's prompt-cache lifetimes, its reset-offer rules, and
  credential and account identity. The module has no `quota/providers` package.
- Topology and policy: tenants, groups, grants, route policies, consumer keys, buffer class
  assignment by key, per-account overrides keyed by account name. All configuration parsing.
- Persistence and sharing: quota history rows, credit usage, the store that keeps the session ledger
  and learned capacities (`place.Binding` and `place.Learned` values) across restarts, the shared
  store that carries load between replicas (behind `place.RemoteLoad`), locks.
- Telemetry: every metric, collector and log line. Packages return plain structs that the
  application exports.
- HTTP: refusal errors, status codes, `Retry-After` headers, the usage endpoint and management API.
- Measured constants: list-price rate tables, fitted window values and their priors, demand
  calibration ratios, the weekly prior, and the default class caps.
- The background loops: forecast rebuilds, gate refreshes and the poller's I/O.

## The JavaScript package

`@usestring/headroom-routing` was never published to npm. The registry has no such package, both
runs of `publish.yml` failed, and the repository has no tags. There is nothing to deprecate: no
`npm deprecate`, no placeholder version, no migration notice.

1. From now until N16 the JavaScript is only the conformance reference: the oracle that generates
   and checks the fixtures every Go port must pass. Nothing imports it. It takes fixes that keep it
   a correct oracle, with no new features. N1 removes `publish.yml`, so a `package.json` edit cannot
   publish it.
2. Before the planner is ported, the JS generates fixtures for the planner, ledger, allocation and
   cost estimate under `conformance/plan/`. A JS test verifies them, so the fixtures and the oracle
   cannot drift.
3. Each Go port passes the same fixtures. The existing `conformance/cases.json` keeps pinning the
   quota decisions, now against `quota` and `demand`.
4. At parity, N16 deletes `src/`, `bin/`, `tests/`, `evaluation/`, `package.json` and the Node
   CI job, and rewrites the README for Go. The fixtures stay as JSON.

## The headroom package

`headroom/` keeps compiling with its current API until v1. Once `quota` and `demand` carry its
logic, it becomes a set of thin wrappers. They convert percentage points and express the package's
current required windows, two-minute freshness and reset-offer rule through `quota.Policy` and
`ResetOffer.MinUsed`. The package is marked deprecated and is removed at v1.0.0, which also removes
the upstream-specific names it carries today. Existing importers pin a pseudo-version and are
unaffected until they upgrade.

## Versioning

The first tag after parity is `v0.1.0`. Minor versions may break the API before v1. A breaking
change lists the importers it affects in its PR.

## Migration DAG

Each node is one PR. A node owns its files exclusively, so nodes without an edge between them can be
developed in parallel. The skeleton fixes the exported types. A node that must change a type another
node uses lands that change as its own small PR first, owned by the package's node.

| Node | Scope | Files owned | Depends on |
| --- | --- | --- | --- |
| N0 | This design and the type skeleton | `docs/design/`, `quota/`, `supply/**/doc.go`, `demand/**/doc.go`, skeleton type files | none |
| N1 | `quota`: admission, taper, free tier; conformance runner retargeted; remove `publish.yml` | `quota/*.go`, `conformance/cases.json`, `conformance/README.md`, `.github/workflows/publish.yml` | N0 |
| N2 | `supply/forecast` core: series, models, predict, increments, owner split, baseline, window value | `supply/forecast/{forecast,models,usage,owner,value}*.go` | N0 |
| N3 | `supply/forecast` outlook: seasonal, Monte Carlo, capacity, short limits, lending, backtest | `supply/forecast/{seasonal,montecarlo,capacity,short,lend,group}*.go` | N2 |
| N4 | `supply/reserve` | `supply/reserve/*.go` | N1 |
| N5 | `supply/place` | `supply/place/*.go` | N1 |
| N6 | `supply/budget` caps and trigger | `supply/budget/{budget,caps}*.go` | N1 |
| N7 | `supply/budget` expiring spare | `supply/budget/spare*.go` | N6, and the proxy's spare work merged there |
| N8 | `supply/poll` | `supply/poll/*.go` | N0 |
| N9 | `supply` reset offers | `supply/resets*.go` | N1 |
| N10 | JS fixture generation for planner, ledger, allocation and cost | `conformance/plan/`, `tests/fixtures.test.mjs` | N0 |
| N11 | `demand/plan` ledger, allocation, cost, and the exact and beam planner that `Allocate` calls | `demand/plan/*.go` | N10 |
| N12 | Merged into N11, because allocation cannot pass its fixtures without the planner | none | N11 |
| N13 | `demand`: rank, switching, admission, selector, fallback | `demand/*.go` | N1 |
| N14 | `headroom` becomes a facade over `quota`, `demand` and `supply` | `headroom/*.go` | N1, N9, N13 |
| N15 | `cmd/headroom` and `cmd/headroom-replay` | `cmd/` | N1, N12, N13 |
| N16 | Remove JavaScript and rewrite the README | `src/`, `bin/`, `tests/`, `evaluation/`, `package.json`, `README.md`, `.github/workflows/test.yml`, `docs/*.md` | N12, N14, N15 |
| N17 | Tag `v0.1.0` | none (release) | N2 to N16 |

```text
N0 ─┬─ N1 ─┬─ N4
    │      ├─ N5
    │      ├─ N6 ── N7
    │      ├─ N9 ──┐
    │      └─ N13 ─┼─ N14 ─┐
    ├─ N2 ── N3    │       │
    ├─ N8          │       │
    └─ N10 ─ N11 ─ N12 ────┼─ N15 ─ N16 ─ N17
```

Each supply port carries its tests from the proxy, rewritten on synthetic data. No account names,
fleet sizes or measured series cross over. Where the proxy has a replay or backtest test, the port
keeps the method and uses a generated series.

## How the proxy imports the module afterwards

After N17 the proxy adds `require github.com/usestring/headroom-routing v0.1.0` and switches one
package per PR. Each switch keeps the proxy's behaviour identical, proven by a test that runs the
old and the new code on the same recorded inputs before the old code is deleted:

1. `internal/forecast` becomes calls to `supply/forecast`. The proxy keeps its weekly prior and
   window-value priors as data it passes in.
2. `internal/org/routing` keeps the runtime, topology, configuration, metrics and replica sharing. It
   builds `place.Candidate` values from its readings and calls `place.Placer.Route`. It calls
   `reserve.Evaluate` for holds and borrow states.
3. `internal/org/keyusage` keeps counting and reporting, and calls `budget.Check` and
   `budget.Refresh`.
4. `internal/quotapoll` keeps its readers and HTTP, and calls `poll.Schedule.Next`.

Its usage endpoint then serializes `quota.PoolReport` and `quota.ConsumerBudget`. Clients read
those through `demand.Admit` and `demand.Selector`: the harness's credential pool, and Gate Inbox's
launch checks. A change to the maths then lands once, here, and reaches both sides by a version
bump.

## Decisions

1. **No upstream adapters.** The module is the generally applicable method, not an implementation
   for any upstream. There is no `quota/providers` package, and no upstream's names, header names or
   response shapes appear in the public API or this document. Callers pass abstract readings and
   windows.
2. **The session ledger is public.** `supply/place` publishes the full session ledger with its
   migration and eviction rules, not only the pace and sampling maths, because cache-aware
   stickiness is part of the objective. Only the store that persists or shares it stays private.
3. **No npm deprecation.** The npm package was never published, so nothing is deprecated. The
   JavaScript stays only as the conformance reference until N16 deletes it.

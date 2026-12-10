# Spending prepaid and paid credit

Status: design. Nothing here is implemented yet except the rows marked "ported". Node C0 is this
document. Each later node is one PR, listed in the DAG at the end.

## Goal

The module already spends subscriptions well: `supply/place` paces each account to its target by
its reset, and `demand` ranks a client's destinations by the quota about to lapse. A supplier and
its clients also spend a second kind of capacity, credit:

- a prepaid allowance on a key, refreshed each period, whose unused part is lost at the refresh;
- paid overflow on a subscription account, billed once its windows are spent;
- a metered key that bills every unit, used as a last stage.

This document maps every credit mechanism the proxy and its clients run today and states the
generic method behind them, so they can move into the module like the subscription logic did. The
aim is the most value from every credit key:

1. Spend credit that would otherwise lapse at its refresh.
2. Use subscription headroom first where it is cheaper.
3. Choose between credit and subscription by price.
4. Never exceed a cap, even with many requests in flight.

The module stays the method only. Prices, identities, stores and an upstream's response formats
stay with the callers, as in [go-consolidation.md](go-consolidation.md).

## Inventory

"Proxy" is the private supplier. "Harness" is a private agent runner that leases credentials
directly, and "build service" is a private service that runs agent builds on the harness. Gate
Inbox is the public session board; its proxy routing lives in a private build.

| Mechanism | Where it lives today | Part | Target |
| --- | --- | --- | --- |
| Prepaid allowance and its period: a refresh day of the month at a clock time, clamped to the month's length, or an anchor instant and the same day and time each later month | proxy `routing/credit.go` (`Allowance`, `period`) | 1 | `supply/credit.Allowance` |
| Hard cap with in-flight reservation: admit while used, in flight, the next reservation and a margin fit the allowance; check and hold in one step; reservations lapse | proxy `credit.go` (`allows`, `TryReserve`, `inFlight`); `selector.go` pre-filters and re-checks under its lock | 1 | `supply/credit.Ledger` |
| Charging: release the request's own reservation, charge a success with no usage at its reservation and a failure with none at nothing, learn the largest and the mean cost of a request | proxy `credit.go` (`Charge`, `take`) | 1 | `supply/credit.Ledger.Charge` |
| Usage across replicas: each process persists only its own row; others' use is the stored total less its own; use carries over when an edit moves the refresh date; a removed key keeps its unpersisted use | proxy `credit.go` (`roll`, `SetAllowances`, `Pending`, `Persisted`) | 1 | `supply/credit.Ledger`, rows as plain values; the store stays private |
| A key that can ever admit a request once its period refreshes | proxy `credit.go` (`CanEverAdmit`) | 1 | `supply/credit.Ledger.CanEverAdmit` |
| The credit window placement sees: used, in flight and margin over the allowance, reset at the refresh, capacity in requests from the learned cost per request | proxy `credit.go` (`reading`), `lend.go` (`CreditRequests`) | 1 | `supply/credit.Ledger.Window`, fed to `place.Candidate` |
| Lead factor: pace the allowance to finish ahead of its refresh | proxy `router.go` (`creditLead`, `sampleWeights`) | 1 | `supply/place`, ported as `Params.CreditLead` |
| A credit key behind its pace takes all of its tier's new sessions | proxy `router.go` (`sampleWeights`) | 1 | `supply/place`, ported |
| A credit window drains only on what bound sessions still send; a credit key never serves a keep-alive | proxy `router.go` | 1 | `supply/place`, ported |
| Status: credit left, the pace per day that uses it by the refresh, used and elapsed shares | proxy `credit.go` (`Status`) | 1 | `supply/credit.Ledger.Status` |
| Pricing usage: per-category rates per million units, higher rates past a prompt-length threshold, a priority-serving multiplier, a regional multiplier, a price per call, a floor for an unpriced model, lookup by the longest id prefix | proxy `routing/credit_rates.go` (`Prices`, `Credits`, `unknownRate`, `base`) | shared | `price` |
| Rate layering: a built-in table, configuration, per-tenant overrides, their validation and the categories derived from input and output | proxy `credit_rates.go`, management API | none | stays private: configuration and a measured price table |
| Request options that raise the price but that a usage record does not report reliably | proxy `credit_selector.go` (`requestFlags`) | none | stays private; the ledger carries them as opaque flags |
| Key identity, names, management commands, sealed storage, the usage sync loop | proxy `credit_selector.go`, `creditname.go`, `cmd/org_credit.go`, enrollment store | none | stays private |
| Overage state; a credit key never bills overage | proxy `routing/overage.go` | shared | `quota.Overage`, ported |
| Overage guard: billed requests count against a daily allowance | proxy `reserve.go` | 1 | `supply/reserve`, ported |
| A key group read from three meters (short, weekly, monthly). A spent meter holds the key until it lifts, however old the reading. The monthly meter is reported but not steered by | proxy readers and poller for that key group | 1 | the adapter stays private; the module already takes its windows. Steering by the monthly meter is a proxy follow-up that passes it as a `Budget` window |
| Paid overflow on a subscription account: after free quota refuses on every account, retry with the account's credits; the session's bound account first, then accounts whose credit is known available, then unknown ones; a fresh "unavailable" answer skips the account | proxy auth conductor and the executor for that upstream | 1 | `supply/credit.OverflowOrder` |
| Cool-down after a credit refusal: the refusal's own date, else the allowance's refresh, else a recheck interval | proxy auth manager (`creditExhaustedWait`) | 1 | `supply/credit.ExhaustedWait` |
| Pricing served usage for the owner slowdown, forecast history and consumer budgets | proxy `ownerslow.go`, `history.go`, `budget.go` | 1 | callers of `price`; `supply/reserve`, `supply/forecast` and `supply/budget` already take priced amounts |
| Prepaid credit keys pooled as members rather than a last resort; a spent key refuses, is benched and the run retries elsewhere | harness pooled credit accounts and credential pool | 2 | `demand.Selector`: a key with a `Credit` window ranks by its standing, not as paid |
| Overage credits keep a subscription account serving past its spent windows; only their running out benches it | harness credential pool | 2 | `demand` bench rules |
| Paid stage after the pool: move on only on a spent-capacity refusal, the supplier's own refusals included, and only with a minimum budget left; carry the checkpoint and the budget across; run a cheaper model on the paid stage | build service on the harness fallback chain | 2 | `demand.CanFallback`, ported, plus `demand.OrderStages` and `demand.Affordable` |
| Session board: credit keys are left out of the pool's run-out and of the account a new session would land on; a client's own prompt to switch to paid credits counts as account trouble that moves the session to the supplier | Gate Inbox proxy routing | 2 | `quota.PoolReport.Credit`, so a client can count lapsing credit; the prompt handling stays private |

## The method

### Expiring allowance, paced to its refresh

An allowance `A` refreshes every period and its unused part is lost, as a subscription's budget
window is. Only new sessions can be steered onto a key, so a shortfall found late cannot be made
up. Finishing early on a credit key costs nothing, because the hard cap below moves its sessions on
before any request fails. Placement therefore paces a `Credit` window to finish a lead share `λ` of
the remaining time ahead of its refresh:

```text
pace = (target - used) * capacity / max(λ * (refresh - now), 1 minute)
```

`capacity` is the allowance in requests: `A` over the learned credits per request, or over a prior
before the first charge. Credit keys whose residual pace (pace less committed burn) is positive
take all of their tier's new sessions, shared by that residual: their credit would lapse, while a
subscription in the same tier loses nothing by waiting. A credit window drains only on what its bound sessions
are still expected to send, about one decay constant of their burn. All of this is in
`supply/place` today; C4 proves it matches the proxy.

The period is calendar months: a refresh day and clock time, with the day clamped to the month's
length, or an anchor instant repeated monthly. Use counted in a period resets only when that period
ends. An edit that moves the refresh date carries the use into the new period, and so does a clock
that steps backwards.

### Hard cap with in-flight reservation

A request on a credit key must never fail on an empty key or fall through to billing. Each routed
request holds a reservation `R` until its usage arrives, and the key admits a request only while

```text
used + inFlight + R + M <= A
R = max(largest request charged so far, prior reservation)
M = max(margin share * A, R)
```

Admission and reservation are one step under the ledger's lock, so concurrent requests cannot
together pass a check that only one of them fits. A reservation with no charge lapses after a
fixed time. A charge releases the request's own reservation (matched by holder and request id,
else the holder's oldest, else the oldest), prices the usage, and learns the cost per request: the
mean of the first charges, then an exponentially weighted average with a floor on its weight. A
success with no usage is charged its reservation and a failure with none is charged nothing, so
missing usage can only under-spend.

Use is the sum of what every replica persisted this period plus this process's own unpersisted use.
Each process persists only its own row, so overlapping processes add up instead of hiding each
other, and a stored total lower than one already seen is a stale read that never lowers use.

### Pricing

Usage is priced at a per-model rate: per million units of uncached input, output, cache reads and
cache writes by lifetime class. On top of that rate:

- a prompt past the model's length threshold uses the long rates, never lower than the base ones;
- priority serving uses its own input and output rates, or a default multiple of the base; a long
  prompt raises them in proportion, the cache rates scale with them, and priority never costs less
  than normal serving;
- a regional option multiplies every category;
- each tool call adds a fixed price.

The multiples and the per-call price are inputs. An unpriced model is charged at least the
caller's floor and at least the highest known rate in every category, so a missing entry can only
under-spend. A model id matches the longest table id that prefixes it at a separator, and the
caller normalizes ids. The module ships no prices.

### Price-aware choice between credit and subscription

Today the proxy orders capacity by tier, which an operator sets per group, and inside a tier the
lapse rule above sends new sessions to a credit key behind its pace. The generic rule prices the
next request on each placeable candidate `a` at its marginal cost:

```text
cost(a) = 0          a Budget or Credit window would lapse unused at the current burn
                     (residual pace > 0): the request uses capacity that is otherwise lost
        = V_a / K_a  a subscription on pace: its window value over its capacity in requests
        = p_a * r_a  a credit key on pace: the price of a credit times the credits per request
        = list price a metered key, or overage on a spent subscription, per request
```

`V_a` is the value of one account-window, which `forecast.FitWindowValue` fits from what fills it,
and `p_a` is what the caller paid per credit. Inside the best placeable tier, placement prefers
the lowest cost: lapsing capacity goes first, ties keep the existing sampling by residual pace, and
a subscription on pace beats a credit key on pace only where it is cheaper. Tiers stay the
operator's order, so an operator who wants price to decide between a credit key and subscriptions
puts them in one tier. The hard cap and the reservation still decide last. This is new behaviour,
so it lands behind an option whose zero value reproduces the proxy.

### Paid stages on the demand side

A client's chain of stages runs free destinations first and paid ones last, and moves on only on a
failure of the credential, never of the work (`demand.CanFallback`). The credit rules add:

1. **Order.** Spending credit that would lapse unspent costs nothing more than leaving it, so a
   prepaid key ranks with free capacity by its standing, with room before near its limit. The
   harness pools such keys as members for this reason rather than keeping them for last. Billed
   stages come after, cheapest first by expected cost: unit price times the work's estimated units
   (`plan.EstimateUnits`). A caller that accepts a cheaper model on a billed stage passes that stage
   once per model, and the order tries the cheaper one first.
2. **Budget.** A billed stage is entered only while the run's budget less what it has spent covers
   a minimum worth starting, and the stage's cap is what is left.
3. **Refusals.** A supplier's own spent-capacity refusals count as rate limits, so they move on. A
   prepaid key that refuses for an empty balance is benched, until its refresh when the caller
   knows it. An account whose overage still serves past its spent windows is not benched.

On the supplier side, paid overflow on subscription accounts has an order of its own: the
session's bound account, to keep its cache, then accounts whose credit is known available, then
unknown ones, ties by id. An account whose "unavailable" answer is still fresh is skipped.

## Target packages and API

Two new packages and small additions to three existing ones. Signatures may change in their port,
and the PR that changes one updates this section.

```text
github.com/usestring/headroom-routing
├── price/            shared: rates, usage, the price of a request (new)
├── quota/            PoolReport gains a credit section
├── supply/credit/    allowance, ledger, overflow order, refusal wait (new)
├── supply/place/     price-aware option
└── demand/           paid-stage order and budget gate; prepaid keys rank by standing
```

`price` imports only the standard library. `supply/...` and `demand/...` may import it, and still
never import each other.

### price

```go
type Rate struct {
	Input, Output, CacheRead       float64
	WriteShort, WriteLong          float64 // cache writes by lifetime class
	LongThreshold                  float64 // prompt units; 0 turns long rates off
	LongInput, LongOutput          float64
	LongRead, LongWriteShort       float64
	LongWriteLong                  float64
	PriorityInput, PriorityOutput  float64
}
type Usage struct {
	Uncached, CacheRead, WriteShort, WriteLong, Output, Calls int64
	Priority, Regional                                        bool
}
type Terms struct {
	PriorityMultiple float64 // an unset priority rate is this multiple of the base
	RegionalMultiple float64
	PerCall          float64
}
type Prices struct {
	Input, Output, CacheRead, WriteShort, WriteLong float64 // per million units, adjusted
}
func (r Rate) Prices(u Usage, t Terms) Prices
func Cost(p Prices, u Usage, t Terms) float64
func (u Usage) Empty() bool
func NewTable(rates map[string]Rate, floor Rate, t Terms, normalize func(string) string) Table
func (t Table) Lookup(model string) (r Rate, known bool)
func (t Table) Unpriced() Rate
```

`NewTable` takes the `Terms` because the unpriced rate's priority rates are at least the priority
multiple of its base rates. `Unpriced` is the floor raised to the highest rate in the table in every
category; its priority rates are also at least the highest priority or long rate the floor or any
entry sets, and it has no long threshold. Every table id also prices the longer ids it prefixes at
a `-`; there is no exact-only entry.

Zero values are neutral. A `PriorityMultiple` of 0 prices priority as normal serving, since priority
never costs less than normal. A `RegionalMultiple` of 0 or less leaves prices unchanged. A nil
`normalize`, and a zero `Table`, use model ids as given.

### supply/credit

```go
type Allowance struct {
	Amount float64
	Day    int           // refresh day of the month, clamped to its length
	Clock  time.Duration // refresh time of day, UTC
	Anchor time.Time     // when set, the next refresh; later ones repeat monthly
}
func (a Allowance) Period(now time.Time) (start, end time.Time)

type Params struct {
	PriorReserve    float64       // credits held per request before any charge
	MarginShare     float64       // share of the allowance kept unused at the cap
	PriorPerRequest float64       // credits per request before the first charge
	ReserveTTL      time.Duration // an uncharged reservation lapses after this
	LearnRate       float64       // floor on the cost learner's weight
}
func NewLedger(p Params) *Ledger
func (l *Ledger) SetAllowances(a map[string]Allowance, stored map[UsageKey]float64, now time.Time)
func (l *Ledger) Allows(key string, now time.Time) bool
func (l *Ledger) CanEverAdmit(key string) bool
func (l *Ledger) TryReserve(key, holder, trace string, flags uint32, now time.Time) bool
func (l *Ledger) Charge(holder, trace string, cost func(flags uint32) (credits float64, ok bool),
	failed bool, now time.Time)
func (l *Ledger) Window(key string, now time.Time) (w quota.Window, capacity float64)
func (l *Ledger) RefreshAt(holder string, now time.Time) (time.Time, bool)
func (l *Ledger) Pending() []UsageRow
func (l *Ledger) Persisted(rows []UsageRow)
func (l *Ledger) Status(now time.Time) map[string]Status

type Overflow struct {
	Account   string
	Known     bool      // whether the account's credit availability has been learned
	Available bool      // what was learned
	At        time.Time // when it was learned
}
func OverflowOrder(cands []Overflow, bound string, fresh time.Duration, now time.Time) []string
func ExhaustedWait(retryAfter time.Duration, refresh time.Time, recheck time.Duration,
	now time.Time) time.Duration
```

`Charge` hands the reservation's flags back to the caller's `cost`, so a request's own options price
its usage, and `ok` false is a response with no usage. `Window` returns a `Credit` window and its
capacity in requests for `place.Candidate.Capacity`. A key with no allowance reads as full.

### Additions to existing packages

- `quota.PoolReport.Credit []CreditWindow`: each credit key's share left, its refresh and its
  capacity, so a client can count credit that lapses. Clients that ignore it are unaffected.
- `place.Candidate.UnitCost` and `place.Params.PriceAware`: the marginal cost rule above. Zero
  values keep today's tier-only order.
- `demand.Stage` gains `UnitPrice` and `Lapsing`; `demand.OrderStages(stages, units)` and
  `demand.Affordable(left, minimum)`. `Selector` ranks a `Key` whose standing has a `Credit` window
  by that standing instead of as paid; a `Key` without one stays paid. `Destination.Overage` keeps an
  `Account` whose spent windows still serve on overage eligible, as paid, and `Bench` holds a
  prepaid key refused for an empty balance until the refresh its `Attempt.ResetsAt` reports,
  within `MaxBench`.

## What stays private

- Every upstream adapter: response headers and usage endpoints, refusal bodies and their codes,
  which request options change the price, and how an upstream's meters map to windows.
- Prices: the rate table, its layering and overrides, what each credit cost, and window values.
- Identity and storage: key hashing and naming, sealed key storage, usage rows in the database, the
  sync loop that publishes keys and flushes rows, and the shared store of hints between replicas.
- Telemetry and management: traffic counters, metrics, the management API and the CLI.
- Measured constants: the prior reservation, margin, prior cost per request, reservation lifetime,
  learning rate and lead factor the proxy runs with. The module ships neutral defaults or none.

## Testing

Equivalence comes from random and recorded inputs, not from comparing live traffic, which may be
too thin to cover the cap and the period edges. Each port keeps a harness outside the
repository that drives the proxy's code and the module's on the same random event sequences
(allowances, reservations, charges, period rolls, replica rows, clock steps) and requires identical
results bit for bit. The arithmetic must keep the proxy's operation order for that to hold. Unit
tests in the repository use synthetic keys and rates only.

## Node DAG

C nodes follow the N nodes of the consolidation. Each is one PR and owns its files exclusively.

| Node | Scope | Files owned | Depends on |
| --- | --- | --- | --- |
| C0 | This design | `docs/design/credit-keys.md` | none |
| C1 | `price`: rates, terms, lookup, unpriced floor | `price/` | C0 |
| C2 | `supply/credit` allowance, period and ledger | `supply/credit/{doc,allowance,ledger}*.go` | C0 |
| C3 | `supply/credit` overflow order and refusal wait | `supply/credit/{overflow,wait}*.go` | C2 |
| C4 | Credit placement equivalence: the ported lead, behind-pace and drain rules against the proxy, fed by `Ledger.Window` | `supply/place/credit_test.go` | C2 |
| C5 | `demand` paid stages, budget gate and prepaid keys | `demand/{fallback,selector,demand}*.go` | C0 |
| C6 | `quota.PoolReport` credit section | `quota/advert.go` | C0 |
| C7 | Price-aware placement option | `supply/place/{place,placer,pace}*.go` | C4 |
| C8 | The proxy imports `price` and `supply/credit` with a side-by-side check, in the proxy-import stack. Its override-only model ids match exactly, which `price.Table` cannot express: the proxy keeps that layering, or `price` gains exact-only entries first | proxy repository | C1, C2, C3, C4 |
| C9 | Clients: the harness and the build service order paid stages through `demand`, and Gate Inbox reads the credit section | private repositories | C5, C6 |
| C10 | Next minor tag | none (release) | C1 to C7 |

```text
C0 ─┬─ C1 ─────────────┐
    ├─ C2 ─┬─ C3 ──────┤
    │      └─ C4 ─┬────┴─ C8
    │             └─ C7
    ├─ C5 ─┬─ C9
    └─ C6 ─┘
```

C10 follows C1 to C7. C1, C2, C5 and C6 can start at once. C8 waits for the ported nodes, and C7
is new behaviour that the proxy turns on only after C8's side-by-side check holds.

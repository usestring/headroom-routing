# Headroom routing

A Go module for sharing quota-limited subscriptions: deciding which account can take the next
piece of work, how much of each account to keep back, and which subscription an agent should
launch on so its short window is not overcommitted and its long window is not wasted at a reset.

The module is the general method, not an adapter for any upstream. Callers read their own quota
sources and pass abstract readings: each window with a kind, a share used, a reset and a length.
No package reads a clock, a network, a file or an environment variable; callers pass `now`, and
randomness comes in as a seed. Constants measured on a particular fleet are parameters. The module
has no dependencies outside the standard library.

## Install

```sh
go get github.com/usestring/headroom-routing@latest
```

It needs Go 1.24 or newer.

## Packages

| Package | What it decides |
| --- | --- |
| [`quota`](quota/) | The shared vocabulary: windows, readings, the policy a reading must meet, and how an account stands for new work (`Assess`). Also the pool and consumer-budget reports a supplier publishes. |
| [`supply`](supply/) | The supplier's side. The root recommends one-off reset offers; [`place`](supply/place/) places sessions and keeps the session ledger, [`reserve`](supply/reserve/) protects owners' capacity, [`forecast`](supply/forecast/) forecasts use and pool capacity, [`budget`](supply/budget/) caps consumers, and [`poll`](supply/poll/) schedules quota reads. |
| [`supply/credit`](supply/credit/) | Spending prepaid credit: a key's allowance and its monthly refresh, a hard cap with in-flight reservations so no request fails on an empty key, the credit window placement paces to its refresh, the order to try paid overflow in, and how long to wait after a credit refusal. |
| [`price`](price/) | What a response's usage costs in the caller's unit of credit: per-model rates, long-prompt and priority-serving prices, and lookup by model id. It ships no prices. |
| [`demand`](demand/) | The consumer's side: ranking accounts by quota about to be lost, holding or launching work, choosing among destinations and falling back. [`plan`](demand/plan/) is the forecast planner, the reservation ledger and the cost estimate. |
| [`headroom`](headroom/) | The original API, kept as a deprecated facade over the packages above until v1. |

`supply` and `demand` both build on `quota` and never import each other.

### quota

```go
now := time.Now()
reading := quota.Reading{Account: "a", Windows: []quota.Window{
	{Name: "5h", Kind: quota.Burst, Used: 0.40, Length: 5 * time.Hour,
		ResetsAt: now.Add(2 * time.Hour), ObservedAt: now, BurnPerHour: math.NaN()},
	{Name: "7d", Kind: quota.Budget, Used: 0.20, Length: 7 * 24 * time.Hour,
		ResetsAt: now.Add(84 * time.Hour), ObservedAt: now, BurnPerHour: math.NaN()},
}}
st := quota.Assess(reading, now, quota.DefaultPolicy())
fmt.Println(st.Usable, st.Reason, st.Margin) // true ok 0.51
```

Shares run from 0 to 1. `DefaultPolicy` accepts a reading up to two minutes old and keeps a reserve
that tapers from 15% of a window just after its reset to 5% just before the next. Every window must
be read, fresh and clear of its reserve for the account to be usable. `Standing.Reason` says why
not: `unread`, `stale`, `limit`, `reserve`, `reserved_capacity`, `expired` or `invalid_options`.

### supply

```go
caps := budget.Caps{
	Windows:         []budget.Cap{{Name: "5h", Span: 5 * time.Hour, Limit: 0.65}},
	NewSessionShare: 0.9,
}
use := budget.Hourly{Start: now.Add(-3 * time.Hour), Units: []float64{0.2, 0.2, 0.2}}
r := budget.Check(caps, use, now, true)
fmt.Println(r.Allowed, r.Window, r.RetryAfter) // false 5h 2h4m31s
```

`budget.Check` holds a consumer to its caps over sliding spans: a request that would start a new
session stops at `NewSessionShare` of a cap, so work already running can finish. With several caps
reached it names the one that frees last, each wait first bounded by `RetryMin` and `RetryMax`.
`budget.Refresh` releases quota that would reset unused to the consumers held at a cap, net of the
pool's demand until each reset at a chosen quantile, and shares it max-min. Under the raise rule a
consumer at a cap is checked on `budget.Raise` of its caps and served from `budget.Seats`, the
accounts whose quota would otherwise reset unused; under the suspend rule `Spare.Lifts` lifts every
cap. The other supply packages follow the same shape: plain inputs, a `now`, and a plain result the
caller acts on and stores.

### demand

```go
standings := []quota.Standing{
	quota.Assess(soon, now, quota.DefaultPolicy()),
	quota.Assess(later, now, quota.DefaultPolicy()),
}
fmt.Println(demand.Rank(standings, now)) // the account whose quota is lost soonest first
```

`Rank` orders usable accounts by the headroom of their binding budget window over the squared
hours until it is lost, so quota that would otherwise expire unused is spent first. `Admit`
decides whether to hold or launch work, `Selector` spreads launches across destinations by smooth
weighted round-robin, and `CanFallback` says when a failure may move on to the next stage.

`demand/plan` plans in integer work units. `plan.Allocate` chooses a subscription for a launch by
searching a forecast of upcoming requests, and reserves the launch's estimated cost in a ledger
in the same state transition. The caller stores that state with a compare-and-swap on its revision.

## Command line

```sh
go install github.com/usestring/headroom-routing/cmd/headroom@latest
headroom quota --select < readings.json
```

`headroom quota` assesses each account and prints a JSON report. `--select` prints only the account
to use next and exits with status 75 when no account can take work, so a caller can tell "wait"
from a failed run (status 1). Input is `{ "accounts": [...] }`:

```json
{
  "accounts": [{
    "id": "laptop",
    "provider": "p",
    "windows": [
      { "name": "5h", "kind": "burst", "usedPercent": 40, "durationHours": 5,
        "observedAt": "2026-11-19T12:00:00Z", "resetsAt": "2026-11-19T14:00:00Z" },
      { "name": "7d", "kind": "budget", "usedPercent": 20, "durationHours": 168,
        "observedAt": "2026-11-19T12:00:00Z", "resetsAt": "2026-11-23T00:00:00Z" }
    ]
  }]
}
```

Each window states its `kind` (`burst`, `budget` or `credit`) and `durationHours`; nothing is
inferred from a name. `--require <window>` makes an account without that window unread,
`--reserve`, `--strict-reserve` and `--max-age-seconds` adjust the policy, and `--provider`,
`--preferred` and `--deprioritize` filter and order `--select` by provider label. Run
`headroom --help` for every option.

## Replay

```sh
go run ./cmd/headroom-replay
```

The replay runs synthetic workloads minute by minute under four policies: two that choose from
the latest reading alone, and two that allocate through `demand/plan` with a mean or a tail cost
estimate. It keeps real capacity apart from what the allocator sees, so readings arrive late and
agents spend only when they finish. It prints deterministic JSON. The results and their limits
are in [the replay notes](docs/replay.md).

## Conformance

[`conformance/`](conformance/) holds the decisions every implementation must make, as JSON:
account standing and ranking in `cases.json`, and the planner, ledger, allocation and cost
estimate in [`conformance/plan/`](conformance/plan/). `go test ./...` runs them all.

## Further reading

- [Theory](docs/theory.md): the planner's model, objective and guarantees.
- [Related algorithms](docs/related-algorithms.md): where the methods come from and how they differ.
- [Free-tier observations](docs/free-tier-observations.md): assessing a free tier without a quota reading.
- [Design](docs/design/go-consolidation.md): the package layout, the public API and what stays with callers.

## License

MIT

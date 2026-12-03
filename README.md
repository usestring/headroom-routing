# Headroom routing

A standalone reference implementation for choosing an agent's subscription without overcommitting
its five-hour quota or wasting quota at a weekly reset. It includes a deterministic planner and a
projected-spend ledger for running and idle agents.

The module has no runtime dependencies. It is an executable theory with scenario tests, rather than
a production allocator: provider adapters, persistence, atomic transactions, and measured cost
estimates belong in the application that uses it. The exact planner is intended for small forecasts
and for evaluating cheaper routing policies. An optional beam planner provides bounded forecast
search and explicitly reports when its result is approximate.

## How this approach compares

Subscription quota is a form of expiring inventory: jobs consume a finite balance, unused units
disappear at reset, and the balance then renews. Headroom combines capacity protection, expiry-waste
reduction, and accounting for work already committed. These mechanisms have established precedents;
the library adapts them to overlapping five-hour and weekly limits across several accounts.

| Approach | What carries over | How Headroom differs |
| --- | --- | --- |
| [Critical-level inventory rationing, Topkis (1968)](https://doi.org/10.1287/mnsc.15.3.160) | Ordinary demand must leave a protected stock level for more important demand. | The reserve admission rule maps directly: `sessionReserve` and `weeklyReserve` protect capacity that only requests with `useReservedCapacity: true` can consume. Callers choose the levels; Headroom does not calculate optimal thresholds from demand and shortage costs. |
| [Littlewood's rule and airline capacity protection](https://en.wikipedia.org/wiki/Littlewood%27s_rule) | Keep some expiring capacity available for more valuable future demand. | Headroom supports protection levels, but does not implement Littlewood's reserve-sizing formula. It minimizes predicted blocked requests before waste, rather than maximizing expected revenue, and has no input for relative service values or a distribution of future sensitive demand. |
| First-expiry allocation | Spend resources nearer expiry to reduce waste. | The forecast planner can choose later-expiring capacity to preserve an upcoming job's fit. The replay includes a strict earliest-expiry baseline for comparison. |
| [Token-bucket rate limiting](https://www.rfc-editor.org/rfc/rfc2697.html) | Admit work only when capacity permits it. | Headroom models full renewal at reset rather than incremental refill. It also chooses among accounts and holds estimated spend for running or idle jobs; it does not implement RFC 2697's packet-metering algorithm. |

For example, suppose an early-expiring account has 10 units left and a later account has 4.
A 4-unit job arrives before a 10-unit job, with no reset between them. Strict earliest-expiry
routing uses the early account first and leaves neither able to fit the larger job. Given that
forecast, Headroom can route the small job to the later account and serve both.

The JavaScript planner uses memoized dynamic programming to search feasible assignments under its
stated objective; beam planning approximates that search when it prunes. Both use a shared ledger
so accepted work reduces available capacity before a new usage report arrives. The planner serves
a request whenever it fits the admission rules; sensitive requests get access to reserves but
retain the same blocked-request penalty as ordinary requests.

The smaller Go API uses a `headroom / hoursUntilReset^2` ranking heuristic. It neither searches a
forecast nor maintains the ledger. The inverse-square weighting has no optimality claim from the
inventory or revenue-management results above.

The Go and JavaScript quota layers share a policy defined by the
[conformance fixtures](conformance/README.md). Both `go test ./...` and `npm test` verify
the same admission and ranking decisions.

Automatic reserve sizing from aggregate sensitive demand and relative service value is not
implemented. The [detailed comparison and code map](docs/related-algorithms.md) explains the
assumptions, limiting cases, and sources behind these relationships.

## Free tiers without a quota reading

`assessFreeTier` (JavaScript) and `headroom.AssessFreeTier` (Go) retain observed availability and
recovery bounds when remaining quota is unknown. A free success does not become 100% headroom
or an assumed five-hour/daily reset. See the [availability and recovery example](docs/free-tier-observations.md).

## Quota headroom from provider readings

`calculateHeadroom` turns provider quota readings, given as percent used plus observation and reset
times, into headroom for each account and each window. `rankAccounts` orders the usable accounts for
the next job. The planner above works on integer units; this layer works directly on the percentages
that coding-agent subscriptions report.

```sh
npx @usestring/headroom-routing quota --select < readings.json
```

`--select` prints the best account as JSON and exits with status 75 when no account can take work.
Without it, the command prints the full report. Run `npx @usestring/headroom-routing --help` for
every option.

Input is `{ "accounts": QuotaAccount[] }`:

```json
{
  "accounts": [{
    "id": "laptop-codex",
    "provider": "codex",
    "scope": "local",
    "status": "ok",
    "windows": [
      { "name": "five_hour", "label": "5h", "usedPercent": 40, "durationHours": 5,
        "observedAt": "2026-11-19T12:00:00Z", "resetsAt": "2026-11-19T14:00:00Z" },
      { "name": "weekly", "label": "weekly", "usedPercent": 20, "durationHours": 168,
        "observedAt": "2026-11-19T12:00:00Z", "resetsAt": "2026-11-23T00:00:00Z" }
    ]
  }]
}
```

The command also accepts a quota report with `sources` and `resetTimeline` arrays, plus an optional
`fleet` group of the same shape. `accountsFromQuotaReport` converts that shape for library callers.

Each window reports:

- `remainingPercent`: allowance left now, floored at zero when usage runs over.
- `availablePercent`: allowance left after the reserve. For a known window duration the reserve
  tapers from 15% to 5% as reset approaches. Windows without a known duration use 10%.
  Set `reservePercent` (`--reserve`) to use a fixed percentage for every window.
- `projectedUnusedPercent`: estimated allowance still unused at reset if the current pace continues,
  or `null` when there is no basis for an estimate. `burnBasis` records whether the pace was
  measured (`burnPercentPerHour`) or derived from average use since the window opened.

An account takes the lowest value across its windows. Claude needs both a five-hour and an
account-wide weekly window. An unused window with a known duration and no reset timestamp has
its full period ahead of it. A reading older than two minutes, dated more than five seconds in
the future, or past its reset cannot authorize work. With `strictReserve: false`
(`--strict-reserve false`), an account inside the reserve stays usable at lower priority until
it exhausts its allowance.

Ranking scores each weekly or monthly window by spare allowance divided by the squared hours until
reset, then takes the account's lowest score. The account whose allowance would expire soonest
goes first. The Go score below uses the same inverse-square shape; neither has an optimality claim.

Pass `resetOffers` (`--reset-offers file.json`) to evaluate expiring one-off quota resets. The
report then recommends the earliest eligible offer once ordinary quota is exhausted. It also
recommends an offer in its final week when the current pace would run out of weekly allowance after
the offer expires but before the automatic refill. Recommendations never change the observed
headroom; the provider's next reading shows the effect of a redemption.

Freshness is checked against the observation time supplied with each window. These readings are
estimates: they cannot reserve capacity or guarantee that a provider will accept work.

## Run locally

Requires Node.js 22 or newer. No install is needed:

```sh
npm run build
npm test
npm run evaluate
```

The same runtime tests can run with `bun test ./tests/`. Type declarations are included; a type
smoke check is `tsc --noEmit --strict --target es2020 --module es2020 --moduleResolution node tests/type-contract.ts`.

## Import the module

```sh
npm install @usestring/headroom-routing
```

```js
import { createRoutingState, allocateAgent, estimateAgentUnits } from "@usestring/headroom-routing";

const subscriptions = [{
  id: "account-a",
  sessionCapacity: 100,
  sessionRemaining: 50,
  sessionResetAt: 300,
  sessionBuffer: 10,
  sessionReserve: 20,
  weeklyCapacity: 1000,
  weeklyRemaining: 500,
  weeklyResetAt: 10080
}];

const state = createRoutingState({ subscriptions });
const estimate = estimateAgentUnits([10, 10, 10, 10, 20]);
const allocation = allocateAgent(state, {
  id: "agent-1",
  at: 0,
  estimatedUnits: estimate.units,
  spendAt: 60,
  expectedRevision: state.revision
});
// Commit allocation.state using a transaction or compare-and-swap before launching.
```

The package ships ESM and TypeScript declarations. Releases publish to npm from
`.github/workflows/publish.yml` whenever the `version` in `package.json` changes on `main`, with
npm provenance attached. The API is pre-1.0, so a minor version may change it.

## Allocation rule

```text
admissible headroom = reported remaining
                   - projected unreported agent spend
                   - safety buffer
                   - protected capacity (ordinary work only)
```

A launch reserves its entire estimated cost immediately, even if the agent stays idle. It must fit
within both the session and weekly windows. For 50 units remaining, a 10-unit buffer, and a 10-unit
agent estimate, four agents may launch against an unchanged provider snapshot when no protected
capacity is configured. With `sessionReserve: 20`, two ordinary agents may launch, leaving two
more launches for sensitive work.

Optional `sessionReserve` and `weeklyReserve` protect integer work units on each subscription.
Both default to zero. Ordinary requests must leave that capacity untouched; trusted callers can
pass `useReservedCapacity: true` to `allocateAgent` or a forecast request to use it. Safety buffers
still apply to every request. Each reserve plus its buffer must fit its window's total capacity.
The example above allocates ordinary work; add the access flag only for a sensitive service.

Reserves are floors on remaining capacity, renewed at every reset. They are not separate balances:
all launches share the same spend ledger, and protected work reduces the headroom for later work.
Reserves may expire unused, and sensitive requests can exhaust their available capacity. They do
not preempt running work or change the planner's equal weighting of admitted request classes.
The application must authorize the flag and preserve reserve settings when applying snapshots.

Other use-case controls already include per-window safety buffers, compatibility restrictions
(`allowedIds`), outages (`availableAt`/`enabled`), expected spend timing (`spendAt`), exact or beam
planning, and cost-estimator options. [The theory](docs/theory.md) describes their assumptions.

Optional `spendAt` describes when a forecast job is expected to spend its cost. Its full reservation
survives intervening resets, and only spend before weekly expiry counts toward using that quota.
Omitting it retains the immediate-charge forecast. Expected times never release actual ledger debt.

Optional `expiresAt` is a fixed subscription expiration, in the same integer-minute time scale as
the reset timestamps. Remaining quota is lost at that deadline and never replenished afterward.
For example, `expiresAt: 60` prevents admissions and expected spend at minute 60 or later, even if
a quota reset falls at the same time. Resets before expiration still replenish normally. Unused
quota at expiration contributes to `expiredWeeklyUnits` and the earlier-expiry preference. Omit
`expiresAt` for a subscription that continues renewing. The horizon must cover each account's next
weekly reset or fixed expiration, whichever comes first.

Among accounts that fit, the reference planner minimizes predicted unserved requests first, weekly
waste second, and five-hour concentration afterward. When weekly waste ties, it prefers quota that
expires earlier. It returns a null selection and a possible retry time when nothing fits.

`recordSpend` moves measured usage from future estimates into pending charges. `acknowledgeCharges`
removes pending debt only when the corresponding snapshot includes it. `completeAgent` releases
unused estimates after final spend is accounted for; it retains pending charges. Ongoing projected
work survives a quota reset. `reviseFutureSpend` allows estimates to change.

`allocateAgent` returns the decision and reservation in one immutable state transition. Retrying an
accepted agent id returns `already_reserved`; a waiting id can retry after capacity becomes available.
An outdated `expectedRevision` is rejected when the function receives the current state. The caller
must commit the returned state with a transaction or compare-and-swap in shared storage **before**
launching. These helpers cannot prevent two processes from both committing states derived from
the same old revision. Retries must not start a second agent.

`applyUsageSnapshot` updates remaining capacity and explicitly acknowledged charges together. It
rejects older observations, conflicting readings at the same time, and acknowledgments of newly
spent work against a reused observation. A reported aggregate usage change alone does not identify
which agent's spend was incorporated. Attribution must come from the application's accounting.

## Agent-cost uncertainty

`estimateAgentUnits` uses completed-agent costs known at allocation time. With no history it uses an
explicit assumption, 10 units by default. During cold start it retains the larger of that assumption
and the observed maximum. After five samples it uses the nearest-rank 90th percentile over the last
50 samples, or an explicitly selected rounded-up mean. These defaults are hypotheses, not calibrated
safety recommendations. Keep histories separate for different models and job classes.

The estimate and session buffer cover different uncertainties. An estimate reserves for a plausible
agent cost; the buffer leaves pool capacity for cost errors, reporting lag, and untracked work.
Neither guarantees against arbitrarily expensive agents or unseen external usage. Higher estimates
can avoid failed launches while also holding work unnecessarily when jobs are cheaper than expected.

## Deterministic replay

`npm run evaluate` prints JSON comparisons against snapshot-only earliest-expiry and headroom
policies. Nine synthetic scenarios cover idle bursts, expensive cost tails, weekly expiry, sustained
demand through staggered resets, unseen cost outliers, external usage, overreservation, and idle work crossing weekly and session resets. Both baseline policies
respect the same buffers; their omitted reservation tally isolates delayed-accounting effects.

The allocator sees only snapshots and completed cost history available at each launch. Actual costs
are charged later in a separate simulated provider state. Held launches and upstream quota blocks
are reported separately. A held launch is attempted once; replay does not model a retry queue.
Observed results and limitations are in [the replay notes](docs/replay.md).

## Go headroom score

The `headroom` Go package (`github.com/usestring/headroom-routing/headroom`) is a smaller,
stateless rule for ranking accounts from one provider reading each. It works on utilization
percentages, keeps no reservation ledger, and plans no forecast.

```go
now := time.Now()
current := headroom.Assess(currentUsage, now)
st := headroom.Assess(headroom.Usage{ObservedAt: readAt, Windows: windows}, now)
if st.Usable && headroom.WorthSwitching(current.Score, st.Score) {
	// move the session to this account
}
```

What leaving an account loses is weekly quota that resets before it is spent, so each account
scores its weekly headroom weighted by how soon that headroom expires:

```text
ceiling  = 95 - 10 × (time to reset ÷ period)        85 just after a reset, 95 just before
headroom = ceiling - utilization                      percentage points
score    = headroom ÷ (hours to the weekly reset)²    hours floored at 15 minutes
```

Squaring the hours lets the quota closest to being lost win: 40 points left two hours from a reset
scores 10, while 80 points left three days out scores about 0.015. Every window must be under its
ceiling for an account to be usable, but only weekly windows score; the five-hour window refills
all day, so it can shut an account but never ranks one. With several weekly windows the lowest
score counts. A reading older than two minutes, missing the `five_hour` or `seven_day` window, or
with an unknown utilization is not usable, and `Standing.Reason` says why. A running session moves
only to an account scoring at least 1.5 times higher (`WorthSwitching`), since a move costs a
restart and the prompt cache.

Run its tests with `go test ./...`.

For a subscription with a fixed end, set `Usage.ExpiresAt`. The scorer uses the earlier of that
deadline and each window's reset for urgency and reserve tapering. `Standing.ResetsAt` reports
that effective deadline. At or after expiration the account is unusable with reason `"expired"`;
a zero `ExpiresAt` retains recurring-window behavior.

For service-specific capacity protection, use `AssessWithOptions` while existing `Assess` calls
retain their behavior:

```go
options := headroom.Options{
    ReservedCapacity: map[string]float64{
        headroom.FiveHour: 20,
        headroom.SevenDay: 10,
    },
    UseReservedCapacity: false,
}
ordinary := headroom.AssessWithOptions(currentUsage, now, options)
options.UseReservedCapacity = true // only after the application authorizes sensitive work
sensitive := headroom.AssessWithOptions(currentUsage, now, options)
```

Go reserves use percentage points, not the JavaScript planner's work units. They reduce each
window's headroom in addition to the safety margin in `Ceiling`; only weekly windows affect the
score. A protected boundary returns `Reason: "reserved_capacity"`. Nonfinite/out-of-range values
or reserve names absent from the reading return `"invalid_options"`, even for sensitive work.
This stateless score still cannot reserve a launch's cost or coordinate concurrent callers.

Use `headroom.RecommendReset(now, provider, readings, offers)` to evaluate one-use offers in Go.
Pass all compatible account readings for that provider, keyed by billing account ID. Include an
empty `Usage` for any compatible account whose quota is unread. The function picks the earliest
eligible offer after confirmed exhaustion, or when redeeming before the deadline would cover a
gap before an account's refill. It checks the Go scorer's admission rules against the offer's
scope and estimates exhaustion from average weekly use. Apply a fresh provider reading after
redemption to verify available headroom.

## Scope and limits

All capacities use comparable integer work units; an average agent cost is an explicit assumption.
The window model fully replenishes at observed resets and then repeats every five hours or seven
days. Sliding windows and windows activated by first use require different state transitions.
The planner assumes one work unit charges both windows equally.

A deterministic choice is not a guarantee about unknown future demand. Forecast and estimate
quality determine how useful its predictions are. The default exact search is bounded to 50,000 states
and fails explicitly when the bound is exceeded. For larger forecasts, choose `planner: "beam"`
and `beamWidth` (1..256, default 32). It evaluates every current candidate while pruning suffix
states to that width. Results include `planner` and `optimal`; any beam pruning reports
`optimal: false`. Bounded search can miss future request fits and is tested with an explicit
counterexample. Both modes require every admitted estimate to fit both buffered quota windows.

Read [the full theory and OSS comparison](docs/theory.md) for the objective, timing semantics,
reservation reconciliation, scenario expectations, and integration requirements.

## License

MIT. Copyright (c) 2026 Relativity Labs Inc.

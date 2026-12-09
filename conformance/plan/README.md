# Planner, ledger, allocation and cost fixtures

These fixtures state what the forecast planner, the reservation ledger, allocation and the cost
estimate must do. Every port of `demand/plan` runs them. The JavaScript reference in `src/`
generates them, so they cannot drift from it:

```sh
node conformance/plan/generate.mjs    # rewrite the files after changing src/ or a case
npm test                              # tests/fixtures.test.mjs fails while any file is stale
```

`tests/fixtures.test.mjs` checks that each file is byte for byte what the generator writes, and
replays every case from the parsed file through `src/`, the way another language's runner reads
it. Never edit a fixture by hand while the generator exists. Change the case in `generate.mjs`
or the reference, then regenerate. Once the JavaScript is removed, `generate.mjs` goes with it
and these files become the hand-maintained spec.

| File | Cases | Exercises |
| --- | --- | --- |
| `planner.json` | Named planning problems, mostly restating `tests/model`, `planning`, `expiration` and `protected-capacity` | `Select` |
| `planner-seeded.json` | 40 seeded three-subscription fleets, each under the exact planner, an unpruned beam and a width-one beam | `Select` |
| `scores.json` | Pairs of scores | `CompareScores` |
| `ledger.json` | Operation sequences from an empty ledger | `Ledger` methods |
| `allocation.json` | Operation sequences on a routing state | `NewState`, `Allocate`, `ApplySnapshot` |
| `cost.json` | Completed-agent cost histories | `EstimateUnits` |

## File shape

```json
{
  "generated": "node conformance/plan/generate.mjs; do not edit by hand",
  "kind": "planner",
  "windows": { "session": { "kind": "burst", "length": 300 }, "weekly": { "kind": "budget", "length": 10080 } },
  "cases": [ ... ]
}
```

`kind` is one of `planner`, `scores`, `ledger`, `allocation` or `cost`. Field names are the
reference's own. The reference calls its two windows `session` and `weekly` and fixes their
lengths. `windows` gives each one's kind and length in minutes, so a runner maps `session*`
fields to the burst window and `weekly*` fields to the budget window and sets each window's
length from here. Times are integer minutes and quantities are integer work units.

Every case has a `name`, unique in its file, and a `why`. A runner may not special-case a name.

### planner

```json
{ "name": "...", "why": "...", "input": { "subscriptions": [...], "requests": [...] }, "want": { ... } }
```

`want` is the selection, or `{ "error": "<message>" }` when the reference rejects the input.

### scores

```json
{ "name": "...", "why": "...", "a": { ...score }, "b": { ...score }, "want": -1 }
```

`want` is the sign of comparing `a` with `b`: `-1` when `a` is better (lower), `1` when `b` is,
`0` when they tie.

### ledger and allocation

```json
{ "name": "...", "why": "...", "steps": [{ "op": "reserve", "input": { ... }, "want": { ... } }] }
```

Each step runs against the result of the last step that succeeded. A ledger case starts from an
empty ledger, and an allocation case starts with a `create` step. A step whose `want` is
`{ "error": "<message>" }` must fail and leaves the ledger or state unchanged.

| Ledger op | `input` | Go | `want` |
| --- | --- | --- | --- |
| `reserve` | `id`, `subscriptionId`, `estimatedUnits` | `Ledger.Reserve` | `{ ledger }` |
| `recordSpend` | `id`, `agentId`, `spentUnits`, `sessionResetAt`, `weeklyResetAt` | `Ledger.RecordSpend` | `{ ledger }` |
| `revise` | `agentId`, `futureUnits` | `Ledger.ReviseFutureSpend` | `{ ledger }` |
| `complete` | `agentId` | `Ledger.Complete` | `{ ledger }` |
| `acknowledge` | `session`, `weekly`: charge ids, either optional | `Ledger.Acknowledge(burst, budget)` | `{ ledger }` |
| `projectedSpend` | `subscription` | `Ledger.ProjectedSpend` | `{ futureUnits, sessionUnits, weeklyUnits }` |

| Allocation op | `input` | Go | `want` |
| --- | --- | --- | --- |
| `create` | `subscriptions`, optional `ledger` and `observedAt` | `NewState` | `{ state }` |
| `allocate` | the allocation | `Allocate` | `{ status, selectedId, decision, state }` |
| `snapshot` | `subscriptions`, `observedAt`, `expectedRevision`, optional `includedCharges: { session, weekly }` | `ApplySnapshot` | `{ state }` |
| `recordSpend`, `complete` | as the ledger ops | the ledger op on `state.ledger`, then `revision + 1` | `{ state }` |

The last row is how a caller commits its own ledger write: through the same compare-and-swap as
an allocation, so the revision advances by one. `decision` is a planner selection, or `null` for
`already_reserved`.

### cost

```json
{ "name": "...", "why": "...", "history": [10, 20], "options": { "mode": "mean" }, "want": { ... } }
```

`want` is `{ units, sampleCount, source, mode }` or `{ "error": "<message>" }`.

## Field names

| Reference | Go (`demand/plan`) |
| --- | --- |
| `session{Capacity,Remaining,ResetAt,Buffer,Reserve}` | `Subscription.Burst.{Capacity,Remaining,ResetAt,Buffer,Reserve}`; `Length` from `windows.session` |
| `weekly{Capacity,Remaining,ResetAt,Buffer,Reserve}` | `Subscription.Budget.*`; `Length` from `windows.weekly` |
| `enabled: false` | `Disabled: true` |
| `availableAt` | `AvailableAt` |
| `expiresAt` (absent: none) | `ExpiresAt` (nil: none) |
| cost `quantile` (absent: 0.9) | `EstimateOptions.Quantile` (nil: 0.9) |
| request `useReservedCapacity` | `Request.UseReserved`, `Allocation.UseReserved` |
| request `allowedIds` | `AllowedIDs` |
| allocation `forecast` | `Allocation.Forecast` |
| snapshot `includedCharges.session`, `.weekly` | `Snapshot.BurstCharges`, `.BudgetCharges` |
| score `blockedRequests`, `expiredWeeklyUnits`, `earlyExpiryUnitMinutes`, `sessionExposure`, `admissionPressure` | `BlockedRequests`, `ExpiredBudgetUnits`, `EarlyExpiryUnitMinutes`, `BurstExposure`, `AdmissionPressure` |
| selection `projectedHeadroom[].sessionRemaining`, `.weeklyRemaining` | `Projected[].BurstRemaining`, `.BudgetRemaining` |
| selection `selectedId: null`, `retryAt: null`, `plan` entry `null` | `SelectedID: ""`, `RetryAt: -1`, `Plan` entry `""` |
| selection `reason` (`selected`, `no_capacity`) | implied by `SelectedID` |
| charge `session{ResetAt,Included}`, `weekly{ResetAt,Included}` | `Charge.Burst{ResetAt,Included}`, `Charge.Budget{ResetAt,Included}` |
| `projectedSpend` `futureUnits`, `sessionUnits`, `weeklyUnits` | `ProjectedSpend` results `future`, `burst`, `budget` |

### Absent fields

An absent field takes the reference's default. A runner leaves it at Go's zero value, which
`demand/plan` takes to mean the same default. `expiresAt` and the cost `quantile` are pointers in
Go because 0 is a meaningful value for both.

| Field | Default |
| --- | --- |
| `now` | 0 |
| `horizon` | the latest, over subscriptions, of whichever comes first: the next budget reset or the expiration; at least `now + 1` |
| `maxStates` | 50000 |
| `planner` | `exact` |
| `beamWidth` | 32 |
| `ledger` | empty |
| `availableAt` | `now`: no outage |
| `expiresAt` | none |
| buffers and reserves | 0 |
| `spendAt` | the request's `at` |
| `allowedIds` | every subscription. An empty list admits none, so a runner keeps absent and empty apart. |
| cost `defaultUnits`, `mode`, `quantile`, `minimumSamples`, `maxSamples` | 10, `quantile`, 0.9, 5, 50 |

Every input is one a typed port can express. The reference's rejections of fractional, infinite
or non-numeric values and of non-boolean flags have no fixtures, because Go's types rule them
out. Fixtures never set `maxStates`, `beamWidth`, `horizon` or a cost option other than
`quantile` to 0, because Go's zero value means the default there.

## What is fixed

Every field of `want` is fixed, except:

- `exploredStates` measures search effort and is informative. A port may search differently. The
  `maxStates` limit is pinned only by a case far from its boundary.
- `sessionExposure` and `admissionPressure` are fractional. Compare them within
  `1e-9 × max(1, |want|)`. Every other number is exact.
- An error's message is informative. The fixed part is that the operation fails.

The seeded fleets use a linear congruential generator, seed 73, defined in `generate.mjs`. The
fixture records each drawn input, so a runner never needs the generator.

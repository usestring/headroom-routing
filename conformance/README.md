# Conformance fixtures

One policy, two implementations. These fixtures are the canonical statement of what
`headroom` (Go) and `src/quota.mjs` (JS) must agree on; neither implementation is canonical
on its own. If they disagree about a case here, the case or the implementation is wrong —
not "the other language's behaviour".

## What is fixed, and what is not

The contract is the **decision**, not the arithmetic:

| Field | Meaning | Fixed? |
| --- | --- | --- |
| `usable` | the account may take a launch now | yes |
| `reason` | the canonical vocabulary below | yes |
| `rank` | the order `Rank`/`rankAccounts` returns | yes |
| `score`, `headroom`, `margin`, `remainingPercent` | the numbers | **no** |

Scores are not fixtures. The two implementations compute them with different formulas today
(a deliberate conservation reserve in Go, a flat percentage in JS), and pinning the arithmetic
would freeze that difference instead of removing it. Ordering is what callers act on, so
ordering is what the fixtures assert. A future change that converges the formulas may add
numeric assertions; it must not weaken the ordering ones.

## Case shape

`cases.json` is an array of cases:

```json
{
  "name": "weekly-window-inside-its-reserve",
  "why": "one sentence on the behaviour this pins",
  "now": "2026-11-29T18:05:00Z",
  "accounts": [
    {
      "id": "account-a",
      "expiresAt": "2026-12-09T00:00:00Z",
      "observedAt": "2026-11-29T18:04:00Z",
      "windows": {
        "five_hour": { "usedPercent": 36, "resetsAt": "2026-11-29T22:00:00Z" },
        "seven_day": { "usedPercent": 68, "resetsAt": "2026-12-05T11:00:00Z" }
      }
    }
  ],
  "want": {
    "accounts": { "account-a": { "usable": true, "reason": "ok" } },
    "rank": ["account-a"]
  }
}
```

- `now` is the only clock. Both runners evaluate at exactly this instant.
- `observedAt` defaults to `now` (a reading taken as the call happens), matching both APIs.
- `expiresAt` is optional; it is a fixed subscription end, not a window reset.
- `windows` is an object keyed by window name. A Claude reading must carry `five_hour` and
  `seven_day`; any other weekly-class window also counts, exactly as the Go API requires.
- `want.accounts` names only the fields under test; unlisted accounts and fields are not
  asserted. `want.rank` lists account ids in the order they must be chosen.

## Canonical reason vocabulary

Both implementations map their native strings onto these. The mapping is part of the spec:

| canonical | Go `Standing.Reason` | JS `status` |
| --- | --- | --- |
| `ok` | `""` | `ok` |
| `unread` | `unread` | `unknown`, `unavailable`, `partial` |
| `stale` | `stale` | `stale`, `reset-unobserved` |
| `reserve` | `reserve`, `reserved_capacity` | `reserve` |
| `limit` | `limit` | `exhausted` |
| `expired` | `expired` | — |
| `error` | `invalid_options` | — |

`unavailable` and `partial` are `unread` rather than a separate reason: in both cases the
library refuses to authorize a launch because it does not have a trustworthy reading, which is
the same decision Go reaches from a missing window.

## Known divergences

`known-divergences.json` is an **xfail** list: it records fields the two implementations
disagree about *today*, so the suite can land green and still make progress visible. Each entry
is `{ "case", "impl", "field", "why" }`.

- A listed divergence must still fail. If a runner finds the field passing, the entry is stale
  and the test fails until it is removed. Progress cannot be silently lost by deleting an
  expectation.
- An unlisted failure fails the test. New divergence is never absorbed automatically.
- Converging the implementations means deleting entries, not editing expectations.

## Running

```sh
go test ./...        # headroom/conformance_test.go
npm test             # tests/conformance.test.mjs
```

Both runners read the same files. Neither may special-case a case name.

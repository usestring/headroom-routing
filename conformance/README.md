# Conformance fixtures

One policy, several implementations. These fixtures are the canonical statement of what the Go
`quota` package, the deprecated Go `headroom` facade and the JavaScript reference
`src/quota.mjs` must agree on. No implementation is canonical on its own. If one disagrees
about a case here, the case or that implementation is wrong. It is never just "the other
language's behaviour".

## What is fixed, and what is not

The contract is the **decision**, not the arithmetic:

| Field | Meaning | Fixed? |
| --- | --- | --- |
| `usable` | the account may take a launch now | yes |
| `reason` | the canonical vocabulary below | yes |
| `rank` | the order in which usable accounts are chosen | yes |
| `score`, `headroom`, `margin`, `remainingPercent` | the numbers | **no** |

For fixed-length windows, the reserve tapers from 15% just after a reset to 5% just before the
next one. An unused window without a reset timestamp has its full period ahead of it. Every
window must be clear of its reserve to admit a launch, the five-hour one included. Only the
weekly windows set the order: usable accounts go by weekly headroom divided by the squared hours
to its reset (floored at a quarter hour), then by account id. With several weekly windows, the
lowest of those values counts.

The fixtures assert the ordering that callers act on. Score values can change as long as every
implementation continues to make the specified decisions.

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

- `now` is the only clock. Every runner evaluates at exactly this instant.
- `observedAt` defaults to `now` (a reading taken as the call happens) and applies to every
  window of the account.
- `expiresAt` is optional; it is a fixed subscription end, not a window reset.
- `windows` is an object keyed by window name. `usedPercent` is in percentage points; a missing
  one is unknown. `five_hour` is a burst window five hours long. Every other window is a weekly
  budget window. Each account must carry both `five_hour` and `seven_day`; a reading without one
  is unread. Weekly windows besides `seven_day` also contribute to the decision.
- `want.accounts` names only the fields under test; unlisted accounts and fields are not
  asserted. `want.rank` lists account ids in the order they must be chosen.

The Go `quota` runner expresses this as a `quota.Policy`: `DefaultPolicy()` with
`Required: ["five_hour", "seven_day"]`, each window given its `Kind` and `Length` from the rules
above and its share as `usedPercent / 100`. It orders the usable accounts from each `Standing`'s
`Expiring` and `ResetsAt`, which is the order the `demand` package's ranking must reproduce.

## Canonical reason vocabulary

Every implementation maps its native strings onto these. The mapping is part of the spec:

| canonical | Go `quota.Reason` | Go `headroom` `Standing.Reason` | JS `status` |
| --- | --- | --- | --- |
| `ok` | `ok` | `""` | `ok` |
| `unread` | `unread` | `unread` | `unknown`, `unavailable`, `partial` |
| `stale` | `stale` | `stale` | `stale`, `reset-unobserved` |
| `reserve` | `reserve`, `reserved_capacity` | `reserve`, `reserved_capacity` | `reserve` |
| `limit` | `limit` | `limit` | `exhausted` |
| `expired` | `expired` | `expired` | — |
| `error` | `invalid_options` | `invalid_options` | — |

`unavailable` and `partial` are `unread` rather than a separate reason: in each case the library
refuses to authorize a launch because it does not have a trustworthy reading, which is the same
decision Go reaches from a missing window.

## Known divergences

`known-divergences.json` is empty because every runner passes every fixture. The runners
support explicit expected failures of the form `{ "case", "impl", "field", "why" }`, where
`impl` is `quota`, `go` (the `headroom` facade) or `js`.

- A listed divergence must still fail. If a runner finds the field passing, the entry is stale
  and the test fails until it is removed. Progress cannot be silently lost by deleting an
  expectation.
- An unlisted failure fails the test. New divergence is never absorbed automatically.
- Converging the implementations means deleting entries, not editing expectations.

## Running

```sh
go test ./...        # quota/conformance_test.go and headroom/conformance_test.go
npm test             # tests/conformance.test.mjs
```

Every runner reads the same files. None may special-case a case name.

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

For fixed-duration windows, the reserve tapers from 15% just after a reset to 5% just
before the next one. An unused window without a reset timestamp has its full period ahead of
it. Weekly headroom divided by squared hours to reset drives the order. The five-hour window
also has to be clear of its reserve to admit a launch.

The fixtures assert the ordering that callers act on. Score values can change as long as both
implementations continue to make the specified decisions.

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
  `seven_day`. Other weekly windows also contribute to the decision.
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

`known-divergences.json` is empty because both runners pass every fixture. The runners support
explicit expected failures of the form `{ "case", "impl", "field", "why" }`.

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

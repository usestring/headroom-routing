// Package supply is the server half of the module: how a holder of many
// quota-limited subscription accounts spends each of them fully by its reset
// without any of them hitting its limit, while serving many consumers.
//
// The subpackages split the problem:
//
//   - place: which account serves each new session. Pace, committed burn,
//     tiers, and the session ledger with the migration and eviction rules
//     that keep prompt caches warm.
//   - reserve: how much of an account is kept back for its owner or for
//     sensitive work, and when that capacity may be borrowed (use-it-or-lose-it
//     tiers, an emergency buffer, the overage guard).
//   - forecast: what each account and pool will use before its reset, from
//     hourly history, and when a pool runs out.
//   - budget: per-consumer caps on a pool that runs short, and how quota that
//     would expire unused is released to consumers at their cap.
//   - poll: when to read each account's quota.
//
// This package itself holds the decision to redeem one-off reset offers,
// which only an account's holder can make.
//
// Nothing here performs I/O, keeps a clock, exports metrics or reads any
// upstream's quota format. Translating readings, persistence, replica
// sharing and telemetry belong to the application that imports it.
//
// Status: RecommendReset is implemented. Each subpackage states its own
// status. See docs/design/go-consolidation.md.
package supply

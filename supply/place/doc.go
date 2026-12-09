// Package place chooses the account that serves each new session, so every
// account's quota is spent by its reset without any of them hitting its limit,
// and no session loses its prompt cache to a move it did not need.
//
// It optimizes lexicographically: never refuse while an allowed account can
// serve; move a hot session only for a hard reason; then equalize, across
// accounts, the ratio of committed burn to pace. The pace of an account is
//
//	rho = min over windows w of (target_w - used_w) * capacity_w / (reset_w - now)
//
// the request rate that lands it on its target at reset. Committed burn C is
// the decayed request rate of the sessions bound to it. A new session is
// sampled with probability proportional to (rho - C)+ within the best tier
// that has a placeable account, which contracts the ratios toward the
// water-filling level without sending concurrent arrivals to one account.
//
// # Session ledger
//
// The Placer keeps a bounded ledger binding each session (Scope, Session) to
// an account. A session's request to a bound account follows the migration
// rules M0 to M3 (see Rule): a hot session moves only when its account cannot
// serve, and a cold one moves only when placement would choose differently.
// A move stays unconfirmed until Settle reports a result; if every attempt
// fails, the session returns to the account that holds its cache.
//
// The ledger is an LRU with a per-scope share. Expiry drops bindings idle
// past SessionTTL whose cache is cold. Admitting a new session into a full
// ledger, or a full scope, evicts the stalest cold session, stepping over at
// most EvictScan hot ones; a hot binding is never evicted, so a full ledger
// never causes a warm migration. A session the ledger cannot take is served
// untracked: rendezvous-hashed onto the placeable accounts of the best tier,
// so it keeps one account for as long as that set holds. A short-lived
// approximate set remembers untracked sessions, so one admitted later keeps
// its hashed account. Untracked requests still count toward committed burn.
//
// Bindings and Restore export and reload the ledger as plain values, and
// Learned and RestoreLearned the learned capacities; storing or sharing them
// between replicas is the caller's.
//
// Status: types only. See docs/design/go-consolidation.md.
package place

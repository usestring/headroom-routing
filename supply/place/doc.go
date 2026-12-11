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
// The Placer keeps a bounded ledger binding each session (Scope, Partition,
// Session) to an account. A session's request to a bound account follows the
// migration rules M0 to M3 (see Rule): a hot session moves only when its
// account cannot serve, and a cold one moves only when placement would choose
// differently. A move stays unconfirmed until Settle reports a result; if
// every attempt fails, the session returns to the account that holds its
// cache.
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
// Learned and RestoreLearned the learned capacities, and Priors and
// RestorePriors each scope's new-session rate; storing or sharing them
// between replicas is the caller's. Adopt takes one binding another replica
// made, read for the request at hand, moving a session only to a binding
// bound later than its own.
// RemoteLoad adds other replicas' burn to placement and AddServed their
// requests to capacity learning; Loads is this replica's burn for them, and
// Tick advances the clock a remote load is stamped and aged on.
//
// A session's prompt cache lives as long as its account's class keeps it
// (CacheTTL, ClassCacheTTL), or longer when a request asks for longer, so a
// move to an account of another class changes how long it stays hot.
// SetParams and SetHashSeed retune a running Placer, as for a configuration
// reload, keeping the ledger, accounts, priors and random source.
// AccountState reports an account's over-target and drain states.
//
// # Rotation
//
// Accounts can take new sessions in turn instead of by pace: when every
// placeable account of the tier placement would use is in one rotation
// (Candidate.Rotation), a session with no usable binding takes the next of
// them by ID. Bound sessions keep the migration rules. A caller that runs
// several replicas can draw each new session's turn from a counter they
// share (Request.Turn); otherwise, and for re-placements, each Placer counts
// on its own.
//
// # Readings and capacity
//
// Each candidate brings its windows as last read. An unread window is taken
// as empty, so a new account gets a session and produces a reading; the
// fresh ramp bounds how many it takes blind. A window's capacity in requests
// is learned per account from successive readings, as the change in use over
// the requests served between them, starting from PriorCapacity scaled by
// Weight. A window with no prior is learned from observation only: until its
// first estimate it limits neither pace nor drain, and a new account with
// such a window stays within the fresh ramp. Use that arrives while nothing
// was served is someone else's and is not charged to placed requests. A
// Credit window's capacity is usually known (Candidate.Capacity) and is not
// learned; it is paced to finish ahead of its refresh, takes its tier's new
// sessions while behind that pace, and never serves a keep-alive.
//
// A caller that admits a request only on some accounts uses Lookup: it
// refuses the request when the session is bound to an account it rules out,
// rather than moving the session off its cache, and otherwise passes only
// the accounts it allows.
package place

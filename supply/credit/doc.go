// Package credit spends prepaid credit: an allowance on a key, refreshed each
// period, whose unused part is lost at the refresh.
//
// An Allowance states the amount and when each period ends. A Ledger tracks
// each key's use and holds a hard cap with in-flight reservations. A request
// may start on a key only while
//
//	used + inFlight + R + M <= Amount
//	R = max(largest request charged so far, PriorReserve)
//	M = max(MarginShare * Amount, R)
//
// and TryReserve checks this and holds R in one step, so concurrent requests
// cannot together pass a check that only one of them fits. Charge releases
// the request's reservation, adds what the caller prices its usage at, and
// learns the credits a request uses. A key at its cap is out of scope rather
// than refused by its upstream, so no request fails on an empty key or falls
// through to billing.
//
// Use is summed across processes: each persists only its own row (Pending,
// Persisted) and passes every process's stored total to SetAllowances. Use
// resets only when the period it was counted in ends.
//
// Window turns a key into a quota.Credit window and a capacity in requests,
// which placement paces to finish ahead of the refresh (place.Params.CreditLead).
//
// Two decisions concern credit an upstream bills rather than a Ledger caps.
// OverflowOrder is the order to try subscription accounts' paid overflow in
// once their free quota refuses, and ExhaustedWait is how long a key refused
// for running out of credit sits out.
//
// The package prices nothing and stores nothing: the caller prices usage,
// persists rows and names keys, holders and accounts.
//
// Status: implemented. See docs/design/credit-keys.md.
package credit

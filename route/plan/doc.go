// Package plan chooses a subscription for an agent launch without
// overcommitting its burst window or wasting its budget window at reset, and
// keeps a ledger of projected spend for running and idle agents.
//
// The planner searches a forecast of upcoming requests and minimizes, in
// order, predicted blocked requests, budget quota expiring unused, quota
// expiring later rather than sooner, and burst-window concentration. The
// exact planner is memoized dynamic programming bounded by MaxStates; the
// beam planner prunes suffix states to BeamWidth and reports Optimal false
// whenever it pruned.
//
// Admissible headroom on a window is
//
//	reported remaining - projected unreported spend - buffer - reserve
//
// where the reserve applies to ordinary requests only. A launch reserves its
// whole estimate at once; the caller commits the returned State with a
// compare-and-swap on Revision before launching.
//
// Times are integer minutes on the caller's clock and capacities are integer
// work units, as in the conformance fixtures. Each window carries its own
// length; the planner assumes none. The JavaScript reference calls the two
// windows session and weekly and fixes their lengths, so its fixtures carry
// the lengths explicitly and the Go fixture runner maps the names.
//
// This is the Go port of the JavaScript reference in src/. It passes the
// fixtures in conformance/plan; see docs/design/go-consolidation.md.
package plan

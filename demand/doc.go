// Package demand is the client half of the module: how a producer of agent
// work chooses where to send each unit of it, among the destinations it can
// reach. A destination is a supplier's pool, an account the client holds
// itself, or a pay-per-use key.
//
// The client sees what suppliers publish (quota.PoolReport,
// quota.ConsumerBudget) and its own readings (quota.Standing), and decides:
//
//   - whether to launch now or hold, and until when (Admit);
//   - which destination takes the launch, by smooth weighted round-robin on
//     headroom paced against each window's reset, so concurrent launches do
//     not herd onto one destination (Selector);
//   - which destination to try next when one refuses, where only failures of
//     the credential, never of the work, move on, and paid stages come last
//     (Fallback);
//   - whether a running session is worth moving, given that a move costs a
//     restart and the prompt cache (WorthSwitching).
//
// Subpackage plan is the forecast planner and reservation ledger: given a
// forecast of upcoming jobs, which subscription each should take so the
// fewest are blocked and the least quota expires unused.
//
// Rank and Urgency order accounts by the quota closest to being lost; the
// conformance fixtures pin that order.
package demand

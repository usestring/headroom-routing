// Package quota is the vocabulary both halves of the module share: a quota
// window, an account's reading, the policy that
// decides whether a reading may authorize work, and the standing that policy
// produces. It also defines what a supplier publishes to the clients that
// route work to it (PoolReport, ConsumerBudget), so the supply and demand
// packages never import each other.
//
// The package parses no upstream's format. Callers translate whatever their
// upstream reports into Windows with a Kind, a share used, a reset and a
// length. Every name the types carry (account, window, pool, provider) is an
// opaque label the module compares but never interprets.
//
// Utilization is a share of the window throughout: 0 is unused, 1 is full,
// and a value above 1 is use billed past the allowance. NaN means unknown.
// The legacy headroom package works in percentage points; it converts at its
// boundary.
//
// Assess decides whether a Reading may authorize work under a Policy and
// returns its Standing. AssessFreeTier keeps what probes of a free tier
// observed without turning it into a quota. The fixtures under conformance/
// pin the decisions Assess makes.
package quota

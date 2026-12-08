package place

import (
	"time"

	"github.com/usestring/headroom-routing/quota"
)

// Params tunes a Placer. Zero fields take DefaultParams' values.
type Params struct {
	// Tau is the decay constant of a session's request rate.
	Tau time.Duration
	// PriorRate is the requests per hour charged to a new session until the
	// scope has finished sessions to learn from.
	PriorRate float64
	// Horizon bounds how far ahead drain projects committed burn.
	Horizon time.Duration
	// OverBand is the hysteresis band below a target; DrainExit the headroom
	// factor that ends draining.
	OverBand  float64
	DrainExit float64
	// LearnRate is the weight of each capacity observation.
	LearnRate float64
	// CreditLead is the share of the time to a credit refresh by which a
	// credit window aims to be spent.
	CreditLead float64
	// Sessions bounds the session ledger and ScopeSessions one scope's share
	// of it, so one scope opening many sessions cannot crowd out the rest.
	Sessions      int
	ScopeSessions int
	// SessionTTL is how long an idle binding is kept. A binding whose cache
	// is still hot is kept past it.
	SessionTTL time.Duration
	// CacheTTL is the prompt-cache lifetime of a request that names none. A
	// session idle for less than its lifetime is hot.
	CacheTTL time.Duration
	// EvictScan bounds how many hot sessions one eviction steps over looking
	// for a cold one.
	EvictScan int
	// HashSeed keys the rendezvous hash that keeps an untracked session on
	// one account. Replicas sharing a seed agree on the account.
	HashSeed []byte
	// PriorCapacity is the requests per window of a weight-1 account before
	// any observation, by capacity class and window kind; class "" applies to
	// classes not listed.
	PriorCapacity map[string]map[quota.Kind]float64
	// SubagentAffinity lets a new subagent session join its parent's account.
	SubagentAffinity bool
	// FreshRamp bounds the sessions an account added while running may take
	// before its first reading, within FreshWindow of being first seen.
	FreshRamp   int
	FreshWindow time.Duration
}

// Candidate is one allowed, eligible account for a request.
type Candidate struct {
	ID string
	// Class groups accounts whose capacity per unit Weight is learned
	// together, such as accounts on one plan. It is an opaque label.
	Class string
	// Tier is the account's rank in the request's policy; 0 is primary.
	Tier int
	// Weight is the account's size relative to others of its Class.
	Weight float64
	// Windows are the account's windows as last read.
	Windows []quota.Window
	// Targets is the utilization per window name at which new placements
	// stop; Ceilings is the hard limit per window name after reserves.
	Targets  map[string]float64
	Ceilings map[string]float64
	// Cooling marks an account blocked upstream until CoolingUntil.
	Cooling      bool
	CoolingUntil time.Time
}

// Request is one inference request as placement sees it.
type Request struct {
	// Scope isolates sessions: the same session id under two scopes is two
	// sessions. A caller scopes by whatever must never share a binding, such
	// as tenant, policy and upstream.
	Scope string
	// Session is the client's session id; empty for none. Parent is the
	// parent session of a subagent. Both are opaque; a caller that must not
	// hold raw ids passes a keyed hash.
	Session string
	Parent  string
	// CacheTTL is the prompt-cache lifetime the request asks for; zero takes
	// Params.CacheTTL. A session keeps the longest lifetime it has asked for.
	CacheTTL time.Duration
	// Keepalive marks a cache keep-warm ping, which may never place or move
	// a session.
	Keepalive bool
}

// Rule is why a request went where it did.
type Rule string

// The rules a Decision reports. M0 to M3 are the migration rules for a
// session already in the ledger.
const (
	// RuleHot (M0): the session's cache is hot and its account can serve, so
	// it stays.
	RuleHot Rule = "m0_hot"
	// RuleHardMove (M1): the bound account is gone, cooling or at its hard
	// limit, so the session moves even if hot. It does not move back when
	// the account recovers.
	RuleHardMove Rule = "m1_hard_move"
	// RuleColdMove (M2): the cache is cold and a better tier or a placeable
	// account elsewhere is available, so the session is placed afresh.
	RuleColdMove Rule = "m2_cold_move"
	// RuleStay (M3): the cache is cold but the bound account is still in the
	// best placeable tier, so the session stays.
	RuleStay Rule = "m3_stay"
	// RulePlaced is a new session placed by pace.
	RulePlaced Rule = "placed"
	// RuleOverflow is a session placed while no account is placeable, on the
	// tier that overflow serves.
	RuleOverflow Rule = "overflow"
	// RuleUntracked is a request with no session id, or a session the full
	// ledger could not take; it is served by rendezvous hash, not bound.
	RuleUntracked Rule = "untracked"
	// RuleSubagent is a new subagent session joining its parent's account.
	RuleSubagent Rule = "subagent"
)

// Decline is why a keep-alive ping is not served.
type Decline string

// The reasons a keep-alive is declined.
const (
	DeclineNone      Decline = ""
	DeclineUnbound   Decline = "unbound"
	DeclineCold      Decline = "cold"
	DeclineMove      Decline = "would_move"
	DeclineExhausted Decline = "exhausted"
	// DeclineCredit is a session bound to an account on a Credit window,
	// where a keep-alive spends allowance that does not come back.
	DeclineCredit Decline = "credit"
)

// Decision is where one request goes.
type Decision struct {
	// Index is the chosen candidate; -1 when none can serve.
	Index int
	Rule  Rule
	// From is the account the session left, when it moved.
	From string
}

// Binding is one session in the ledger, as Bindings exports it for a caller
// to persist or share and Restore takes it back.
type Binding struct {
	Scope   string
	Session string
	Account string
	// Requests is the session's decayed request count at LastUsed.
	Requests float64
	// LastUsed is the session's latest request, Bound when it took Account
	// and CacheAt when it was last served where its cache is.
	LastUsed time.Time
	Bound    time.Time
	CacheAt  time.Time
	CacheTTL time.Duration
	// Previous is the account of a move no result has confirmed yet; empty
	// when none is pending.
	Previous string
}

// Learned is one account's learned capacity, as Learned exports it for a
// caller to persist and RestoreLearned takes it back.
type Learned struct {
	Account string
	Class   string
	Windows []LearnedWindow
}

// LearnedWindow is the capacity learned for one window of an account.
type LearnedWindow struct {
	Name string
	// Length is the window the estimate was learned on; an estimate for one
	// length is not used for another.
	Length time.Duration
	// PerRequest is the share of the window one request uses; Primed is false
	// until an observation has set it.
	PerRequest float64
	Primed     bool
	// LastUsed and LastReset are the previous observation, and Served the
	// requests served since it.
	LastUsed  float64
	LastReset time.Time
	Served    float64
}

// Rand is the randomness placement samples with, so callers can seed it.
type Rand interface {
	Float64() float64
}

// RemoteLoad reports burn committed to an account by other replicas, for a
// supplier that runs several. A single process passes nil.
type RemoteLoad interface {
	Burn(account string, now time.Time) float64
}

// Placer holds the session ledger, learned capacities and committed burn. It
// is not safe for concurrent use; the caller serializes it.
type Placer struct{}

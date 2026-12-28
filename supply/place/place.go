package place

import (
	"container/list"
	"time"

	"github.com/usestring/headroom-routing/quota"
)

// Params tunes a Placer. Zero fields take DefaultParams' values.
type Params struct {
	// Tau is the decay constant of a session's request rate.
	Tau time.Duration
	// PriorRate is the requests per hour charged to a new session until the
	// scope has finished sessions to learn from. Zero charges none: committed
	// burn then counts only requests served, and a scope's rate is learned
	// from its finished sessions alone.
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
	// PriceAware lets price choose inside the best placeable tier when no
	// candidate there has spare pace: the new session goes among those with
	// the least UnitCost. Capacity that would lapse unused is free, so the
	// spare-pace regime, credit behind its pace included, is unchanged, and
	// tiers stay the caller's order. False places as if every cost were
	// equal.
	PriceAware bool
	// SoonestReset, when above zero, spends the quota that resets soonest
	// first: unused quota is lost at its reset. A new session placed by pace
	// is drawn, by the usual weights, among only the SoonestReset placeable
	// accounts of the tier whose Budget window resets soonest; when none of
	// them is behind its pace, among the next SoonestReset, and so on. An
	// account whose Budget window has not started, or that has none, sorts
	// last. Credit behind its pace, the deficit draw when no account is
	// behind, rotations and overflow are unchanged. Zero draws across the
	// whole tier.
	SoonestReset int
	// Sessions bounds the session ledger and ScopeSessions one scope's share
	// of it, so one scope opening many sessions cannot crowd out the rest.
	// ScopeSessions defaults to a quarter of Sessions.
	Sessions      int
	ScopeSessions int
	// SessionTTL is how long an idle binding is kept. A binding whose cache
	// is still hot is kept past it.
	SessionTTL time.Duration
	// CacheTTL is the prompt-cache lifetime of an account whose class
	// ClassCacheTTL does not list, and ClassCacheTTL that of the accounts of
	// each class it lists; a lifetime that is not positive is ignored. A
	// session is hot while idle for less than the longer of the lifetime of
	// its account's class and the longest its requests asked for, under the
	// Params in force: a move to an account of another class, or SetParams,
	// changes it.
	CacheTTL      time.Duration
	ClassCacheTTL map[string]time.Duration
	// EvictScan bounds how many hot sessions one eviction steps over looking
	// for a cold one.
	EvictScan int
	// HashSeed keys the rendezvous hash that keeps an untracked session on
	// one account. Replicas sharing a seed agree on the account.
	HashSeed []byte
	// PriorCapacity is the requests per window of a weight-1 account before
	// any observation, by capacity class and window kind; class "" applies to
	// classes not listed. A window with no prior and no known Capacity is
	// learned from observation only: until then it limits neither pace nor
	// drain, and its account counts as blind for the fresh ramp.
	PriorCapacity map[string]map[quota.Kind]float64
	// SubagentAffinity lets a new subagent session join its parent's account.
	SubagentAffinity bool
	// FreshRamp bounds the sessions an account added while running may take
	// blind, before its first reading or while a window's capacity is
	// unknown, within FreshWindow of being first seen. Negative turns the
	// ramp off.
	FreshRamp   int
	FreshWindow time.Duration
	// FreshGrace is how long after the Placer first sees a capacity class its
	// accounts count as present from the start rather than added: after a
	// restart every account is unread at once and none of them is new.
	FreshGrace time.Duration
}

// Candidate is one allowed, eligible account for a request.
type Candidate struct {
	ID string
	// Class selects the account's prior capacity, such as the plan it is on.
	// It is an opaque label. Capacity is learned per account.
	Class string
	// Tier is the account's rank in the request's policy; 0 is primary.
	Tier int
	// Weight is the account's size relative to others of its Class.
	Weight float64
	// Windows are the account's windows as last read. A window with Used NaN
	// or no ObservedAt is unread and taken as empty; one whose reset has
	// passed starts empty at its next period; one with no reset yet has its
	// whole Length ahead. A window with neither a reset nor a Length does
	// not apply.
	Windows []quota.Window
	// Targets is the utilization per window name at which new placements
	// stop; Ceilings is the hard limit per window name after reserves. A
	// window without a ceiling has 1, and one without a target its ceiling.
	Targets  map[string]float64
	Ceilings map[string]float64
	// Capacity is a window's known capacity in requests, by window name, such
	// as a credit allowance over the cost of a request. A window listed here
	// is not learned.
	Capacity map[string]float64
	// UnitCost is the caller's cost of one more request here while the
	// account is on pace, in any unit shared by the candidates: a
	// subscription's window value over its capacity in requests, or a credit
	// key's price per credit times its credits per request. Read only with
	// Params.PriceAware; NaN or below zero counts as zero.
	UnitCost float64
	// Unsteered marks an account the caller does not steer by its readings:
	// it passes the windows unread by design, so the fresh ramp never holds
	// it back.
	Unsteered bool
	// Cooling marks an account blocked upstream until CoolingUntil (zero for
	// no known end). A cooling account is not a candidate.
	Cooling      bool
	CoolingUntil time.Time
	// Rotation names the rotation an account takes new sessions in turn in;
	// empty for placement by pace. When every placeable candidate of the
	// tier placement would use is in one rotation, a session with no usable
	// binding takes the next of them in turn, by ID, instead of a draw by
	// pace. With nothing placeable, overflow places as usual.
	Rotation string
}

// Request is one inference request as placement sees it.
type Request struct {
	// Scope isolates sessions and bounds each one's share of the ledger: the
	// same session id under two scopes is two sessions. A caller scopes by
	// whatever must never share a binding, such as a tenant. The scope's
	// share, its prior rate and admission are per Scope.
	Scope string
	// Partition separates sessions within a scope without a share, prior or
	// admission of their own, such as by policy or upstream: the same session
	// id in two partitions is two sessions of one scope. Settle names a
	// session by its id alone, so a result settles the latest move of that
	// id to its account in any partition. Empty for none. The rendezvous
	// hash (Params.HashSeed) reads the scope, a non-empty partition and the
	// session, each followed by a zero byte, so a partition of several parts
	// joined by zero bytes hashes as those parts would.
	Partition string
	// Session is the client's session id; empty for none. Parent is the
	// parent session of a subagent. Both are opaque; a caller that must not
	// hold raw ids passes a keyed hash.
	Session string
	Parent  string
	// CacheTTL is a prompt-cache lifetime the request asks for, which can
	// only lengthen its account's (Params.CacheTTL); zero asks for none. A
	// session keeps the longest lifetime it has asked for.
	CacheTTL time.Duration
	// StrictTierOrder marks a request whose tier order the caller chose for
	// it: a session bound outside the best usable tier moves, even if hot.
	StrictTierOrder bool
	// Keepalive marks a cache keep-warm ping, which may never place or move
	// a session.
	Keepalive bool
	// Turn is a turn, from 1, the caller drew for a new session in rotation
	// TurnKey, such as from a counter its replicas share. Zero, or a TurnKey
	// other than the rotation the session is placed in, takes the Placer's
	// own counter (NextTurn). Requests with no session and sessions placed
	// again always take the Placer's counter.
	Turn    uint64
	TurnKey string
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
	// account elsewhere is available, so the session is placed afresh. A
	// StrictTierOrder request that puts the bound account outside the best
	// tier also takes it, hot or not.
	RuleColdMove Rule = "m2_cold_move"
	// RuleStay (M3): the cache is cold but the bound account is still in the
	// best placeable tier, so the session stays.
	RuleStay Rule = "m3_stay"
	// RulePlaced is a new session placed by pace, or in turn in a rotation.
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
	DeclineNone Decline = ""
	// DeclineUnbound is a ping with no session id, or one the ledger does
	// not hold.
	DeclineUnbound Decline = "unbound"
	// DeclineUnavailable is a session whose account is not a candidate now:
	// its next real turn moves it (M1).
	DeclineUnavailable Decline = "unavailable"
	DeclineCold        Decline = "cold"
	// DeclineDraining and DeclineOverTarget are a session whose account takes
	// no new sessions, so the session would move once cold.
	DeclineDraining   Decline = "draining"
	DeclineOverTarget Decline = "over_target"
	// DeclineMove is a session whose account is outside the best placeable
	// tier, so it would move once cold.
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
	// Warm marks a move that left a prompt cache that was still hot: the
	// new account writes the whole context again.
	Warm bool
	// ReadNow marks the first session placed on an account added while
	// running that has no reading yet: read its quota now rather than at its
	// next planned read.
	ReadNow bool
}

// Binding is one session in the ledger, as Bindings exports it for a caller
// to persist or share and Restore or Adopt takes it back.
type Binding struct {
	// Scope, Partition and Session are the request's (Request).
	Scope     string
	Partition string
	Session   string
	Account   string
	// Class is Account's class when the session took it, for Adopt to
	// create an account it has not seen and for the cache lifetime of its
	// class (Params.ClassCacheTTL). PreviousClass is Previous's.
	Class         string
	PreviousClass string
	// Requests is the session's decayed request count at LastUsed, and Count
	// the requests it has sent since Started.
	Requests float64
	Count    int
	// LastUsed is the session's latest request, Started its first, Bound
	// when it took Account and CacheAt when it was last served where its
	// cache is.
	LastUsed time.Time
	Started  time.Time
	Bound    time.Time
	CacheAt  time.Time
	// CacheTTL is the longest cache lifetime the session's requests asked
	// for, zero for none (Request.CacheTTL).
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
	// PerRequest is the share of the window one request uses. Primed is set
	// once a reading has given the learner its baseline.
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
type Placer struct {
	p      Params
	rng    Rand
	remote RemoteLoad
	seed   []byte

	sessions map[sessionKey]*session
	// lru holds every session, most recently used at the front; scopes holds
	// each scope's sessions the same way.
	lru    *list.List
	scopes map[string]*list.List
	// pending indexes sessions whose latest move awaits its first result.
	pending  map[pendingKey]*session
	accounts map[string]*account
	// prior is each scope's average of finished sessions' request rates, per
	// hour.
	prior map[string]float64
	// classes is when the Placer first saw an account of each class.
	classes map[string]time.Time
	// untracked remembers, approximately, which sessions were served without
	// a ledger entry, so one admitted later keeps its hashed account.
	untracked recentSet
	// clock is the latest time seen: time never runs backwards inside the
	// Placer, so a stepped clock keeps every decayed quantity consistent.
	clock time.Time
	// minTTL is the shortest cache lifetime any account has, below which no
	// session can be cold.
	minTTL time.Duration
	// turns is the Placer's own turn counter of each rotation.
	turns map[string]uint64
}

// AccountState is placement's view of one account.
type AccountState struct {
	// Over is set once a window reached its target, and cleared once every
	// window is OverBand below it. Draining is set once a window's committed
	// burn would reach its ceiling before the reset, and cleared once each
	// has DrainExit times that headroom. Either stops new placements.
	Over, Draining bool
}

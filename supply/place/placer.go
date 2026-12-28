package place

import (
	"container/list"
	"maps"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"time"

	"github.com/usestring/headroom-routing/quota"
)

// DefaultParams returns the Placer's defaults. They are tuning constants,
// not measurements of any fleet. The priors, PriorRate and PriorCapacity,
// are the caller's: without them sessions are charged only what they send
// and capacities are learned from observation.
func DefaultParams() Params {
	return Params{
		Tau:           10 * time.Minute,
		Horizon:       time.Hour,
		OverBand:      0.02,
		DrainExit:     1.25,
		LearnRate:     0.2,
		CreditLead:    0.85,
		Sessions:      65536,
		ScopeSessions: 65536 / 4,
		SessionTTL:    time.Hour,
		CacheTTL:      5 * time.Minute,
		EvictScan:     256,
		FreshRamp:     2,
		FreshWindow:   30 * time.Minute,
		FreshGrace:    time.Minute,
	}
}

func (p Params) withDefaults() Params {
	d := DefaultParams()
	dur := func(x *time.Duration, v time.Duration) {
		if *x <= 0 {
			*x = v
		}
	}
	num := func(x *float64, v float64) {
		if !(*x > 0) || math.IsInf(*x, 0) {
			*x = v
		}
	}
	dur(&p.Tau, d.Tau)
	dur(&p.Horizon, d.Horizon)
	dur(&p.SessionTTL, d.SessionTTL)
	dur(&p.CacheTTL, d.CacheTTL)
	dur(&p.FreshWindow, d.FreshWindow)
	dur(&p.FreshGrace, d.FreshGrace)
	if !(p.PriorRate > 0) || math.IsInf(p.PriorRate, 0) {
		p.PriorRate = 0
	}
	num(&p.OverBand, d.OverBand)
	num(&p.DrainExit, d.DrainExit)
	num(&p.LearnRate, d.LearnRate)
	num(&p.CreditLead, d.CreditLead)
	if p.CreditLead > 1 {
		p.CreditLead = d.CreditLead
	}
	if p.Sessions <= 0 {
		p.Sessions = d.Sessions
	}
	if p.ScopeSessions <= 0 || p.ScopeSessions > p.Sessions {
		p.ScopeSessions = max(p.Sessions/4, 1)
	}
	if p.EvictScan <= 0 {
		p.EvictScan = d.EvictScan
	}
	if p.FreshRamp == 0 {
		p.FreshRamp = d.FreshRamp
	}
	ttl := make(map[string]time.Duration, len(p.ClassCacheTTL))
	for class, v := range p.ClassCacheTTL {
		if v > 0 {
			ttl[class] = v
		}
	}
	p.ClassCacheTTL = ttl
	return p
}

// NewPlacer returns an empty Placer that samples from rng and adds remote's
// burn to its own. A nil rng samples from a fixed seed; a nil remote is a
// single process.
func NewPlacer(p Params, rng Rand, remote RemoteLoad) *Placer {
	if rng == nil {
		rng = rand.New(rand.NewPCG(1, 1))
	}
	pl := &Placer{
		rng: rng, remote: remote,
		sessions: map[sessionKey]*session{}, lru: list.New(), scopes: map[string]*list.List{},
		pending: map[pendingKey]*session{}, accounts: map[string]*account{}, prior: map[string]float64{},
		classes: map[string]time.Time{}, turns: map[string]uint64{},
	}
	pl.SetParams(p)
	return pl
}

// SetParams retunes a running Placer, as for a configuration reload. Zero
// fields take DefaultParams' values, as in NewPlacer, except HashSeed: an
// empty one keeps the seed in use, so a reload need not carry a seed set by
// SetHashSeed. The ledger, accounts, learned capacities and priors, turn
// counters and the random source are kept. Cache lifetimes apply to every
// session at once, as a session keeps only the lifetime it asked for; a
// smaller Sessions or ScopeSessions evicts nothing until the next session is
// admitted.
func (p *Placer) SetParams(params Params) {
	if len(params.HashSeed) == 0 {
		params.HashSeed = p.p.HashSeed
	}
	p.p = params.withDefaults()
	p.seed = slices.Clone(p.p.HashSeed)
	p.minTTL = p.p.CacheTTL
	for _, d := range p.p.ClassCacheTTL {
		p.minTTL = min(p.minTTL, d)
	}
}

// SetHashSeed replaces the seed of the rendezvous hash that keeps an
// untracked session on one account (Params.HashSeed), and changes nothing
// else.
func (p *Placer) SetHashSeed(seed []byte) {
	p.p.HashSeed = slices.Clone(seed)
	p.seed = slices.Clone(seed)
}

// AccountState reports placement's state of account, false when the Placer
// has not seen it. It changes nothing.
func (p *Placer) AccountState(account string) (AccountState, bool) {
	a, ok := p.accounts[account]
	if !ok {
		return AccountState{}, false
	}
	return AccountState{Over: a.over, Draining: a.drain}, true
}

// NextTurn advances the Placer's own turn counter of rotation key and
// returns the new turn, from 1. Route draws from it when a new session
// brings no turn of its own; a caller that draws a turn itself before
// routing, falling back to this counter when its own source fails, calls it.
func (p *Placer) NextTurn(key string) uint64 {
	p.turns[key]++
	return p.turns[key]
}

// account is the Placer's state for one account.
type account struct {
	id    string
	class string
	// mass is the decayed request count of bound sessions at t; loose that of
	// requests served without a ledger entry at looseT. Both count toward
	// committed burn.
	mass   float64
	t      time.Time
	loose  float64
	looseT time.Time
	// learn is the capacity learner of each window, by name, in the order
	// first seen.
	learn map[string]*learner
	names []string
	// over and drain are the hysteresis states that stop placements.
	over, drain bool
	// credit is set while the account has a Credit window. It outlives the
	// account's candidacy, so a ping on one spent to its cap is still
	// declined as credit.
	credit bool
	// born is when the Placer first saw the account, zero for one present
	// from the start; read is set by its first reading, unknown while a
	// window's capacity is not known yet, and blind counts sessions placed
	// on it while either holds.
	born    time.Time
	read    bool
	unknown bool
	blind   int
}

// sighted reports whether placement can judge a: it has a reading and every
// window's capacity.
func (a *account) sighted() bool { return a.read && !a.unknown }

// cand is one candidate as a request sees it.
type cand struct {
	// i is the candidate's index in the caller's slice.
	i         int
	c         *Candidate
	acc       *account
	rd        []reading
	placeable bool
	exhausted bool
	// ramped: new, unread and at its FreshRamp; passed over while another
	// account of its tier can take the session.
	ramped bool
	// credit: the candidate has a Credit window that applies.
	credit bool
}

// tick advances the Placer's clock to now and returns it, or returns the
// clock when now is earlier, so a caller's stepped clock never makes a
// decayed quantity grow.
func (p *Placer) tick(now time.Time) time.Time {
	if now.Before(p.clock) {
		return p.clock
	}
	p.clock = now
	return now
}

// decay is x decayed from from to to with time constant Tau. It never grows
// x, so a to before from leaves it as it is.
func (p *Placer) decay(x float64, from, to time.Time) float64 {
	if !to.After(from) {
		return x
	}
	return x * math.Exp(-float64(to.Sub(from))/float64(p.p.Tau))
}

// acct returns the account id, created on first sight. An account first seen
// within FreshGrace of the first of its class counts as present from the
// start.
func (p *Placer) acct(id, class string, now time.Time) *account {
	a, ok := p.accounts[id]
	if !ok {
		first, seen := p.classes[class]
		if !seen {
			first = now
			p.classes[class] = now
		}
		a = &account{id: id, learn: map[string]*learner{}}
		if now.Sub(first) >= p.p.FreshGrace {
			a.born = now
		}
		p.accounts[id] = a
	}
	a.class = class
	return a
}

// local is a's committed burn from this Placer's own requests, per hour.
func (p *Placer) local(a *account, now time.Time) float64 {
	return (p.decay(a.mass, a.t, now) + p.decay(a.loose, a.looseT, now)) / p.p.Tau.Hours()
}

// committed is C_a: the request rate, per hour, a's live sessions are
// expected to keep sending, here and on other replicas.
func (p *Placer) committed(a *account, now time.Time) float64 {
	c := p.local(a, now)
	if p.remote != nil {
		if b := p.remote.Burn(a.id, now); b > 0 && !math.IsInf(b, 0) {
			c += b
		}
	}
	return c
}

// Committed is the request rate, per hour, the sessions this Placer has
// bound to account and the requests it served there untracked are expected
// to keep sending. It leaves out RemoteLoad's burn, so it is what a replica
// reports to the others. It changes nothing.
func (p *Placer) Committed(account string, now time.Time) float64 {
	a, ok := p.accounts[account]
	if !ok {
		return 0
	}
	return p.local(a, latest(now, p.clock))
}

// Tick advances the Placer's clock to now, as every call given a time does,
// and returns the clock: now, or the clock when now is earlier. It changes
// nothing else; idle bindings expire at the next request. A caller that
// stamps other replicas' load with the returned time ages it on the same
// clock as the Placer's own burn.
func (p *Placer) Tick(now time.Time) time.Time {
	return p.tick(now)
}

// Loads returns Committed for every account where it is above zero at now,
// by account: what a replica reports to the others. It reads every account
// the Placer knows, not the ledger, so one with no binding left, such as an
// account known only from an adopted move, stays while its untracked burn
// decays. It leaves the clock where it is: a caller reporting as of a request
// at now calls Tick first.
func (p *Placer) Loads(now time.Time) map[string]float64 {
	now = latest(now, p.clock)
	out := make(map[string]float64, len(p.accounts))
	for id, a := range p.accounts {
		if c := p.local(a, now); c > 0 {
			out[id] = c
		}
	}
	return out
}

func latest(a, b time.Time) time.Time {
	if a.Before(b) {
		return b
	}
	return a
}

// addMass adds x requests to a's decayed committed mass at now, decaying what
// is there first. Unbinding subtracts what binding added, so what is left
// below 1e-12 is rounding residue and is zeroed, never left negative.
func (p *Placer) addMass(a *account, x float64, now time.Time) {
	if now.After(a.t) {
		a.mass = p.decay(a.mass, a.t, now)
		a.t = now
	}
	a.mass += x
	if a.mass < 1e-12 {
		a.mass = 0
	}
}

// priorRate is the request rate, per hour, a new session of scope is
// expected to send: the average its finished sessions taught, or
// Params.PriorRate before any has finished.
func (p *Placer) priorRate(scope string) float64 {
	if v, ok := p.prior[scope]; ok {
		return v
	}
	return p.p.PriorRate
}

// Priors returns each scope's learned new-session rate, per hour, for a
// caller to persist and RestorePriors to take back.
func (p *Placer) Priors() map[string]float64 {
	return maps.Clone(p.prior)
}

// RestorePriors installs saved rates for scopes with none learned by this
// Placer and reports how many it took. The "" scope and a rate that is not
// positive and finite are skipped.
func (p *Placer) RestorePriors(saved map[string]float64) int {
	n := 0
	for scope, v := range saved {
		if _, ok := p.prior[scope]; ok || scope == "" || !(v > 0) || math.IsInf(v, 0) {
			continue
		}
		p.prior[scope] = v
		n++
	}
	return n
}

// prepare advances the clock, expires idle bindings and refreshes each
// candidate's account. It returns the scope's prior rate, the best tier with
// a placeable account (-1 when none), the candidates that are not cooling
// and each one's place among them by ID.
func (p *Placer) prepare(now time.Time, req Request, cands []Candidate) (time.Time, float64, int, []cand, map[string]int) {
	now = p.tick(now)
	p.expire(now)
	prior := p.priorRate(req.Scope)
	view := make([]cand, 0, len(cands))
	byID := make(map[string]int, len(cands))
	best := -1
	for i := range cands {
		c := &cands[i]
		if c.Cooling && (c.CoolingUntil.IsZero() || c.CoolingUntil.After(now)) {
			continue
		}
		if _, dup := byID[c.ID]; dup {
			continue
		}
		x := cand{i: i, c: c, acc: p.acct(c.ID, c.Class, now), rd: readWindows(c, now)}
		x.acc.credit = false
		for _, w := range c.Windows {
			x.acc.credit = x.acc.credit || w.Kind == creditKind
		}
		for j := range x.rd {
			x.credit = x.credit || x.rd[j].credit()
		}
		p.observe(x.acc, x.rd, c.Weight)
		x.placeable = p.placeable(x.acc, x.rd, prior, now)
		x.acc.read = x.acc.read || c.Unsteered || seenAny(x.rd)
		x.acc.unknown = false
		for j := range x.rd {
			x.acc.unknown = x.acc.unknown || !c.Unsteered && x.acc.capacityOf(&x.rd[j]) == 0
		}
		x.ramped = p.fresh(x.acc, now) && x.acc.blind >= p.p.FreshRamp
		x.exhausted = exhausted(x.rd, now)
		if x.placeable && (best < 0 || c.Tier < best) {
			best = c.Tier
		}
		byID[c.ID] = len(view)
		view = append(view, x)
	}
	// When every candidate is exhausted none is worse than another: they all
	// stay, and the refusals record each one's reset.
	if !slices.ContainsFunc(view, func(c cand) bool { return !c.exhausted }) {
		for j := range view {
			view[j].exhausted = false
		}
	}
	return now, prior, best, view, byID
}

// capacityOf is K_a,w, the window's capacity in requests, or 0 while it is
// unknown.
func (a *account) capacityOf(r *reading) float64 {
	if l := a.learn[r.name]; l != nil && l.kappa > 0 {
		return 1 / l.kappa
	}
	return 0
}

// placeable updates the over-target and drain states with their hysteresis
// bands and reports whether a may take new sessions.
func (p *Placer) placeable(a *account, rd []reading, prior float64, now time.Time) bool {
	enterOver, exitOver := false, true
	enterDrain, exitDrain := false, true
	c := p.committed(a, now)
	for i := range rd {
		r := &rd[i]
		if r.u >= r.target {
			enterOver = true
		}
		if r.u >= r.target-p.p.OverBand {
			exitOver = false
		}
		k := a.capacityOf(r)
		if k == 0 {
			continue // unknown: nothing to project against yet
		}
		left := (r.ceiling - r.u) * k
		horizon := p.p.Horizon
		if r.credit() {
			// Unused credit is lost at the refresh, so a credit window drains
			// only on what the bound sessions are still expected to send,
			// about Tau of their burn. Overshooting meets the hard limit (M1),
			// never a failed request.
			horizon = p.p.Tau
		}
		need := (c + prior) * min(r.reset.Sub(now), horizon).Hours()
		if left < need {
			enterDrain = true
		}
		if left < p.p.DrainExit*need {
			exitDrain = false
		}
	}
	if enterOver {
		a.over = true
	} else if exitOver {
		a.over = false
	}
	if enterDrain {
		a.drain = true
	} else if exitDrain {
		a.drain = false
	}
	return !a.over && !a.drain
}

// fresh reports whether the fresh ramp applies to a: added while running,
// not yet sighted, within FreshWindow of being added.
func (p *Placer) fresh(a *account, now time.Time) bool {
	return p.p.FreshRamp >= 0 && !a.sighted() && !a.born.IsZero() && now.Sub(a.born) < p.p.FreshWindow
}

// Route picks the candidate that serves req and updates the ledger. Each
// candidate must be allowed by the request's policy; a cooling one is passed
// over. A keep-alive goes through Keepalive instead.
func (p *Placer) Route(now time.Time, req Request, cands []Candidate) Decision {
	if req.Keepalive {
		if i, _ := p.Keepalive(now, req, cands); i >= 0 {
			return Decision{Index: i, Rule: RuleHot}
		}
		return Decision{Index: -1}
	}
	now, prior, best, view, byID := p.prepare(now, req, cands)
	if len(view) == 0 {
		return Decision{Index: -1}
	}
	if req.Session == "" {
		j, read := p.place(now, view, best, Request{})
		p.serve(&view[j], nil, now)
		return Decision{Index: view[j].i, Rule: RuleUntracked, ReadNow: read}
	}
	key := sessionKey{req.Scope, req.Partition, req.Session}
	ttl := max(req.CacheTTL, 0)
	if s, ok := p.sessions[key]; ok {
		return p.routeBound(now, s, ttl, req, prior, best, view, byID)
	}
	rule, j := RulePlaced, -1
	if req.Parent != "" && p.p.SubagentAffinity {
		if ps, ok := p.sessions[sessionKey{req.Scope, req.Partition, req.Parent}]; ok {
			// Only where a new session could go anyway, so tier order and the
			// over-target and drain states still hold for subagents.
			if k, bound := byID[ps.account]; bound && view[k].placeable && view[k].c.Tier == best {
				rule, j = RuleSubagent, k
			}
		}
	}
	p.untracked.rotate(now, p.p.SessionTTL)
	seen := p.keyHash(key, "")
	if !p.admit(req.Scope, now) {
		if j < 0 {
			j = p.stick(key, view, best)
		}
		p.untracked.add(seen)
		p.serve(&view[j], nil, now)
		return Decision{Index: view[j].i, Rule: RuleUntracked}
	}
	read := false
	if j < 0 && p.untracked.has(seen) {
		// Served untracked until now: keep the account its cache is on.
		j = p.stick(key, view, best)
	}
	if j < 0 {
		j, read = p.place(now, view, best, req)
	}
	if rule == RulePlaced && best < 0 {
		rule = RuleOverflow
	}
	s := &session{key: key, account: view[j].c.ID, class: view[j].c.Class, n: prior * p.p.Tau.Hours(), t: now,
		started: now, cacheTTL: ttl, bound: now, cacheAt: now}
	p.addMass(view[j].acc, s.n, now)
	p.insert(s, true)
	p.serve(&view[j], s, now)
	return Decision{Index: view[j].i, Rule: rule, ReadNow: read}
}

// routeBound routes a request of s, a session in the ledger, by the rules M0
// to M3.
func (p *Placer) routeBound(now time.Time, s *session, ttl time.Duration, req Request, prior float64, best int, view []cand, byID map[string]int) Decision {
	s.cacheTTL = max(s.cacheTTL, ttl)
	p.touch(s)
	j, bound := byID[s.account]
	preferred := best
	if req.StrictTierOrder && preferred < 0 {
		preferred = firstTier(view)
	}
	var rule Rule
	switch {
	case !bound, view[j].exhausted:
		// Cooling, gone or at its hard limit: staying would cost the next turn
		// a refusal. The session does not return when that clears: the new
		// account then holds the freshest cache.
		rule = RuleHardMove
	case req.StrictTierOrder && view[j].c.Tier != preferred:
		rule = RuleColdMove
	case p.hot(s, now):
		rule = RuleHot
	case best < 0 || (view[j].placeable && view[j].c.Tier == best):
		rule = RuleStay
	default:
		rule = RuleColdMove
	}
	d := Decision{Rule: rule}
	if rule == RuleHardMove || rule == RuleColdMove {
		from, warm := p.cacheHome(s, now)
		left := s.account
		p.unbind(s, now)
		p.unpend(s)
		j, d.ReadNow = p.place(now, view, best, Request{})
		id := view[j].c.ID
		if s.prev == "" && id != s.account {
			// Keep the account the session last served on until the new one
			// serves: if every attempt fails, the session goes back (Settle).
			s.prev, s.prevClass = s.account, s.class
		}
		s.account, s.class, s.n, s.t, s.bound = id, view[j].c.Class, prior*p.p.Tau.Hours(), now, now
		p.addMass(view[j].acc, s.n, now)
		if s.prev == s.account {
			s.prev, s.prevClass = "", "" // back where it was: nothing to confirm
		}
		if s.prev != "" {
			p.pending[pendingKey{s.key.id, s.account}] = s
		}
		d.Warm = warm && id != from
		if id != left {
			d.From = left
		}
	} else {
		s.cacheAt = now
	}
	p.serve(&view[j], s, now)
	d.Index = view[j].i
	return d
}

// serve records one request on c, and on s when the session is tracked.
func (p *Placer) serve(c *cand, s *session, now time.Time) {
	a := c.acc
	for _, l := range a.learn {
		l.served++
	}
	if s == nil {
		if now.After(a.looseT) {
			a.loose = p.decay(a.loose, a.looseT, now)
			a.looseT = now
		}
		a.loose++
		return
	}
	s.n = p.decay(s.n, s.t, now) + 1
	s.t = now
	s.count++
	p.addMass(a, 1, now)
}

// place samples an account for a session with no usable binding, and
// reports whether it is the first session on a fresh account with no
// reading.
//
// An unread account is taken as empty at its prior capacity with no burn, so
// its pace is the largest of its tier; a window of unknown capacity does not
// limit it at all. That can be wrong the unsafe way: a re-added account
// already spent, or a weight left at its default. So a new account takes at
// most FreshRamp sessions blind while another account of the tier can take
// them; a reading, and a capacity for each window, lift the limit.
//
// A rotation's tier places in turn instead (rotate), where the turn itself
// limits a new account to its share.
func (p *Placer) place(now time.Time, view []cand, best int, req Request) (int, bool) {
	j, ok := p.rotate(view, best, req)
	if !ok {
		j = p.sampleWeights(now, view, best)
	}
	return j, p.countBlind(&view[j], now)
}

// rotate picks the account for a turn when every placeable candidate of the
// best tier is in one rotation, and reports false otherwise or when nothing
// is placeable: overflow keeps the draw by what is left under each hard
// limit. The rotation's accounts take turns in ID order, the same on every
// replica and across restarts. A req with no turn for this rotation takes
// the Placer's own counter.
func (p *Placer) rotate(view []cand, best int, req Request) (int, bool) {
	if best < 0 {
		return 0, false
	}
	var idx []int
	key := ""
	for j := range view {
		c := &view[j]
		if c.c.Tier != best || !c.placeable {
			continue
		}
		if c.c.Rotation == "" || key != "" && c.c.Rotation != key {
			return 0, false
		}
		key = c.c.Rotation
		idx = append(idx, j)
	}
	if len(idx) == 0 {
		return 0, false
	}
	slices.SortFunc(idx, func(a, b int) int { return strings.Compare(view[a].c.ID, view[b].c.ID) })
	turn := req.Turn
	if turn == 0 || req.TurnKey != key {
		turn = p.NextTurn(key)
	}
	return idx[(turn-1)%uint64(len(idx))], true
}

// countBlind counts a session placed on an account placement cannot judge
// yet, toward its FreshRamp, and reports whether it is the first on a fresh
// account: Decision.ReadNow, so the caller reads that account now.
func (p *Placer) countBlind(c *cand, now time.Time) bool {
	if c.acc.sighted() {
		return false
	}
	c.acc.blind++
	return c.acc.blind == 1 && p.fresh(c.acc, now)
}

// sampleWeights draws the candidate a new session goes to. In the best tier
// each placeable account weighs its spare pace, the rate that lands it on its
// targets less its committed burn; a credit window behind its pace takes
// every new session until it catches up; and with no spare pace anywhere each
// weighs the requests left before its targets. With nothing placeable, the
// overflow tier weighs what is left under each hard limit.
func (p *Placer) sampleWeights(now time.Time, view []cand, best int) int {
	weights := make([]float64, len(view))
	// A ramped account is left out while another account of the tier can be
	// weighed instead.
	rampTier := best
	if rampTier < 0 {
		rampTier = p.overflowTier(view)
	}
	others := false
	for _, c := range view {
		others = others || !c.ramped && c.c.Tier == rampTier && (best < 0 || c.placeable)
	}
	out := func(c *cand) bool { return others && c.ramped }
	if best >= 0 {
		spare := false
		var behind []int // credit windows that would not be spent by their refresh
		for j := range view {
			c := &view[j]
			if !c.placeable || c.c.Tier != best || out(c) {
				continue
			}
			pace := paceOf(c.rd, c.acc.capacityOf, now, p.p.CreditLead)
			if res := pace - p.committed(c.acc, now); res > 0 {
				weights[j], spare = res, true
				if c.credit {
					behind = append(behind, j)
				}
			}
		}
		if len(behind) > 0 {
			// Unused credit is lost at the refresh while a subscription's quota
			// is not spent by waiting, so a credit window behind its pace takes
			// the tier's new sessions until its burn catches up.
			keep := make([]float64, len(view))
			for _, j := range behind {
				keep[j] = weights[j]
			}
			weights = keep
		} else if spare && p.p.SoonestReset > 0 {
			p.soonest(now, view, weights, func(c *cand) bool { return c.placeable && c.c.Tier == best && !out(c) })
		}
		if !spare { // deficit: requests left before each target
			in := func(c *cand) bool { return c.placeable && c.c.Tier == best && !out(c) }
			least := math.Inf(1)
			for j := range view {
				if c := &view[j]; p.p.PriceAware && in(c) {
					least = math.Min(least, unitCost(c.c))
				}
			}
			for j := range view {
				if c := &view[j]; in(c) && (!p.p.PriceAware || unitCost(c.c) == least) {
					weights[j] = math.Max(headroom(c.rd, c.acc.capacityOf, target), 1e-9)
				}
			}
		}
	} else { // overflow: targets are soft
		tier := p.overflowTier(view)
		for j := range view {
			c := &view[j]
			if c.c.Tier == tier && !out(c) && !c.exhausted {
				weights[j] = overflowWeight(c)
			}
		}
		if !slices.ContainsFunc(weights, func(w float64) bool { return w > 0 }) {
			// No account has quota left: share the tier evenly, and let the
			// refusals record each one's reset.
			for j := range view {
				c := &view[j]
				if c.c.Tier == tier && !out(c) && !c.exhausted {
					weights[j] = 1
				}
			}
		}
	}
	if j := sample(p.rng, weights); j >= 0 {
		return j
	}
	// Nothing in the tier can take it, which only ceilings below a spent
	// window's share allow: any account that is not exhausted will do.
	for j := range view {
		if !view[j].exhausted {
			return j
		}
	}
	return 0
}

// soonest keeps the weights of only the first Params.SoonestReset accounts
// in, by Budget reset, with one behind its pace, and zeroes the rest. weights
// has a positive weight in at least one account in.
func (p *Placer) soonest(now time.Time, view []cand, weights []float64, in func(*cand) bool) {
	var idx []int
	for j := range view {
		if in(&view[j]) {
			idx = append(idx, j)
		}
	}
	reset := make(map[int]time.Time, len(idx))
	for _, j := range idx {
		reset[j] = budgetReset(view[j].c, now)
	}
	slices.SortStableFunc(idx, func(a, b int) int {
		ra, rb := reset[a], reset[b]
		switch {
		case ra.IsZero() != rb.IsZero():
			if ra.IsZero() {
				return 1
			}
			return -1
		case !ra.Equal(rb):
			return ra.Compare(rb)
		}
		return strings.Compare(view[a].c.ID, view[b].c.ID)
	})
	n := p.p.SoonestReset
	for start := 0; start < len(idx); start += n {
		group := idx[start:min(start+n, len(idx))]
		if !slices.ContainsFunc(group, func(j int) bool { return weights[j] > 0 }) {
			continue
		}
		for j := range weights {
			if !slices.Contains(group, j) {
				weights[j] = 0
			}
		}
		return
	}
}

// budgetReset is when c's earliest started Budget window resets after now,
// as the caller reports it, zero when none has started. One whose reset has
// passed has started its next period.
func budgetReset(c *Candidate, now time.Time) time.Time {
	var t time.Time
	for _, w := range c.Windows {
		r := w.ResetsAt
		if w.Kind != quota.Budget || r.IsZero() {
			continue
		}
		if !r.After(now) {
			if w.Length <= 0 {
				continue
			}
			r = r.Add(time.Duration(math.Floor(float64(now.Sub(r))/float64(w.Length))+1) * w.Length)
		}
		if t.IsZero() || r.Before(t) {
			t = r
		}
	}
	return t
}

// unitCost is c's UnitCost, with NaN and negatives as zero.
func unitCost(c *Candidate) float64 {
	if !(c.UnitCost > 0) {
		return 0
	}
	return c.UnitCost
}

// overflowWeight is a candidate's weight when nothing is placeable: what is
// left under its hard limit, in requests.
func overflowWeight(c *cand) float64 {
	return math.Max(headroom(c.rd, c.acc.capacityOf, ceiling), 0)
}

// overflowTier is the tier that serves when nothing is placeable: the first
// with an account that has quota left under its hard limit, since real
// headroom on a later tier beats a refusal on an earlier one. With none left
// anywhere it is the first tier.
func (p *Placer) overflowTier(view []cand) int {
	tier := -1
	for j := range view {
		c := &view[j]
		if !c.exhausted && overflowWeight(c) > 0 && (tier < 0 || c.c.Tier < tier) {
			tier = c.c.Tier
		}
	}
	if tier < 0 {
		return firstTier(view)
	}
	return tier
}

func firstTier(view []cand) int {
	first := view[0].c.Tier
	for _, c := range view {
		first = min(first, c.c.Tier)
	}
	return first
}

// sample draws an index with probability proportional to its weight, or -1
// when no weight is positive. Infinite weights share the draw evenly.
func sample(rng Rand, weights []float64) int {
	total, inf := 0.0, 0
	for _, w := range weights {
		switch {
		case math.IsInf(w, 1):
			inf++
		case w > 0:
			total += w
		}
	}
	x := rng.Float64()
	if inf > 0 {
		k := min(int(x*float64(inf)), inf-1)
		for i, w := range weights {
			if math.IsInf(w, 1) {
				if k == 0 {
					return i
				}
				k--
			}
		}
	}
	x *= total
	last := -1
	for i, w := range weights {
		if !(w > 0) {
			continue
		}
		last = i
		if x < w {
			return i
		}
		x -= w
	}
	return last
}

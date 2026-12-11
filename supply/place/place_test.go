package place

import (
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/usestring/headroom-routing/quota"
)

var t0 = time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)

const (
	shortLen = 5 * time.Hour
	longLen  = 7 * 24 * time.Hour
)

var testPrior = map[string]map[quota.Kind]float64{"": {quota.Burst: 500, quota.Budget: 5000}}

func seenWin(name string, kind quota.Kind, u float64, resetIn, length time.Duration, now time.Time) quota.Window {
	return quota.Window{Name: name, Kind: kind, Used: u, ResetsAt: now.Add(resetIn), Length: length, ObservedAt: now}
}

// acct is a candidate with a short and a long window read at now, resetting
// 3h and 72h away, with targets 0.95 and 0.90.
func acct(id string, tier int, us, ul float64, now time.Time) Candidate {
	return Candidate{ID: id, Class: "c", Tier: tier, Weight: 1,
		Windows: []quota.Window{
			seenWin("short", quota.Burst, us, 3*time.Hour, shortLen, now),
			seenWin("long", quota.Budget, ul, 72*time.Hour, longLen, now),
		},
		Targets: map[string]float64{"short": 0.95, "long": 0.90}}
}

// unread is a candidate with no reading yet.
func unread(id string, tier int) Candidate {
	return Candidate{ID: id, Class: "c", Tier: tier, Weight: 1, Windows: []quota.Window{
		{Name: "short", Kind: quota.Burst, Used: math.NaN(), Length: shortLen},
		{Name: "long", Kind: quota.Budget, Used: math.NaN(), Length: longLen},
	}}
}

func testPlacer(seed uint64, p Params) *Placer {
	p.SubagentAffinity = true
	if p.PriorRate == 0 {
		p.PriorRate = 9
	}
	if p.PriorCapacity == nil {
		p.PriorCapacity = testPrior
	}
	if p.CacheTTL == 0 {
		p.CacheTTL = time.Hour
	}
	return NewPlacer(p, rand.New(rand.NewPCG(seed, 7)), nil)
}

func boundTo(p *Placer, scope, session string) string {
	b, _ := p.Lookup(scope, "", session)
	return b.Account
}

func route(p *Placer, now time.Time, session string, cands []Candidate) (string, Rule) {
	d := p.Route(now, Request{Scope: "t", Session: session}, cands)
	if d.Index < 0 {
		return "", d.Rule
	}
	return cands[d.Index].ID, d.Rule
}

// bruteCommitted sums the decayed rate of every binding to id, and of the
// requests served there untracked: the definition of C_a.
func bruteCommitted(p *Placer, id string, now time.Time) float64 {
	sum := 0.0
	for _, b := range p.Bindings() {
		if b.Account == id {
			sum += p.decay(b.Requests, b.LastUsed, now) / p.p.Tau.Hours()
		}
	}
	if a, ok := p.accounts[id]; ok {
		sum += p.decay(a.loose, a.looseT, now) / p.p.Tau.Hours()
	}
	return sum
}

func TestCommittedBurnMatchesLedger(t *testing.T) {
	for seed := range uint64(20) {
		rng := rand.New(rand.NewPCG(seed, 99))
		p := testPlacer(seed, Params{Sessions: 40})
		now := t0
		ids := []string{"a", "b", "c", "d"}
		for step := range 3000 {
			now = now.Add(time.Duration(rng.IntN(90)) * time.Second)
			var cands []Candidate
			for i, id := range ids {
				if rng.IntN(8) == 0 { // occasionally not a candidate: forces M1
					continue
				}
				cands = append(cands, acct(id, i/2, rng.Float64()*0.9, rng.Float64()*0.8, now))
			}
			if len(cands) == 0 {
				continue
			}
			if rng.IntN(20) == 0 {
				p.Forget(ids[rng.IntN(len(ids))], now)
			} else {
				route(p, now, fmt.Sprint("s", rng.IntN(120)), cands)
			}
			if step%37 == 0 {
				for _, id := range ids {
					got, want := p.Committed(id, now), bruteCommitted(p, id, now)
					if math.Abs(got-want) > 1e-9*math.Max(1, want) {
						t.Fatalf("seed %d step %d: C_%s = %.12f, ledger sum %.12f", seed, step, id, got, want)
					}
				}
			}
		}
	}
}

// A hot session changes account only when its account is not a candidate
// (M1), whatever the readings, targets or drain state do.
func TestHotSessionMovesOnlyForHardCause(t *testing.T) {
	for seed := range uint64(30) {
		rng := rand.New(rand.NewPCG(seed, 3))
		p := testPlacer(seed, Params{})
		now := t0
		ids := []string{"p1", "p2", "p3", "b1"}
		last := map[string]time.Time{}
		for range 2000 {
			now = now.Add(time.Duration(1+rng.IntN(240)) * time.Second)
			var cands []Candidate
			dropped := map[string]bool{}
			for i, id := range ids {
				if rng.IntN(10) == 0 {
					dropped[id] = true
					continue
				}
				// Readings below the hard limit jump around, over target too.
				cands = append(cands, acct(id, i/3, rng.Float64()*0.99, rng.Float64()*0.99, now))
			}
			if len(cands) == 0 {
				continue
			}
			sid := fmt.Sprint("s", rng.IntN(15))
			before := boundTo(p, "t", sid)
			if seen, ok := last[sid]; !ok || now.Sub(seen) >= time.Hour {
				before = "" // cold: any move is free
			}
			last[sid] = now
			after, rule := route(p, now, sid, cands)
			if before != "" && before != after && !dropped[before] {
				t.Fatalf("seed %d: hot session %s moved %s -> %s by %s without a hard cause", seed, sid, before, after, rule)
			}
			if before != "" && rule != RuleHot && rule != RuleHardMove {
				t.Fatalf("seed %d: hot session took rule %s", seed, rule)
			}
		}
	}
}

func TestPlacementRespectsTierOrder(t *testing.T) {
	for seed := range uint64(30) {
		rng := rand.New(rand.NewPCG(seed, 5))
		p := testPlacer(seed, Params{})
		now := t0
		for n := range 1500 {
			now = now.Add(time.Duration(rng.IntN(30)) * time.Second)
			cands := []Candidate{
				acct("p1", 0, rng.Float64(), 0.2, now), acct("p2", 0, rng.Float64(), 0.2, now),
				acct("b1", 1, 0.1, 0.1, now), acct("x1", 2, 0.1, 0.1, now),
			}
			_, _, best, _, _ := p.prepare(now, Request{Scope: "t"}, cands)
			d := p.Route(now, Request{Scope: "t", Session: fmt.Sprint("new", n)}, cands)
			if d.Rule != RulePlaced {
				t.Fatalf("rule %s for a new session", d.Rule)
			}
			if cands[d.Index].Tier != best {
				t.Fatalf("seed %d: placed on tier %d while tier %d had a placeable account", seed, cands[d.Index].Tier, best)
			}
		}
	}
}

func TestColdSessionReturnsFromBackupToPrimary(t *testing.T) {
	p := testPlacer(1, Params{SessionTTL: 3 * time.Hour})
	now := t0
	full := []Candidate{acct("p1", 0, 0.97, 0.5, now), acct("b1", 1, 0.1, 0.1, now)}
	if id, _ := route(p, now, "s", full); id != "b1" {
		t.Fatalf("primary over target: placed on %s, want backup", id)
	}
	recovered := func() []Candidate { return []Candidate{acct("p1", 0, 0.0, 0.5, now), acct("b1", 1, 0.1, 0.1, now)} }
	now = now.Add(5 * time.Minute)
	if id, rule := route(p, now, "s", recovered()); id != "b1" || rule != RuleHot {
		t.Fatalf("hot session: %s by %s, want b1 by M0", id, rule)
	}
	now = now.Add(61 * time.Minute)
	d := p.Route(now, Request{Scope: "t", Session: "s"}, recovered())
	if d.Rule != RuleColdMove || d.From != "b1" || d.Warm {
		t.Fatalf("cold session: %+v, want a cold move from b1", d)
	}
	now = now.Add(61 * time.Minute)
	if id, rule := route(p, now, "s", recovered()); id != "p1" || rule != RuleStay {
		t.Fatalf("cold session in best tier: %s by %s, want p1 by M3", id, rule)
	}
}

// chiSquare fails when draws stray from weights at p < 0.001 with two
// degrees of freedom.
func chiSquare(t *testing.T, draw func() int, weights []float64) {
	t.Helper()
	const n = 100000
	counts := make([]float64, len(weights))
	for range n {
		counts[draw()]++
	}
	total := 0.0
	for _, w := range weights {
		total += w
	}
	stat := 0.0
	for i, w := range weights {
		exp := n * w / total
		stat += (counts[i] - exp) * (counts[i] - exp) / exp
	}
	if stat > 13.8 {
		t.Fatalf("chi-square %.1f; counts %v, weights %v", stat, counts, weights)
	}
}

func TestPlacementDistribution(t *testing.T) {
	now := t0
	for name, commit := range map[string][]float64{"spare": nil, "deficit": {500, 500, 500}} {
		t.Run(name, func(t *testing.T) {
			p := testPlacer(11, Params{})
			cands := []Candidate{acct("a", 0, 0.1, 0.1, now), acct("b", 0, 0.5, 0.3, now), acct("c", 0, 0.8, 0.6, now)}
			_, _, _, view, _ := p.prepare(now, Request{}, cands)
			want := make([]float64, len(view))
			spare := false
			for i := range view {
				if commit != nil {
					view[i].acc.mass, view[i].acc.t = commit[i], now
				}
				capacity := func(w string) float64 { return 1 / view[i].acc.learn[w].kappa }
				pace := Pace(cands[i], capacity, now)
				if res := pace - p.committed(view[i].acc, now); res > 0 {
					want[i], spare = res, true
				}
			}
			if (name == "spare") != spare {
				t.Fatalf("regime: spare=%v", spare)
			}
			if !spare {
				for i := range view {
					want[i] = headroom(view[i].rd, view[i].acc.capacityOf, target)
				}
			}
			chiSquare(t, func() int { j, _ := p.place(now, view, 0, Request{}); return j }, want)
		})
	}
}

func TestConcurrentArrivalsSpread(t *testing.T) {
	for seed := range uint64(20) {
		p := testPlacer(seed, Params{})
		counts := map[string]int{}
		const m = 300
		for n := range m { // one instant: no reading changes between them
			cands := []Candidate{acct("a", 0, 0.2, 0.2, t0), acct("b", 0, 0.2, 0.2, t0), acct("c", 0, 0.2, 0.2, t0)}
			id, _ := route(p, t0, fmt.Sprint("burst", n), cands)
			counts[id]++
		}
		for id, c := range counts {
			if share := float64(c) / m; share > 0.45 {
				t.Fatalf("seed %d: %s took %.0f%% of a burst of %d", seed, id, 100*share, m)
			}
		}
	}
}

func readings(us, ul float64, now time.Time, targets map[string]float64) []reading {
	c := acct("x", 0, us, ul, now)
	if targets != nil {
		c.Targets = targets
	}
	return readWindows(&c, now)
}

func TestOverTargetHysteresis(t *testing.T) {
	p := testPlacer(1, Params{})
	a := p.acct("x", "c", t0)
	p.observe(a, readings(0, 0, t0, nil), 1)
	flips, prev := 0, false
	rng := rand.New(rand.NewPCG(4, 4))
	for range 1000 {
		u := 0.95 + (rng.Float64()-0.5)*0.03 // inside target - band .. target + band
		p.placeable(a, readings(u, 0.1, t0, nil), 9, t0)
		if a.over != prev {
			flips++
			prev = a.over
		}
	}
	if flips != 1 {
		t.Fatalf("over-target flipped %d times while use jittered inside the band", flips)
	}
	p.placeable(a, readings(0.5, 0.1, t0, nil), 9, t0)
	if a.over {
		t.Fatal("over-target did not clear below the band")
	}
}

func TestDrainBandAvoidsFlapping(t *testing.T) {
	p := testPlacer(1, Params{})
	a := p.acct("x", "c", t0)
	full := map[string]float64{"short": 1, "long": 1}
	p.observe(a, readings(0, 0, t0, full), 1) // K = 500 short
	a.mass, a.t = 30*p.p.Tau.Hours(), t0      // C = 30 requests per hour
	flips, prev := 0, false
	for i := range 400 {
		left := 39 + 8*math.Sin(float64(i)) // 31 .. 47: inside the band after entry
		p.placeable(a, readings(1-left/500, 0.1, t0, full), 9, t0)
		if a.drain != prev {
			flips++
			prev = a.drain
		}
	}
	if flips != 1 {
		t.Fatalf("drain flipped %d times inside its band", flips)
	}
}

func TestDrainTriggersBeforeLimit(t *testing.T) {
	p := testPlacer(1, Params{})
	now := t0
	full := map[string]float64{"short": 1, "long": 1}
	firstDrain := -1.0
	for u := 0.5; u < 1; u += 0.01 {
		a, b := acct("a", 0, u, 0.1, now), acct("b", 0, 0.1, 0.1, now)
		a.Targets, b.Targets = full, full
		for n := range 40 { // load both accounts with sessions
			route(p, now, fmt.Sprintf("u%.2f-%d", u, n), []Candidate{a, b})
		}
		if p.accounts["a"].drain && firstDrain < 0 {
			firstDrain = u
		}
		now = now.Add(time.Minute)
	}
	if firstDrain < 0 || firstDrain >= 0.99 {
		t.Fatalf("drain fired at u=%.2f; want well before the limit", firstDrain)
	}
}

func TestOverflowSamplesByHeadroomToLimit(t *testing.T) {
	p := testPlacer(2, Params{})
	counts := map[string]int{}
	for n := range 2000 {
		cands := []Candidate{acct("near", 0, 0.999, 0.5, t0), acct("over", 0, 0.96, 0.5, t0), acct("bk", 1, 0.97, 0.5, t0)}
		id, rule := route(p, t0, fmt.Sprint("o", n), cands)
		if rule != RuleOverflow {
			t.Fatalf("rule %s", rule)
		}
		counts[id]++
	}
	if counts["bk"] != 0 {
		t.Fatalf("overflow skipped to the backup tier: %v", counts)
	}
	if counts["over"] <= 10*counts["near"] {
		t.Fatalf("overflow did not favour the account with more left before its limit: %v", counts)
	}
}

func TestOverflowSkipsSpentTier(t *testing.T) {
	p := testPlacer(2, Params{})
	for n := range 200 {
		cands := []Candidate{acct("spent", 0, 1, 0.5, t0), acct("bk", 1, 0.97, 0.5, t0)}
		if id, _ := route(p, t0, fmt.Sprint("o", n), cands); id != "bk" {
			t.Fatalf("placed on %s while the backup tier had quota", id)
		}
	}
}

func TestLedgerEvictsColdAtCapacity(t *testing.T) {
	p := testPlacer(1, Params{Sessions: 50, ScopeSessions: 50, SessionTTL: 24 * time.Hour, CacheTTL: time.Minute})
	now := t0
	for n := range 500 {
		now = now.Add(2 * time.Minute) // every earlier session is cold
		route(p, now, fmt.Sprint("s", n), []Candidate{acct("a", 0, 0.1, 0.1, now)})
	}
	if got := len(p.Bindings()); got != 50 {
		t.Fatalf("ledger holds %d sessions, capacity 50", got)
	}
	if got, want := p.Committed("a", now), bruteCommitted(p, "a", now); math.Abs(got-want) > 1e-9*want {
		t.Fatalf("eviction left C = %v, ledger %v", got, want)
	}
	if boundTo(p, "t", "s499") == "" || boundTo(p, "t", "s0") != "" {
		t.Fatal("the LRU evicted the wrong end")
	}
}

// A full ledger of hot sessions takes no new one: it is served untracked on
// its hashed account, and keeps that account once the ledger can take it.
func TestFullLedgerNeverEvictsHot(t *testing.T) {
	p := testPlacer(1, Params{Sessions: 4, ScopeSessions: 4})
	cands := func() []Candidate {
		return []Candidate{acct("a", 0, 0.1, 0.1, t0), acct("b", 0, 0.1, 0.1, t0), acct("c", 0, 0.1, 0.1, t0)}
	}
	for n := range 4 {
		route(p, t0, fmt.Sprint("hot", n), cands())
	}
	first, rule := route(p, t0, "late", cands())
	if rule != RuleUntracked || len(p.Bindings()) != 4 {
		t.Fatalf("full ledger: %s with %d bindings", rule, len(p.Bindings()))
	}
	for range 5 {
		if id, _ := route(p, t0, "late", cands()); id != first {
			t.Fatalf("untracked session moved %s -> %s", first, id)
		}
	}
	later := t0.Add(61 * time.Minute) // the others went cold and expired
	d := p.Route(later, Request{Scope: "t", Session: "late"}, cands())
	if cands()[d.Index].ID != first || boundTo(p, "t", "late") != first {
		t.Fatalf("admitted session left its hashed account %s for %s", first, cands()[d.Index].ID)
	}
}

func TestLedgerExpiresIdleSessions(t *testing.T) {
	p := testPlacer(1, Params{SessionTTL: 30 * time.Minute})
	route(p, t0, "s", []Candidate{acct("a", 0, 0.1, 0.1, t0)})
	at := func(d time.Duration) {
		now := t0.Add(d)
		route(p, now, fmt.Sprint("other", d), []Candidate{acct("a", 0, 0.1, 0.1, now)})
	}
	at(45 * time.Minute)
	if boundTo(p, "t", "s") == "" {
		t.Fatal("expiry dropped a session whose cache is still warm")
	}
	at(61 * time.Minute)
	if boundTo(p, "t", "s") != "" {
		t.Fatal("idle session outlived both the ledger and cache lifetimes")
	}
}

func TestCacheTTLs(t *testing.T) {
	p := testPlacer(1, Params{CacheTTL: 5 * time.Minute, SessionTTL: 3 * time.Hour})
	full := []Candidate{acct("p1", 0, 0.97, 0.5, t0), acct("b1", 1, 0.1, 0.1, t0)}
	p.Route(t0, Request{Scope: "t", Session: "short"}, full)
	p.Route(t0, Request{Scope: "t", Session: "long", CacheTTL: time.Hour}, full)
	now := t0.Add(10 * time.Minute)
	recovered := []Candidate{acct("p1", 0, 0, 0.5, now), acct("b1", 1, 0.1, 0.1, now)}
	if d := p.Route(now, Request{Scope: "t", Session: "short"}, recovered); d.Rule != RuleColdMove {
		t.Fatalf("a session past its 5m lifetime took %s", d.Rule)
	}
	if d := p.Route(now, Request{Scope: "t", Session: "long"}, recovered); d.Rule != RuleHot {
		t.Fatalf("a session that asked for 1h took %s", d.Rule)
	}
}

func TestSubagentJoinsParentAccount(t *testing.T) {
	p := testPlacer(3, Params{})
	cands := []Candidate{acct("a", 0, 0.1, 0.1, t0), acct("b", 0, 0.1, 0.1, t0), acct("c", 0, 0.1, 0.1, t0)}
	parent, _ := route(p, t0, "parent", cands)
	for n := range 20 {
		d := p.Route(t0, Request{Scope: "t", Session: fmt.Sprint("sub", n), Parent: "parent"}, cands)
		if d.Rule != RuleSubagent || cands[d.Index].ID != parent {
			t.Fatalf("subagent: %s by %s, want %s", cands[d.Index].ID, d.Rule, parent)
		}
	}
	// Not where a new session could not go.
	over := []Candidate{acct(parent, 0, 0.99, 0.1, t0), acct("z", 0, 0.1, 0.1, t0)}
	if d := p.Route(t0, Request{Scope: "t", Session: "sub-over", Parent: "parent"}, over); over[d.Index].ID == parent {
		t.Fatalf("a subagent joined its parent on an account over target: %+v", d)
	}
}

func TestSettle(t *testing.T) {
	p := testPlacer(1, Params{})
	cands := []Candidate{acct("a", 0, 0.1, 0.1, t0)}
	route(p, t0, "s", cands)
	// a fails over: the move to b is unconfirmed until a result settles it.
	now := t0.Add(time.Minute)
	moved := []Candidate{acct("b", 0, 0.1, 0.1, now)}
	d := p.Route(now, Request{Scope: "t", Session: "s"}, moved)
	if d.Rule != RuleHardMove || d.From != "a" || !d.Warm {
		t.Fatalf("hard move: %+v", d)
	}
	if b, _ := p.Lookup("t", "", "s"); b.Account != "b" || b.Previous != "a" {
		t.Fatalf("binding after the move: %+v", b)
	}
	p.Settle(now, "s", "b", false)
	if b, _ := p.Lookup("t", "", "s"); b.Account != "a" || b.Previous != "" {
		t.Fatalf("a failed move did not return: %+v", b)
	}
	if got, want := p.Committed("a", now), bruteCommitted(p, "a", now); math.Abs(got-want) > 1e-9 {
		t.Fatalf("C_a = %v, ledger %v", got, want)
	}
	p.Route(now, Request{Scope: "t", Session: "s"}, moved)
	p.Settle(now.Add(time.Second), "s", "b", true)
	if b, _ := p.Lookup("t", "", "s"); b.Account != "b" || b.Previous != "" || !b.CacheAt.Equal(now.Add(time.Second)) {
		t.Fatalf("a confirmed move: %+v", b)
	}
}

func TestStrictTierOrderMovesHotSession(t *testing.T) {
	p := testPlacer(1, Params{})
	route(p, t0, "s", []Candidate{acct("b", 1, 0.1, 0.1, t0)})
	cands := []Candidate{acct("a", 0, 0.1, 0.1, t0), acct("b", 1, 0.1, 0.1, t0)}
	if d := p.Route(t0, Request{Scope: "t", Session: "s"}, cands); d.Rule != RuleHot {
		t.Fatalf("without a chosen order a hot session stays: %+v", d)
	}
	d := p.Route(t0, Request{Scope: "t", Session: "s", StrictTierOrder: true}, cands)
	if d.Rule != RuleColdMove || cands[d.Index].ID != "a" || !d.Warm {
		t.Fatalf("a chosen order moves it to the first tier: %+v", d)
	}
}

func TestCoolingIsNotACandidate(t *testing.T) {
	p := testPlacer(1, Params{})
	route(p, t0, "s", []Candidate{acct("a", 0, 0.1, 0.1, t0)})
	a := acct("a", 0, 0.1, 0.1, t0)
	a.Cooling, a.CoolingUntil = true, t0.Add(time.Minute)
	cands := []Candidate{a, acct("b", 0, 0.1, 0.1, t0)}
	if d := p.Route(t0, Request{Scope: "t", Session: "s"}, cands); d.Rule != RuleHardMove || d.Index != 1 {
		t.Fatalf("a session on a cooling account: %+v", d)
	}
	if d := p.Route(t0, Request{Scope: "t", Session: "x"}, []Candidate{a}); d.Index != -1 {
		t.Fatalf("only a cooling account: %+v", d)
	}
	a.CoolingUntil = t0.Add(-time.Second) // the cooldown has ended
	if d := p.Route(t0, Request{Scope: "t", Session: "y"}, []Candidate{a}); d.Index != 0 {
		t.Fatalf("a cooldown that ended: %+v", d)
	}
}

func TestExhaustedAtCeiling(t *testing.T) {
	p := testPlacer(1, Params{})
	route(p, t0, "s", []Candidate{acct("a", 0, 0.1, 0.1, t0)})
	a := acct("a", 0, 0.7, 0.1, t0)
	a.Ceilings = map[string]float64{"short": 0.7}
	cands := []Candidate{a, acct("b", 0, 0.1, 0.1, t0)}
	if d := p.Route(t0, Request{Scope: "t", Session: "s"}, cands); d.Rule != RuleHardMove || d.Index != 1 {
		t.Fatalf("a hot session on an account at its ceiling: %+v", d)
	}
	// Alone, a spent account still serves: the refusal records its reset.
	if d := p.Route(t0, Request{Scope: "t", Session: "x"}, []Candidate{a}); d.Index != 0 {
		t.Fatalf("the only account, spent: %+v", d)
	}
}

func TestKeepalive(t *testing.T) {
	now := t0
	cands := func(ul float64) []Candidate {
		return []Candidate{acct("a", 0, 0.1, ul, now), acct("b", 0, 0.1, 0.1, now), acct("k", 1, 0.1, 0.1, now)}
	}
	setup := func() *Placer {
		p := testPlacer(1, Params{SessionTTL: 3 * time.Hour})
		p.Route(now, Request{Scope: "t", Session: "s"}, []Candidate{acct("a", 0, 0.1, 0.1, now)})
		p.Route(now, Request{Scope: "t", Session: "backup"}, []Candidate{acct("k", 1, 0.1, 0.1, now)})
		return p
	}
	spent := acct("a", 0, 1, 0.1, now)
	credit := Candidate{ID: "cr", Class: "credit", Tier: 0, Weight: 1, Capacity: map[string]float64{"credit": 100},
		Windows: []quota.Window{{Name: "credit", Kind: quota.Credit, Used: 0.1, ResetsAt: now.Add(240 * time.Hour), ObservedAt: now}}}
	for _, tc := range []struct {
		name  string
		at    time.Duration
		req   Request
		cands []Candidate
		want  Decline
	}{
		{"served", time.Minute, Request{Session: "s"}, cands(0.1), DeclineNone},
		{"no session", time.Minute, Request{}, cands(0.1), DeclineUnbound},
		{"unknown", time.Minute, Request{Session: "nope"}, cands(0.1), DeclineUnbound},
		{"not a candidate", time.Minute, Request{Session: "s"}, cands(0.1)[1:], DeclineUnavailable},
		{"cold", 2 * time.Hour, Request{Session: "s"}, cands(0.1), DeclineCold},
		{"over target", time.Minute, Request{Session: "s"}, cands(0.91), DeclineOverTarget},
		{"exhausted", time.Minute, Request{Session: "s"}, []Candidate{spent, acct("b", 0, 0.1, 0.1, now)}, DeclineExhausted},
		{"not the best tier", time.Minute, Request{Session: "backup"}, cands(0.1), DeclineMove},
		{"nothing placeable, overflow tier", time.Minute, Request{Session: "s"}, []Candidate{acct("a", 0, 0.1, 0.91, now)}, DeclineNone},
		{"credit", time.Minute, Request{Session: "c"}, []Candidate{credit}, DeclineCredit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := setup()
			p.Route(now, Request{Scope: "t", Session: "c"}, []Candidate{credit})
			tc.req.Scope = "t"
			at := now.Add(tc.at)
			before := p.Bindings()
			if got := p.CheckKeepalive(at, tc.req, tc.cands); got != tc.want {
				t.Fatalf("CheckKeepalive = %q, want %q", got, tc.want)
			}
			if after := p.Bindings(); fmt.Sprint(after) != fmt.Sprint(before) {
				t.Fatalf("CheckKeepalive changed the ledger:\n%v\n%v", before, after)
			}
			i, got := p.Keepalive(at, tc.req, tc.cands)
			if got != tc.want || (got == DeclineNone) != (i >= 0) {
				t.Fatalf("Keepalive = %d %q, want %q", i, got, tc.want)
			}
			if got != DeclineNone {
				if after := p.Bindings(); fmt.Sprint(after) != fmt.Sprint(before) {
					t.Fatal("a declined keep-alive changed the ledger")
				}
			}
		})
	}
}

func TestCreditBehindPaceTakesNewSessions(t *testing.T) {
	p := testPlacer(1, Params{})
	// Pace 1e5 / (240h * 0.85) is about 490 requests per hour; twenty
	// sessions commit 300.
	credit := Candidate{ID: "cr", Class: "credit", Weight: 1, Capacity: map[string]float64{"credit": 100000},
		Windows: []quota.Window{{Name: "credit", Kind: quota.Credit, Used: 0, ResetsAt: t0.Add(240 * time.Hour), ObservedAt: t0}}}
	for n := range 20 {
		cands := []Candidate{acct("a", 0, 0.1, 0.1, t0), credit}
		if id, _ := route(p, t0, fmt.Sprint("s", n), cands); id != "cr" {
			t.Fatalf("session %d went to %s while the credit window was behind its pace", n, id)
		}
	}
}

func TestBindingsRoundTrip(t *testing.T) {
	p := testPlacer(1, Params{})
	cands := []Candidate{acct("a", 0, 0.1, 0.1, t0), acct("b", 0, 0.1, 0.1, t0), acct("c", 0, 0.1, 0.1, t0)}
	for n := range 30 {
		p.Route(t0.Add(time.Duration(n)*time.Second), Request{Scope: fmt.Sprint("t", n%3), Session: fmt.Sprint("s", n)}, cands)
	}
	// One move left unconfirmed restores to the account it left.
	now := t0.Add(time.Minute)
	p.Route(now, Request{Scope: "t0", Session: "s0"}, []Candidate{acct("z", 0, 0.1, 0.1, now)})
	moved, _ := p.Lookup("t0", "", "s0")
	saved := p.Bindings()

	q := testPlacer(2, Params{})
	if n := q.Restore(saved, now); n != len(saved) {
		t.Fatalf("restored %d of %d", n, len(saved))
	}
	for _, b := range saved {
		want := b.Account
		if b.Previous != "" {
			want = b.Previous
		}
		if got := boundTo(q, b.Scope, b.Session); got != want {
			t.Fatalf("%s/%s restored to %s, want %s", b.Scope, b.Session, got, want)
		}
	}
	if b, _ := q.Lookup("t0", "", "s0"); b.Account != moved.Previous || b.Previous != "" {
		t.Fatalf("unconfirmed move restored as %+v", b)
	}
	for _, id := range []string{"a", "b", "c"} {
		if got, want := q.Committed(id, now), bruteCommitted(q, id, now); math.Abs(got-want) > 1e-9 {
			t.Fatalf("restored C_%s = %v, ledger %v", id, got, want)
		}
	}
	for n := 1; n < 30; n++ {
		d := q.Route(now, Request{Scope: fmt.Sprint("t", n%3), Session: fmt.Sprint("s", n)}, cands)
		if d.Rule != RuleHot {
			t.Fatalf("restored session s%d took %s", n, d.Rule)
		}
	}
	// A stale copy never undoes a newer move; a later binding moves it.
	b, _ := q.Lookup("t1", "", "s1")
	stale, newer := b, b
	stale.Account, stale.Bound = "x", b.Bound.Add(-time.Second)
	newer.Account, newer.Bound = "y", now.Add(time.Second)
	if q.Restore([]Binding{stale}, now) != 0 || boundTo(q, "t1", "s1") != b.Account {
		t.Fatal("a binding bound earlier replaced the ledger's")
	}
	if q.Restore([]Binding{newer}, now) != 1 || boundTo(q, "t1", "s1") != "y" {
		t.Fatal("a binding bound later did not replace the ledger's")
	}
	// Cold bindings and a full ledger are skipped, newest first.
	if n := testPlacer(3, Params{}).Restore(saved, now.Add(2*time.Hour)); n != 0 {
		t.Fatalf("restored %d cold bindings", n)
	}
	r := testPlacer(3, Params{Sessions: 5, ScopeSessions: 5})
	if n := r.Restore(saved, now); n != 5 {
		t.Fatalf("restored %d into a ledger of 5", n)
	}
	for _, b := range r.Bindings() {
		if b.LastUsed.Before(t0.Add(25 * time.Second)) {
			t.Fatalf("kept %s from %s over a newer one", b.Session, b.LastUsed)
		}
	}
}

func TestAdopt(t *testing.T) {
	p := testPlacer(1, Params{})
	cands := []Candidate{acct("a", 0, 0.1, 0.1, t0), acct("b", 0, 0.1, 0.1, t0)}
	for n := range 3 {
		route(p, t0.Add(time.Duration(n)*time.Second), fmt.Sprint("s", n), cands)
	}
	now := t0.Add(time.Minute)
	before := p.Committed("b", now)
	// A session the ledger does not hold joins at the front, with no request
	// count and no cache time of its own.
	other := Binding{Scope: "t", Session: "n", Account: "b", Class: "c", Requests: 5, Count: 7,
		LastUsed: t0.Add(30 * time.Second), Started: t0, Bound: t0, CacheAt: t0.Add(20 * time.Second)}
	if !p.Adopt(other, now) {
		t.Fatal("a hot binding was not adopted")
	}
	got := p.Bindings()[0]
	if got.Session != "n" || got.Account != "b" || got.Requests != 0 || got.Count != 0 || !got.CacheAt.IsZero() ||
		!got.LastUsed.Equal(other.LastUsed) || !got.Started.Equal(t0) {
		t.Fatalf("adopted as %+v", got)
	}
	if c := p.Committed("b", now); c != before {
		t.Fatalf("adopting changed C_b from %v to %v", before, c)
	}
	// Restore, for a bulk reload, puts the same binding at the back.
	q := testPlacer(1, Params{})
	for n := range 3 {
		route(q, t0.Add(time.Duration(n)*time.Second), fmt.Sprint("s", n), cands)
	}
	if q.Restore([]Binding{other}, now); q.Bindings()[3].Session != "n" {
		t.Fatal("Restore did not put the binding at the back")
	}
	// A held session moves only to a binding bound later, measuring its
	// cache from the binding's last use.
	held, _ := p.Lookup("t", "", "s1")
	to := "a"
	if held.Account == "a" {
		to = "b"
	}
	stale := Binding{Scope: "t", Session: "s1", Account: to, LastUsed: now, Bound: held.Bound}
	if p.Adopt(stale, now) || boundTo(p, "t", "s1") != held.Account {
		t.Fatal("a binding bound no later moved the session")
	}
	newer := stale
	newer.Bound = now
	if !p.Adopt(newer, now) {
		t.Fatal("a binding bound later did not move the session")
	}
	if b, _ := p.Lookup("t", "", "s1"); b.Account != to || !b.CacheAt.Equal(now) || b.Requests != held.Requests {
		t.Fatalf("moved as %+v from %+v", b, held)
	}
	for _, id := range []string{"a", "b"} {
		if got, want := p.Committed(id, now), bruteCommitted(p, id, now); math.Abs(got-want) > 1e-9 {
			t.Fatalf("C_%s = %v, ledger %v", id, got, want)
		}
	}
	// An account first seen in a binding takes its class.
	fresh := Binding{Scope: "t", Session: "s2", Account: "z", Class: "c", LastUsed: now, Bound: now.Add(time.Second)}
	if !p.Adopt(fresh, now) {
		t.Fatal("a move to an unseen account was not adopted")
	}
	if b, _ := p.Lookup("t", "", "s2"); b.Class != "c" {
		t.Fatalf("unseen account bound as %+v", b)
	}
	// Cold, invalid and unnamed bindings, and a full ledger, are skipped.
	for _, b := range []Binding{
		{Scope: "t", Session: "c", Account: "a", LastUsed: now.Add(-2 * time.Hour)},
		{Scope: "t", Session: "c", Account: "a", LastUsed: now, Requests: math.NaN()},
		{Scope: "t", Session: "c", LastUsed: now},
		{Scope: "t", Account: "a", LastUsed: now},
	} {
		if p.Adopt(b, now) {
			t.Fatalf("adopted %+v", b)
		}
	}
	full := testPlacer(1, Params{Sessions: 1})
	route(full, t0, "s", cands)
	if full.Adopt(Binding{Scope: "t", Session: "n", Account: "a", LastUsed: now}, now) {
		t.Fatal("adopted into a full ledger")
	}
}

func TestPriorsRoundTrip(t *testing.T) {
	p := testPlacer(1, Params{})
	cands := []Candidate{acct("a", 0, 0.1, 0.1, t0)}
	for n := range 4 {
		p.Route(t0.Add(time.Duration(n)*time.Minute), Request{Scope: "t", Session: "s"}, cands)
	}
	p.Forget("a", t0.Add(time.Hour)) // drops the session, which teaches t's rate
	saved := p.Priors()
	v, ok := saved["t"]
	if len(saved) != 1 || !ok || v == 9 {
		t.Fatalf("Priors() = %v", saved)
	}
	saved["t"] = 1
	if p.Priors()["t"] != v {
		t.Fatal("Priors returned the Placer's own map")
	}
	saved["t"] = v

	q := testPlacer(2, Params{})
	q.prior["learned"] = 2
	in := map[string]float64{"t": v, "": 5, "learned": 7, "nan": math.NaN(), "inf": math.Inf(1), "zero": 0, "neg": -1, "u": 3}
	if n := q.RestorePriors(in); n != 2 {
		t.Fatalf("RestorePriors took %d, want 2", n)
	}
	want := map[string]float64{"t": v, "learned": 2, "u": 3}
	if got := q.Priors(); !maps.Equal(got, want) {
		t.Fatalf("Priors() = %v, want %v", got, want)
	}
	// A new session of t is charged the restored rate.
	q.Route(t0, Request{Scope: "t", Session: "x"}, cands)
	r := testPlacer(2, Params{PriorRate: v})
	r.Route(t0, Request{Scope: "t", Session: "x"}, cands)
	if a, b := q.Bindings()[0].Requests, r.Bindings()[0].Requests; a != b {
		t.Fatalf("new session charged %v, want %v", a, b)
	}
}

func TestLookupForConditionalAdmission(t *testing.T) {
	p := testPlacer(1, Params{})
	cands := []Candidate{acct("a", 0, 0.1, 0.1, t0), acct("b", 0, 0.1, 0.1, t0)}
	route(p, t0, "s", cands[:1])
	if b, ok := p.Lookup("t", "", "s"); !ok || b.Account != "a" {
		t.Fatalf("Lookup = %+v %v", b, ok)
	}
	if _, ok := p.Lookup("other", "", "s"); ok {
		t.Fatal("a session was found under another scope")
	}
}

func TestCapacityLearning(t *testing.T) {
	const trueK = 300.0 // requests per short window
	p := testPlacer(1, Params{})
	now := t0
	u := 0.0
	reset := now.Add(4 * time.Hour)
	for n := range 2000 {
		c := acct("a", 0, u, 0.1, now)
		c.Windows[0].ResetsAt = reset
		route(p, now, fmt.Sprint("s", n%20), []Candidate{c})
		if n%10 == 9 {
			u += 10 / trueK
		}
		if u > 0.9 {
			u, reset = 0, reset.Add(5*time.Hour)
		}
		now = now.Add(5 * time.Second)
	}
	perRequest := func() float64 {
		for _, w := range p.Learned()[0].Windows {
			if w.Name == "short" {
				return w.PerRequest
			}
		}
		return 0
	}
	if k := 1 / perRequest(); math.Abs(k-trueK)/trueK > 0.1 {
		t.Fatalf("learned capacity %.0f, want about %.0f", k, trueK)
	}
	// Use that arrives with nothing served since the last reading was made
	// outside the Placer, such as by the account's owner: it is not charged
	// to placed requests.
	observe := func(u float64) {
		c := acct("a", 0, u, 0.1, now)
		c.Windows[0].ResetsAt = reset
		p.Observe("a", c.Windows, 1)
	}
	observe(u + 0.01) // the requests served since the last reading
	before := perRequest()
	observe(u + 0.2)
	if perRequest() != before {
		t.Fatalf("outside use changed the per-request share %g -> %g", before, perRequest())
	}
}

func TestAddServedCountsOtherReplicas(t *testing.T) {
	p := testPlacer(1, Params{})
	route(p, t0, "s", []Candidate{acct("a", 0, 0.1, 0.1, t0)})
	// Another replica served 99 requests besides this one.
	p.AddServed("a", 99)
	route(p, t0, "s", []Candidate{acct("a", 0, 0.1+100.0/500*0.5, 0.1, t0)})
	l := p.Learned()[0]
	want := (1-0.2)/500 + 0.2*(100.0/500*0.5)/100
	for _, w := range l.Windows {
		if w.Name == "short" && math.Abs(w.PerRequest-want) > 1e-12 {
			t.Fatalf("per request %g, want %g", w.PerRequest, want)
		}
	}
}

func TestLearnedRoundTrip(t *testing.T) {
	p := testPlacer(1, Params{})
	now := t0
	for n := range 50 {
		route(p, now, "s", []Candidate{acct("a", 0, 0.1+float64(n)*0.005, 0.1, now)})
		now = now.Add(time.Minute)
	}
	saved := p.Learned()
	q := testPlacer(2, Params{})
	bad := Learned{Account: "bad", Windows: []LearnedWindow{{Name: "short", PerRequest: math.NaN()}}}
	if n := q.RestoreLearned(append(saved, bad, Learned{})); n != len(saved) {
		t.Fatalf("restored %d of %d", n, len(saved))
	}
	if fmt.Sprint(q.Learned()) != fmt.Sprint(saved) {
		t.Fatalf("round trip:\n%v\n%v", q.Learned(), saved)
	}
	if q.RestoreLearned(saved) != 0 {
		t.Fatal("restored over an account already seen")
	}
}

func TestFreshRamp(t *testing.T) {
	p := testPlacer(1, Params{FreshRamp: 2})
	now := t0
	old := func() Candidate {
		c := acct("old", 0, 0.5, 0.5, now)
		c.Weight = 10 // room for every session below, so it never drains
		return c
	}
	route(p, now, "warm", []Candidate{old()})
	now = now.Add(10 * time.Minute) // past FreshGrace: the next account is new
	blind, reads := 0, 0
	for n := range 100 {
		d := p.Route(now, Request{Scope: "t", Session: fmt.Sprint("s", n)}, []Candidate{old(), unread("new", 0)})
		if d.Index == 1 {
			blind++
		}
		if d.ReadNow {
			reads++
		}
	}
	if blind != 2 || reads != 1 {
		t.Fatalf("new account took %d sessions blind and asked %d reads, want 2 and 1", blind, reads)
	}
	// Alone, it is never starved.
	if id, _ := route(p, now, "alone", []Candidate{unread("new", 0)}); id != "new" {
		t.Fatalf("placed on %s", id)
	}
	// Unsteered accounts never read, so the ramp does not hold them.
	u := unread("free", 0)
	u.Unsteered = true
	for n := range 10 {
		route(p, now, fmt.Sprint("u", n), []Candidate{u})
	}
	if p.accounts["free"].blind != 0 {
		t.Fatal("the ramp counted an unsteered account")
	}
}

func TestUntrackedHashStableAcrossPlacers(t *testing.T) {
	seed := []byte("shared")
	cands := []Candidate{acct("a", 0, 0.1, 0.1, t0), acct("b", 0, 0.1, 0.1, t0), acct("c", 0, 0.1, 0.1, t0)}
	pick := func(rngSeed uint64, session string) string {
		p := NewPlacer(Params{Sessions: 1, ScopeSessions: 1, HashSeed: seed, PriorRate: 9, PriorCapacity: testPrior, CacheTTL: time.Hour},
			rand.New(rand.NewPCG(rngSeed, 0)), nil)
		p.Route(t0, Request{Scope: "t", Session: "filler"}, cands)
		d := p.Route(t0, Request{Scope: "t", Session: session}, cands)
		if d.Rule != RuleUntracked {
			t.Fatalf("rule %s", d.Rule)
		}
		return cands[d.Index].ID
	}
	seen := map[string]bool{}
	for n := range 30 {
		s := fmt.Sprint("s", n)
		a, b := pick(1, s), pick(2, s)
		if a != b {
			t.Fatalf("session %s hashed to %s and %s", s, a, b)
		}
		seen[a] = true
	}
	if len(seen) < 2 {
		t.Fatal("the hash put every session on one account")
	}
}

type remote map[string]float64

func (r remote) Burn(account string, _ time.Time) float64 { return r[account] }

func TestRemoteLoadCountsTowardPlacement(t *testing.T) {
	p := NewPlacer(Params{PriorRate: 9, PriorCapacity: testPrior}, rand.New(rand.NewPCG(1, 1)), remote{"a": 5000})
	for n := range 20 { // b keeps room for twenty sessions
		cands := []Candidate{acct("a", 0, 0.1, 0.1, t0), acct("b", 0, 0.1, 0.1, t0)}
		if id, _ := route(p, t0, fmt.Sprint("s", n), cands); id != "b" {
			t.Fatalf("placed on %s, which other replicas fill", id)
		}
	}
	if p.Committed("a", t0) != 0 {
		t.Fatal("Committed counted other replicas' burn")
	}
}

func TestPace(t *testing.T) {
	now := t0
	k := func(string) float64 { return 400 }
	for _, tc := range []struct {
		name string
		w    quota.Window
		want float64
	}{
		{"read", seenWin("w", quota.Burst, 0.5, 2*time.Hour, shortLen, now), (0.9 - 0.5) * 400 / 2},
		{"unread", quota.Window{Name: "w", Used: math.NaN(), Length: shortLen}, 0.9 * 400 / 5},
		{"not started", quota.Window{Name: "w", Used: 0, Length: shortLen, ObservedAt: now}, 0.9 * 400 / 5},
		{"reset passed", seenWin("w", quota.Burst, 0.7, -time.Hour, shortLen, now), 0.9 * 400 / 4},
		{"reset passed, no length", seenWin("w", quota.Burst, 0.7, -time.Hour, 0, now), math.Inf(1)},
		{"no reset, no length", quota.Window{Name: "w", Used: 0.2, ObservedAt: now}, math.Inf(1)},
		{"a minute floor", seenWin("w", quota.Burst, 0.5, time.Second, shortLen, now), 0.4 * 400 * 60},
	} {
		c := Candidate{Windows: []quota.Window{tc.w}, Targets: map[string]float64{"w": 0.9}}
		if got := Pace(c, k, now); math.Abs(got-tc.want) > 1e-9*math.Max(1, math.Abs(tc.want)) && got != tc.want {
			t.Errorf("%s: Pace = %v, want %v", tc.name, got, tc.want)
		}
	}
	c := Candidate{Windows: []quota.Window{{Name: "cr", Kind: quota.Credit, Used: 0.5, ResetsAt: now.Add(10 * time.Hour), ObservedAt: now}},
		Capacity: map[string]float64{"cr": 200}}
	if got := Pace(c, nil, now); math.Abs(got-0.5*200/10) > 1e-9 {
		t.Errorf("known capacity: Pace = %v", got)
	}
}

func TestSampleGuards(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 1))
	if got := sample(rng, []float64{0, 0}); got != -1 {
		t.Fatalf("no positive weight: %d", got)
	}
	for range 100 {
		if got := sample(rng, []float64{1, math.Inf(1), 5, math.Inf(1)}); got != 1 && got != 3 {
			t.Fatalf("infinite weights: %d", got)
		}
	}
	// An account with no window that applies is unconstrained, not a crash.
	p := testPlacer(1, Params{})
	free := Candidate{ID: "free", Weight: 1}
	if id, _ := route(p, t0, "s", []Candidate{free, acct("a", 0, 0.1, 0.1, t0)}); id != "free" {
		t.Fatalf("placed on %s", id)
	}
}

func TestNoPriors(t *testing.T) {
	if d := DefaultParams(); d.PriorRate != 0 || d.PriorCapacity != nil {
		t.Fatalf("defaults carry priors: %v %v", d.PriorRate, d.PriorCapacity)
	}
	p := NewPlacer(Params{CacheTTL: time.Hour}, rand.New(rand.NewPCG(1, 1)), nil)
	now := t0
	route(p, now, "s", []Candidate{acct("a", 0, 0.1, 0.1, now)})
	// A new session is charged only the request it sent.
	if b, _ := p.Lookup("t", "", "s"); b.Requests != 1 {
		t.Fatalf("a new session starts at %v requests", b.Requests)
	}
	// Before any estimate a window limits neither pace nor drain; the first
	// move in use over the requests served sets it.
	if k := p.accounts["a"].capacityOf(&reading{name: "short"}); k != 0 {
		t.Fatalf("capacity %v before any observation", k)
	}
	for range 9 {
		route(p, now, "s", []Candidate{acct("a", 0, 0.1, 0.1, now)})
	}
	route(p, now, "s", []Candidate{acct("a", 0, 0.12, 0.1, now)})
	if k := p.accounts["a"].capacityOf(&reading{name: "short"}); math.Abs(k-500) > 1e-6 {
		t.Fatalf("first estimate %v, want 10 requests per 0.02 = 500", k)
	}
	// An over-target window still stops placements without any capacity.
	q := NewPlacer(Params{}, rand.New(rand.NewPCG(1, 1)), nil)
	for n := range 20 {
		if id, _ := route(q, now, fmt.Sprint("x", n), []Candidate{acct("over", 0, 0.97, 0.1, now), acct("b", 0, 0.1, 0.1, now)}); id != "b" {
			t.Fatalf("placed on %s, over its target", id)
		}
	}
}

// A new account whose capacity is not known yet stays within the fresh ramp
// after its first reading, until a capacity is learned.
func TestFreshRampHoldsUntilCapacityKnown(t *testing.T) {
	p := NewPlacer(Params{FreshRamp: 2, CacheTTL: time.Hour, PriorCapacity: map[string]map[quota.Kind]float64{"c": {quota.Burst: 5000, quota.Budget: 50000}}},
		rand.New(rand.NewPCG(1, 1)), nil)
	now := t0
	route(p, now, "warm", []Candidate{acct("old", 0, 0.5, 0.5, now)})
	now = now.Add(10 * time.Minute)
	// Read, with a window of a kind that has no prior.
	fresh := acct("new", 0, 0.1, 0.1, now)
	fresh.Windows = append(fresh.Windows, seenWin("extra", quota.KindUnknown, 0.1, 24*time.Hour, 24*time.Hour, now))
	taken := 0
	for n := range 100 {
		if id, _ := route(p, now, fmt.Sprint("s", n), []Candidate{acct("old", 0, 0.5, 0.5, now), fresh}); id == "new" {
			taken++
		}
	}
	if taken != 2 {
		t.Fatalf("the new account took %d sessions with unknown capacity, want 2", taken)
	}
}

package place

import (
	"fmt"
	"slices"
	"testing"
	"time"
)

// inTurn is acct in rotation key.
func inTurn(id, key string, tier int, now time.Time) Candidate {
	c := acct(id, tier, 0.1, 0.1, now)
	c.Rotation = key
	return c
}

func TestRotationTakesTurnsByID(t *testing.T) {
	p := testPlacer(1, Params{})
	cands := []Candidate{inTurn("c", "r", 0, t0), inTurn("a", "r", 0, t0), inTurn("b", "r", 0, t0), acct("x", 1, 0.1, 0.1, t0)}
	var got []string
	for n := range 6 {
		id, rule := route(p, t0, fmt.Sprint("s", n), cands)
		if rule != RulePlaced {
			t.Fatalf("session %d: %s", n, rule)
		}
		got = append(got, id)
	}
	if want := []string{"a", "b", "c", "a", "b", "c"}; !slices.Equal(got, want) {
		t.Fatalf("turns %v, want %v", got, want)
	}
	// A drawn turn of this rotation is taken as it is; one of another
	// rotation, or none, takes the Placer's own counter, which is at 6.
	d := p.Route(t0, Request{Scope: "t", Session: "drawn", Turn: 5, TurnKey: "r"}, cands)
	if cands[d.Index].ID != "b" {
		t.Fatalf("turn 5 went to %s, want b", cands[d.Index].ID)
	}
	d = p.Route(t0, Request{Scope: "t", Session: "other", Turn: 5, TurnKey: "q"}, cands)
	if cands[d.Index].ID != "a" || p.NextTurn("r") != 8 {
		t.Fatalf("a turn of another rotation went to %s", cands[d.Index].ID)
	}
}

func TestRotationOnlyWhenTheWholeTierTakesTurns(t *testing.T) {
	p := testPlacer(1, Params{})
	mixed := []Candidate{inTurn("a", "r", 0, t0), acct("b", 0, 0.1, 0.1, t0)}
	two := []Candidate{inTurn("a", "r", 0, t0), inTurn("b", "q", 0, t0)}
	for n := range 20 {
		route(p, t0, fmt.Sprint("m", n), mixed)
		route(p, t0, fmt.Sprint("q", n), two)
	}
	if p.NextTurn("r") != 1 || p.NextTurn("q") != 1 {
		t.Fatal("a tier not wholly in one rotation drew turns")
	}
	// Accounts that cannot take a new session are not in the turn: "b" is
	// over its target, so "a" is the tier's only placeable account.
	over := []Candidate{inTurn("a", "r", 0, t0), acct("b", 0, 0.99, 0.1, t0)}
	over[1].Rotation = "r"
	for n := range 5 {
		if id, _ := route(p, t0, fmt.Sprint("o", n), over); id != "a" {
			t.Fatalf("over-target account took turn %d", n)
		}
	}
}

func TestRotationReplacesWithOwnCounter(t *testing.T) {
	p := testPlacer(1, Params{})
	cands := []Candidate{inTurn("a", "r", 0, t0), inTurn("b", "r", 0, t0), inTurn("c", "r", 0, t0)}
	route(p, t0, "s", cands) // turn 1: a
	cooling := slices.Clone(cands)
	cooling[0].Cooling = true
	// The move is M1 and takes the next own turn, not the turn the request
	// carries: the placeable accounts are b and c, and turn 2 is c.
	d := p.Route(t0, Request{Scope: "t", Session: "s", Turn: 1, TurnKey: "r"}, cooling)
	if d.Rule != RuleHardMove || cooling[d.Index].ID != "c" {
		t.Fatalf("move: %s to %s, want m1 to c", d.Rule, cooling[d.Index].ID)
	}
	// A request with no session takes the own counter too: turn 3 of a, b, c.
	if d := p.Route(t0, Request{Turn: 1, TurnKey: "r"}, cands); cands[d.Index].ID != "c" {
		t.Fatalf("untracked went to %s, want c", cands[d.Index].ID)
	}
}

func TestClassCacheTTL(t *testing.T) {
	p := testPlacer(1, Params{CacheTTL: 5 * time.Minute, SessionTTL: 3 * time.Hour,
		ClassCacheTTL: map[string]time.Duration{"long": time.Hour, "bad": -time.Minute}})
	long := acct("l", 0, 0.1, 0.1, t0)
	long.Class = "long"
	short := acct("s", 0, 0.1, 0.1, t0)
	bad := acct("b", 0, 0.1, 0.1, t0)
	bad.Class = "bad"
	for _, c := range []Candidate{long, short, bad} {
		route(p, t0, c.ID, []Candidate{c})
	}
	now := t0.Add(10 * time.Minute)
	for _, c := range []struct {
		c    Candidate
		rule Rule
	}{{long, RuleHot}, {short, RuleStay}, {bad, RuleStay}} {
		if _, rule := route(p, now, c.c.ID, []Candidate{c.c}); rule != c.rule {
			t.Fatalf("%s after 10m: %s, want %s", c.c.ID, rule, c.rule)
		}
	}
	// A request's own lifetime only lengthens its account's.
	p.Route(now, Request{Scope: "t", Session: "ask", CacheTTL: time.Minute}, []Candidate{short})
	if _, rule := route(p, now.Add(4*time.Minute), "ask", []Candidate{short}); rule != RuleHot {
		t.Fatalf("a 1m ask shortened the 5m lifetime: %s", rule)
	}
	// The lifetime follows the session to its new account's class.
	moved := now.Add(time.Minute)
	if d := p.Route(moved, Request{Scope: "t", Session: "s"}, []Candidate{long}); d.Rule != RuleHardMove {
		t.Fatalf("move: %s", d.Rule)
	}
	if b, _ := p.Lookup("t", "", "s"); b.Class != "long" || b.CacheTTL != 0 {
		t.Fatalf("moved binding %+v", b)
	}
	if _, rule := route(p, moved.Add(30*time.Minute), "s", []Candidate{long}); rule != RuleHot {
		t.Fatalf("session on the 1h class after 30m: %s", rule)
	}
}

func TestSetParamsKeepsState(t *testing.T) {
	params := Params{CacheTTL: time.Hour, SessionTTL: 3 * time.Hour}
	p := testPlacer(1, params)
	cands := []Candidate{inTurn("a", "r", 0, t0), inTurn("b", "r", 0, t0)}
	for n := range 4 {
		route(p, t0, fmt.Sprint("s", n), cands)
	}
	p.RestorePriors(map[string]float64{"u": 3})
	before := p.Bindings()
	params.CacheTTL = 5 * time.Minute
	params.PriorRate, params.PriorCapacity, params.SubagentAffinity = 9, testPrior, true
	p.SetParams(params)
	if got := p.Bindings(); !slices.Equal(got, before) || p.Priors()["u"] != 3 {
		t.Fatal("SetParams changed the ledger or the priors")
	}
	if p.NextTurn("r") != 5 {
		t.Fatal("SetParams reset the turn counter")
	}
	// The shorter lifetime applies to sessions already bound.
	if _, rule := route(p, t0.Add(10*time.Minute), "s0", cands); rule == RuleHot {
		t.Fatal("a bound session kept the old lifetime")
	}
}

func TestSetHashSeed(t *testing.T) {
	a := testPlacer(1, Params{HashSeed: []byte("one")})
	b := testPlacer(1, Params{HashSeed: []byte("two")})
	key := sessionKey{"t", "", "s"}
	if a.keyHash(key, "x") == b.keyHash(key, "x") {
		t.Fatal("seeds collide")
	}
	b.SetHashSeed([]byte("one"))
	if a.keyHash(key, "x") != b.keyHash(key, "x") {
		t.Fatal("SetHashSeed left the old seed")
	}
	b.SetParams(Params{})
	if a.keyHash(key, "x") != b.keyHash(key, "x") {
		t.Fatal("SetParams with no seed dropped the one in use")
	}
	b.SetParams(Params{HashSeed: []byte("two")})
	if a.keyHash(key, "x") == b.keyHash(key, "x") {
		t.Fatal("SetParams kept the old seed")
	}
}

func TestAccountState(t *testing.T) {
	p := testPlacer(1, Params{})
	if _, ok := p.AccountState("a"); ok {
		t.Fatal("an unseen account has a state")
	}
	route(p, t0, "s", []Candidate{acct("a", 0, 0.97, 0.1, t0), acct("b", 0, 0.1, 0.1, t0)})
	if s, ok := p.AccountState("a"); !ok || !s.Over || s.Draining {
		t.Fatalf("over-target account: %+v %v", s, ok)
	}
	if s, _ := p.AccountState("b"); s.Over || s.Draining {
		t.Fatalf("account with room: %+v", s)
	}
	// Spent too fast for the time to its reset: draining, not over.
	drain := acct("d", 0, 0.5, 0.1, t0)
	drain.Windows[0].ResetsAt = t0.Add(4 * time.Hour)
	drain.Capacity = map[string]float64{"short": 1}
	route(p, t0, "d", []Candidate{drain})
	if s, _ := p.AccountState("d"); s.Over || !s.Draining {
		t.Fatalf("draining account: %+v", s)
	}
}

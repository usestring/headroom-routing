package place

import (
	"maps"
	"testing"
	"time"
)

func TestTickMovesOnlyTheClock(t *testing.T) {
	p := testPlacer(1, Params{SessionTTL: time.Hour, CacheTTL: 5 * time.Minute})
	cands := []Candidate{acct("a", 0, 0.1, 0.1, t0)}
	route(p, t0, "s", cands)
	later := t0.Add(3 * time.Hour)
	if got := p.Tick(later); !got.Equal(later) {
		t.Fatalf("Tick(later) = %v", got)
	}
	if got := p.Tick(t0); !got.Equal(later) {
		t.Fatalf("Tick ran the clock back to %v", got)
	}
	if len(p.Bindings()) != 1 {
		t.Fatal("Tick expired a binding")
	}
	if c, want := p.Committed("a", t0), p.Committed("a", later); c != want {
		t.Fatalf("Committed at an earlier time = %v, want the clock's %v", c, want)
	}
	route(p, t0, "", cands) // the next request expires it, at the clock
	if _, ok := p.Lookup("t", "", "s"); ok {
		t.Fatal("the binding outlived SessionTTL past the ticked clock")
	}
}

func TestLoads(t *testing.T) {
	p := testPlacer(1, Params{SessionTTL: time.Hour, CacheTTL: 5 * time.Minute})
	ab := []Candidate{acct("a", 0, 0.1, 0.1, t0), acct("b", 0, 0.1, 0.1, t0)}
	for n := range 4 {
		route(p, t0.Add(time.Duration(n)*time.Second), string(rune('p'+n)), ab)
	}
	route(p, t0, "", []Candidate{acct("c", 0, 0.1, 0.1, t0)}) // untracked
	// Another replica moved session p to d, an account this one never saw.
	b, _ := p.Lookup("t", "", "p")
	b.Account, b.Class, b.Bound = "d", "c", t0.Add(time.Minute)
	if !p.Adopt(b, t0.Add(time.Minute)) {
		t.Fatal("the move was not adopted")
	}
	want := func(now time.Time) map[string]float64 {
		out := map[string]float64{}
		for _, id := range []string{"a", "b", "c", "d", "e"} {
			if c := p.Committed(id, now); c > 0 {
				out[id] = c
			}
		}
		return out
	}
	now := t0.Add(2 * time.Minute)
	got := p.Loads(now)
	if !maps.Equal(got, want(now)) || len(got) != 4 {
		t.Fatalf("Loads = %v, want %v", got, want(now))
	}
	if c := p.Tick(time.Time{}); !c.Equal(t0.Add(time.Minute)) {
		t.Fatalf("Loads moved the clock to %v", c)
	}
	// d, which this replica knows only from the adopted move, also serves a
	// request untracked. Every session then ends: their burn leaves with
	// them, and the untracked burn decays on, d's included.
	route(p, now, "", []Candidate{acct("d", 0, 0.1, 0.1, now)})
	end := t0.Add(2 * time.Hour)
	route(p, end, "", []Candidate{acct("e", 0, 0.1, 0.1, end)})
	if n := len(p.Bindings()); n != 0 {
		t.Fatalf("%d bindings outlived SessionTTL", n)
	}
	got = p.Loads(t0)
	if _, ok := got["d"]; !ok || !maps.Equal(got, want(end)) || len(got) != 3 {
		t.Fatalf("Loads after every session ended = %v, want %v", got, want(end))
	}
	if len(NewPlacer(Params{}, nil, nil).Loads(t0)) != 0 {
		t.Fatal("an empty Placer has load")
	}
}

func TestLoadsLeavesOutRemoteBurn(t *testing.T) {
	p := NewPlacer(Params{PriorRate: 9, PriorCapacity: testPrior}, nil, remote{"a": 50, "b": 7})
	route(p, t0, "s", []Candidate{acct("a", 0, 0.1, 0.1, t0)})
	got := p.Loads(t0)
	if len(got) != 1 || got["a"] != p.Committed("a", t0) {
		t.Fatalf("Loads = %v, want a's own %v alone", got, p.Committed("a", t0))
	}
}

package place

import (
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/usestring/headroom-routing/quota"
	"github.com/usestring/headroom-routing/supply/credit"
)

// The tests below feed placement from a credit ledger, as a supplier does:
// a credit key's candidate carries only Ledger.Window and its capacity in
// requests, and a key the ledger no longer admits is left out.

// creditParams are synthetic: a request is taken to cost 1 credit and holds
// 1 credit until its charge, so a key's capacity in requests is its amount.
var creditParams = credit.Params{PriorReserve: 1, PriorPerRequest: 1}

// creditLedger has key "cr" with amount credits, refreshing at refresh.
func creditLedger(amount float64, refresh time.Time, now time.Time) *credit.Ledger {
	l := credit.NewLedger(creditParams)
	l.SetAllowances(map[string]credit.Allowance{"cr": {Amount: amount, Anchor: refresh}}, nil, now)
	return l
}

// fromLedger is key "cr" as a candidate on tier.
func fromLedger(l *credit.Ledger, tier int, now time.Time) Candidate {
	w, k := l.Window("cr", now)
	return Candidate{ID: "cr", Class: "credit", Tier: tier, Weight: 1, Windows: []quota.Window{w},
		Capacity: map[string]float64{credit.WindowName: k}}
}

// bind places n new sessions on cr alone.
func bind(t *testing.T, p *Placer, l *credit.Ledger, n int, now time.Time) {
	t.Helper()
	for i := range n {
		if id, _ := route(p, now, fmt.Sprint("bound", i), []Candidate{fromLedger(l, 0, now)}); id != "cr" {
			t.Fatalf("bound session %d went to %s", i, id)
		}
	}
}

// A credit key paces to finish CreditLead of the time to its refresh early,
// so a lead below 1 calls it behind at a committed burn that a plain pace
// to the refresh calls on pace. Behind, it takes the tier's new session
// outright; on pace, it has no spare and a subscription takes it.
func TestCreditLeadPacesAheadOfRefresh(t *testing.T) {
	for _, tc := range []struct {
		lead float64
		want string
	}{{1, "a"}, {0.5, "cr"}} {
		t.Run(fmt.Sprint("lead ", tc.lead), func(t *testing.T) {
			p := testPlacer(1, Params{CreditLead: tc.lead})
			probe := creditLedger(1000, t0.Add(1000*time.Hour), t0)
			bind(t, p, probe, 2, t0)
			c := p.Committed("cr", t0)
			// A refresh where the plain pace is 3/4 of the committed burn,
			// and so half of it ahead is 3/2.
			w, k := probe.Window("cr", t0)
			left := time.Duration((1 - w.Used) * k / (0.75 * c) * float64(time.Hour))
			l := creditLedger(1000, t0.Add(left), t0)
			if got := fromLedger(l, 0, t0).Windows[0].ResetsAt; !got.Equal(t0.Add(left)) {
				t.Fatalf("refresh %v, want %v", got, t0.Add(left))
			}
			// One draw: placing it raises the committed burn on whichever
			// account takes it.
			cands := []Candidate{acct("a", 0, 0.1, 0.1, t0), fromLedger(l, 0, t0)}
			if id, _ := route(p, t0, "new", cands); id != tc.want {
				t.Fatalf("a new session went to %s, want %s", id, tc.want)
			}
		})
	}
}

// Unused credit is lost at the refresh, so a credit window drains only on
// what its bound sessions will send in about Tau, not over the drain
// horizon. With credit left for ten requests and two bound sessions, the
// credit key keeps taking its tier's new sessions while a budget window
// read the same would drain and send them to the next tier.
func TestCreditDrainsOnlyOnTauOfBurn(t *testing.T) {
	now := t0
	l := creditLedger(11, now.Add(200*time.Hour), now)
	w, k := l.Window("cr", now)
	if left := (1 - w.Used) * k; left < 9.99 || left > 10.01 {
		t.Fatalf("credit left %v requests, want 10", left)
	}
	for _, tc := range []struct {
		name string
		kind quota.Kind
		want string
	}{{"credit", quota.Credit, "cr"}, {"budget", quota.Budget, "b"}} {
		t.Run(tc.name, func(t *testing.T) {
			p := testPlacer(1, Params{})
			cr := func() Candidate {
				c := fromLedger(l, 0, now)
				c.Windows[0].Kind = tc.kind
				return c
			}
			for i := range 2 {
				route(p, now, fmt.Sprint("bound", i), []Candidate{cr()})
			}
			// Committed burn and the prior make about 27 requests an hour:
			// 4.5 in Tau, under the 10 left; 27 in the horizon, over them.
			if id, _ := route(p, now, "new", []Candidate{cr(), acct("b", 1, 0.1, 0.1, now)}); id != tc.want {
				t.Fatalf("a new session went to %s, want %s", id, tc.want)
			}
		})
	}
}

// A keep-alive never spends credit: a session bound to a credit key is
// declined, and still is once the ledger refuses the key and the caller
// leaves it out of the candidates.
func TestCreditKeepaliveDeclined(t *testing.T) {
	now := t0
	l := creditLedger(5, now.Add(100*time.Hour), now)
	p := testPlacer(1, Params{SessionTTL: 3 * time.Hour})
	bind(t, p, l, 1, now)
	req := Request{Scope: "t", Session: fmt.Sprint("bound", 0)}
	if i, why := p.Keepalive(now.Add(time.Minute), req, []Candidate{fromLedger(l, 0, now)}); i >= 0 || why != DeclineCredit {
		t.Fatalf("keep-alive on a credit key: %d %q, want %q", i, why, DeclineCredit)
	}
	for n := 0; l.TryReserve("cr", "h", fmt.Sprint(n), 0, now); n++ {
	}
	if l.Allows("cr", now) {
		t.Fatal("the ledger still admits a key reserved to its cap")
	}
	cands := []Candidate{acct("a", 0, 0.1, 0.1, now)}
	if why := p.CheckKeepalive(now.Add(time.Minute), req, cands); why != DeclineCredit {
		t.Fatalf("keep-alive on a spent credit key: %q, want %q", why, DeclineCredit)
	}
}

// With PriceAware, a tier with no spare pace places by cost: the cheaper of
// a credit key and a subscription account on pace takes every new session,
// equal costs share by headroom as without the option, capacity that would
// lapse is free whatever its cost, and tiers keep their order.
func TestPriceAwarePicksTheCheaper(t *testing.T) {
	now := t0
	// sub is on pace once a session is bound: 0.4 of 1000 requests over
	// 200h is 2 an hour, under a session's committed 9.
	sub := func(tier int, cost float64) Candidate {
		return Candidate{ID: "sub", Class: "c", Tier: tier, Weight: 1, UnitCost: cost,
			Windows:  []quota.Window{seenWin("long", quota.Budget, 0.5, 200*time.Hour, longLen, now)},
			Targets:  map[string]float64{"long": 0.9},
			Capacity: map[string]float64{"long": 1000}}
	}
	// The credit key paces about 1.2 an hour: 1000 requests over 0.85 of
	// 1000h.
	l := creditLedger(1000, now.Add(1000*time.Hour), now)
	cr := func(tier int, cost float64) Candidate {
		c := fromLedger(l, tier, now)
		c.UnitCost = cost
		return c
	}
	for _, tc := range []struct {
		name            string
		aware           bool
		cands           []Candidate
		bound           bool // a session on each, so neither has spare pace
		wantSub, wantCr bool
	}{
		{"off: costs ignored", false, []Candidate{sub(0, 5), cr(0, 1)}, true, true, true},
		{"credit cheaper", true, []Candidate{sub(0, 5), cr(0, 1)}, true, false, true},
		{"subscription cheaper", true, []Candidate{sub(0, 1), cr(0, 5)}, true, true, false},
		{"equal costs share", true, []Candidate{sub(0, 2), cr(0, 2)}, true, true, true},
		{"NaN and negative cost as zero", true, []Candidate{sub(0, math.NaN()), cr(0, -3)}, true, true, true},
		{"a cheaper later tier waits", true, []Candidate{sub(0, 5), cr(1, 1)}, true, true, false},
		{"lapsing credit is free", true, []Candidate{sub(0, 1), cr(0, 5)}, false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := testPlacer(1, Params{PriceAware: tc.aware})
			if tc.bound {
				for _, c := range tc.cands {
					route(p, now, "bound-"+c.ID, []Candidate{c})
				}
			}
			got := map[string]int{}
			for n := range 30 {
				id, _ := route(p, now, fmt.Sprint("s", n), tc.cands)
				got[id]++
				if !tc.bound {
					break // a placed session catches the credit key up
				}
			}
			if (got["sub"] > 0) != tc.wantSub || (got["cr"] > 0) != tc.wantCr {
				t.Fatalf("placements %v, want sub %v credit %v", got, tc.wantSub, tc.wantCr)
			}
		})
	}
}

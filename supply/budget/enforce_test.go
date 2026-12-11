package budget

import (
	"maps"
	"slices"
	"testing"
	"time"
)

// The suspend rule lifts the caps from its threshold on, on the spare before
// hysteresis, and only when enforced; the raise rule never lifts them.
func TestLifts(t *testing.T) {
	s := Spare{Mode: SpareEnforce, Rule: SpareSuspend, SuspendAbove: 0.5}
	for _, c := range []struct {
		s        Spare
		expiring float64
		want     bool
	}{
		{s, 0.5, true},
		{s, 0.49, false},
		{s, 2, true},
		{Spare{Mode: SpareShadow, Rule: SpareSuspend, SuspendAbove: 0.5}, 2, false},
		{Spare{Mode: SpareEnforce, Rule: SpareRaise, SuspendAbove: 0.5}, 2, false},
		{Spare{Rule: SpareSuspend, SuspendAbove: 0.5}, 2, false},
	} {
		if got := c.s.Lifts(Release{Expiring: c.expiring}); got != c.want {
			t.Errorf("%+v at %v: Lifts %v, want %v", c.s, c.expiring, got, c.want)
		}
	}
}

// The caps would bind unchanged only while the pool runs short: under
// suspend below the threshold, under raise while nothing is released,
// whatever the mode.
func TestWouldEnforce(t *testing.T) {
	suspend := Spare{Mode: SpareShadow, Rule: SpareSuspend, SuspendAbove: 0.5}
	raise := Spare{Mode: SpareShadow, Rule: SpareRaise, SuspendAbove: 0.5}
	for _, c := range []struct {
		s         Spare
		r         Release
		enforcing bool
		want      bool
	}{
		{suspend, Release{Expiring: 0.4, Spare: 0.4, Open: true}, true, true},
		{suspend, Release{Expiring: 0.5}, true, false},
		{suspend, Release{Expiring: 0.1}, false, false},
		{raise, Release{Expiring: 0.02}, true, true},
		{raise, Release{Expiring: 0.04, Spare: 0.04, Open: true}, true, false},
		{raise, Release{}, false, false},
	} {
		if got := c.s.WouldEnforce(c.r, c.enforcing); got != c.want {
			t.Errorf("%v %+v enforcing %v: WouldEnforce %v, want %v", c.s.Rule, c.r, c.enforcing, got, c.want)
		}
	}
}

var twoCaps = Caps{
	Windows:         []Cap{{Name: "5h", Span: 5 * time.Hour, Limit: 0.1}, {Name: "24h", Span: 24 * time.Hour, Limit: 0.3}},
	NewSessionShare: 0.9,
}

// A consumer is at a cap from the new-session share of a limit on, and has
// drawn its use beyond the cap furthest over; a limit of 0 counts for
// neither.
func TestAtCap(t *testing.T) {
	blocked := twoCaps
	blocked.Windows = []Cap{{Name: "5h", Span: 5 * time.Hour}, twoCaps.Windows[1]}
	whole := twoCaps
	whole.NewSessionShare = 0
	for _, c := range []struct {
		caps  Caps
		used  []float64
		drawn float64
		atCap bool
		why   string
	}{
		{twoCaps, []float64{0.05, 0.1}, 0, false, "under both"},
		{twoCaps, []float64{0.095, 0.1}, 0, true, "past 90% of 5h"},
		{twoCaps, []float64{0.15, 0.35}, 0.05, true, "over both, 5h furthest"},
		{twoCaps, []float64{0.12, 0.4}, 0.1, true, "over both, 24h furthest"},
		{whole, []float64{0.09, 0.1}, 0, false, "share 0 is the whole cap"},
		{blocked, []float64{5, 0.1}, 0, false, "a 0 limit is not a cap here"},
		{Caps{Unlimited: true, Windows: twoCaps.Windows}, []float64{5, 5}, 0, false, "unlimited"},
	} {
		drawn, atCap := AtCap(c.caps, c.used)
		if !near(drawn, c.drawn) || atCap != c.atCap {
			t.Errorf("%s: AtCap %v %v, want %v %v", c.why, drawn, atCap, c.drawn, c.atCap)
		}
	}
}

// Raised limits are the cap, the use above it and the share; a blocked
// window stays blocked, and c is not changed.
func TestRaise(t *testing.T) {
	c := twoCaps
	c.Windows = append(slices.Clone(c.Windows), Cap{Name: "block", Span: time.Hour})
	got := Raise(c, []float64{0.15, 0.2, 9}, 0.04)
	want := []float64{0.1 + 0.05 + 0.04, 0.3 + 0.04, 0}
	for i, w := range got.Windows {
		if w.Name != c.Windows[i].Name || w.Span != c.Windows[i].Span || !near(w.Limit, want[i]) {
			t.Errorf("window %d: %+v, want limit %v", i, w, want[i])
		}
	}
	if c.Windows[0].Limit != 0.1 || got.NewSessionShare != c.NewSessionShare {
		t.Errorf("Raise changed its input or dropped NewSessionShare: %+v", got)
	}
	// Raised by its share, a consumer at its cap is allowed again until it
	// has drawn the share.
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	h := Hourly{Start: now.Add(-time.Hour), Units: []float64{0.11, 0}}
	if Check(twoCaps, h, now, false).Allowed {
		t.Fatal("over the 5h cap and allowed")
	}
	used := []float64{Used(h, 5*time.Hour, now), Used(h, 24*time.Hour, now)}
	if !Check(Raise(twoCaps, used, 0.02), h, now, false).Allowed {
		t.Error("raised by a share and refused")
	}
	if Check(Raise(twoCaps, used, 0), h, now, false).Allowed {
		t.Error("raised by no share and allowed")
	}
}

// The seats are the lots with room that reset by the binding lot.
func TestSeats(t *testing.T) {
	s := spareAt(0.75)
	lots := []Lot{
		{Account: "a", ResetsIn: hours(4), Room: 0.2},
		{Account: "b", ResetsIn: hours(10), Room: 0.1},
		{Account: "c", ResetsIn: hours(6), Room: 0},
		{Account: "d", ResetsIn: hours(20), Room: 0.001},
		{Account: "e", ResetsIn: -time.Hour, Room: 0.3},
		{Account: "f", ResetsIn: hours(60), Room: 0.3},
	}
	_, binding := ExpiringSpare(lots, 0.002, s)
	if binding != hours(10) {
		t.Fatalf("binding %v, want 10h", binding)
	}
	got := slices.Sorted(maps.Keys(Seats(lots, binding)))
	if !slices.Equal(got, []string{"a", "b"}) {
		t.Errorf("Seats %v, want [a b]", got)
	}
	if got := Seats(lots, 0); got != nil {
		t.Errorf("Seats at no binding %v, want nil", got)
	}
	if got := Seats(lots, hours(100)); len(got) != 4 {
		t.Errorf("Seats by 100h %v, want a b d f", got)
	}
}

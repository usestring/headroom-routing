package credit

import (
	"math"
	"sync"
	"testing"
	"time"

	"github.com/usestring/headroom-routing/quota"
)

const ck = "key-a"

// testParams are synthetic: a reservation of at least 1 credit and 0.2
// credits a request before the first charge.
var testParams = Params{PriorReserve: 1, PriorPerRequest: 0.2}

// costs prices every request at c credits.
func costs(c float64) func(uint32) (float64, bool) {
	return func(uint32) (float64, bool) { return c, true }
}

// noUsage is a response that carried no usage.
func noUsage(uint32) (float64, bool) { return 0, false }

// reserveUnchecked holds a reservation without TryReserve's check, as a
// request admitted before the ledger changed would.
func (l *Ledger) reserveUnchecked(name, holder, trace string, flags uint32, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if k, ok := l.keys[name]; ok {
		l.holders[holder] = name
		k.reserved = append(k.reserved, reservation{at: now, amount: k.reserve(&l.p), holder: holder, trace: trace, flags: flags})
	}
}

// newLedger has key ck with amount credits refreshed on the 1st, and knows
// holder "h" spends it.
func newLedger(p Params, amount float64, now time.Time) *Ledger {
	l := NewLedger(p)
	l.SetAllowances(map[string]Allowance{ck: {Amount: amount, Day: 1}}, nil, now)
	l.reserveUnchecked(ck, "h", "", 0, now)
	l.Charge("h", "", noUsage, true, now)
	return l
}

func used(l *Ledger, now time.Time) float64 { return l.Status(now)[ck].Used }

// The margin keeps one reservation's worth unused, so the next request
// always fits in the credit left.
func TestAllowsStopsBeforeTheCap(t *testing.T) {
	now := at("2026-11-10T00:00:00Z")
	l := newLedger(testParams, 100, now)
	for range 9 {
		l.reserveUnchecked(ck, "h", "", 0, now)
		l.Charge("h", "", costs(10), false, now)
	}
	if got := used(l, now); got != 90 {
		t.Fatalf("used %v, want 90", got)
	}
	// The largest request so far (10) is now the reservation and the margin.
	if l.Allows(ck, now) {
		t.Fatal("90 of 100 used with a 10-credit reservation and margin: must stop")
	}
	l.SetAllowances(map[string]Allowance{ck: {Amount: 110, Day: 1}}, nil, now)
	if !l.Allows(ck, now) {
		t.Fatal("raising the allowance mid-period must reopen the key")
	}
	for range 2 { // in-flight reservations count against the credit left
		l.reserveUnchecked(ck, "h", "", 0, now)
	}
	if l.Allows(ck, now) {
		t.Fatal("two in-flight reservations must close the key")
	}
	if !l.Allows(ck, now.Add(DefaultParams().ReserveTTL)) {
		t.Fatal("reservations whose charge never arrived must lapse")
	}
}

// A request that exactly fits is admitted, and the next one is not.
func TestAllowsAnExactFit(t *testing.T) {
	now := at("2026-11-10T00:00:00Z")
	l := NewLedger(testParams)
	// A reservation of 1 and a margin of max(0.005 * 2, 1) = 1 fill 2 exactly.
	l.SetAllowances(map[string]Allowance{ck: {Amount: 2, Day: 1}}, nil, now)
	if !l.CanEverAdmit(ck) || !l.Allows(ck, now) || !l.TryReserve(ck, "h", "t", 0, now) {
		t.Fatal("a request that exactly fits must be admitted")
	}
	if l.Allows(ck, now) || l.TryReserve(ck, "h", "t2", 0, now) {
		t.Fatal("a second request does not fit")
	}
	l.SetAllowances(map[string]Allowance{ck: {Amount: math.Nextafter(2, 0), Day: 1}}, nil, now)
	if l.CanEverAdmit(ck) {
		t.Fatal("an allowance below a reservation and the margin can never admit")
	}
}

func TestNoAllowanceOrZeroNeverServes(t *testing.T) {
	now := at("2026-11-10T00:00:00Z")
	l := NewLedger(testParams)
	l.SetAllowances(map[string]Allowance{"zero": {Amount: 0, Day: 1}, "negative": {Amount: -5, Day: 1}}, nil, now)
	for _, name := range []string{"zero", "negative", "none"} {
		if l.Allows(name, now) || l.CanEverAdmit(name) || l.TryReserve(name, "h", "", 0, now) {
			t.Fatalf("%s: a key with no positive allowance must not serve", name)
		}
		w, capacity := l.Window(name, now)
		if w.Used != 1 || !w.ResetsAt.Equal(now.Add(time.Hour)) || capacity != 1 || w.Kind != quota.Credit {
			t.Fatalf("%s: window %+v capacity %v, want full for an hour", name, w, capacity)
		}
		if _, ok := l.Requests(name); ok {
			t.Fatalf("%s: requests of a key with no allowance", name)
		}
	}
	if !l.Has("zero") || l.Has("none") {
		t.Fatal("Has must report installed keys only")
	}
}

func TestChargeWithoutUsage(t *testing.T) {
	now := at("2026-11-10T00:00:00Z")
	l := newLedger(testParams, 100, now)
	l.reserveUnchecked(ck, "h", "", 0, now)
	l.Charge("h", "", noUsage, true, now)
	if got := used(l, now); got != 0 {
		t.Fatalf("a failed request without usage used %v credits", got)
	}
	l.reserveUnchecked(ck, "h", "", 0, now)
	l.Charge("h", "", nil, false, now)
	if got := used(l, now); got != testParams.PriorReserve {
		t.Fatalf("a successful request without usage used %v, want its reservation %v", got, testParams.PriorReserve)
	}
	if got := l.Status(now)[ck].Reserved; got != 0 {
		t.Fatalf("reservations left after both requests finished: %v", got)
	}
	l.Charge("unknown", "", costs(1), false, now)
	if got := used(l, now); got != testParams.PriorReserve {
		t.Fatal("a holder never routed to a key was charged")
	}
	// A failed request that reports usage is charged it.
	l.reserveUnchecked(ck, "h", "", 0, now)
	l.Charge("h", "", costs(3), true, now)
	if got := used(l, now); got != testParams.PriorReserve+3 {
		t.Fatalf("a failed request with usage: used %v", got)
	}
}

// A charge releases the request's own reservation and prices it with that
// reservation's flags: the oldest matching holder and trace, else the
// holder's oldest, else the oldest of all.
func TestChargeReleasesTheRequestsReservation(t *testing.T) {
	now := at("2026-11-10T00:00:00Z")
	l := newLedger(testParams, 100, now)
	l.reserveUnchecked(ck, "other", "t2", 2, now)
	l.reserveUnchecked(ck, "h", "t1", 1, now)
	l.reserveUnchecked(ck, "h", "t3", 3, now)
	var got []uint32
	record := func(f uint32) (float64, bool) { got = append(got, f); return 0, false }
	l.Charge("h", "t3", record, false, now) // its own: 3
	l.Charge("h", "t9", record, false, now) // no such trace: the holder's oldest, 1
	l.Charge("h", "", record, false, now)   // none of the holder's left: the oldest, 2
	l.Charge("h", "t3", record, false, now) // none left: no flags
	want := []uint32{3, 1, 2, 0}
	if len(got) != len(want) {
		t.Fatalf("flags %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("flags %v, want %v", got, want)
		}
	}
	if r := l.Status(now)[ck].Reserved; r != 0 {
		t.Fatalf("reserved %v after every request was charged", r)
	}
	// With nothing to release, a success with no usage is charged a reservation.
	if u := used(l, now); u != 4*testParams.PriorReserve {
		t.Fatalf("used %v, want %v", u, 4*testParams.PriorReserve)
	}
}

// The credit a request uses is the mean of the first 1/LearnRate charges,
// then a weighted average with weight LearnRate, and sets the capacity in
// requests.
func TestLearnsCreditsPerRequest(t *testing.T) {
	now := at("2026-11-10T00:00:00Z")
	for _, c := range []struct {
		rate float64
		want float64
	}{
		{0, 2},      // default rate: 1, 2 and 3 are averaged
		{0.5, 2.25}, // 1, then 1 + (2-1)/2, then 1.5 + (3-1.5)/2
	} {
		p := testParams
		p.LearnRate = c.rate
		l := newLedger(p, 90, now)
		if n, ok := l.Requests(ck); !ok || n != 90/0.2 {
			t.Fatalf("rate %v: requests before a charge %v %v, want the prior's", c.rate, n, ok)
		}
		for _, cost := range []float64{1, 2, 3} {
			l.reserveUnchecked(ck, "h", "", 0, now)
			l.Charge("h", "", costs(cost), false, now)
		}
		if n, ok := l.Requests(ck); !ok || n != 90/c.want {
			t.Fatalf("rate %v: requests %v, want %v", c.rate, n, 90/c.want)
		}
		if _, capacity := l.Window(ck, now); capacity != 90/c.want {
			t.Fatalf("rate %v: capacity %v, want %v", c.rate, capacity, 90/c.want)
		}
	}
	// With no prior, capacity is unknown until the first charge.
	l := newLedger(Params{PriorReserve: 1}, 90, now)
	if _, capacity := l.Window(ck, now); capacity != 0 {
		t.Fatalf("capacity with no prior and no charge: %v", capacity)
	}
	if _, ok := l.Requests(ck); ok {
		t.Fatal("requests with no prior and no charge")
	}
}

// The window counts what is used, in flight and kept as margin, and resets
// at the refresh.
func TestWindow(t *testing.T) {
	now := at("2026-11-16T00:00:00Z")
	start, end := at("2026-11-01T00:00:00Z"), at("2026-12-01T00:00:00Z")
	l := NewLedger(testParams)
	l.SetAllowances(map[string]Allowance{ck: {Amount: 100, Day: 1}}, map[UsageKey]float64{{ck, start}: 30}, now)
	if !l.TryReserve(ck, "h", "t", 0, now) {
		t.Fatal("reservation refused")
	}
	w, capacity := l.Window(ck, now)
	want := quota.Window{Name: WindowName, Kind: quota.Credit, Used: (30.0 + 1 + 1) / 100, ResetsAt: end,
		Length: end.Sub(start), ObservedAt: now}
	if w.Name != want.Name || w.Kind != want.Kind || w.Used != want.Used || !w.ResetsAt.Equal(want.ResetsAt) ||
		w.Length != want.Length || !w.ObservedAt.Equal(now) || !math.IsNaN(w.BurnPerHour) || capacity != 100/0.2 {
		t.Fatalf("window %+v capacity %v, want %+v capacity %v", w, capacity, want, 100/0.2)
	}
	l.SetAllowances(map[string]Allowance{ck: {Amount: 100, Day: 1}}, map[UsageKey]float64{{ck, start}: 150}, now)
	if w, _ := l.Window(ck, now); w.Used != 1 {
		t.Fatalf("a key used past its allowance reads %v, want 1", w.Used)
	}
}

func TestStatus(t *testing.T) {
	now := at("2026-11-16T00:00:00Z")
	start := at("2026-11-01T00:00:00Z")
	l := NewLedger(testParams)
	l.SetAllowances(map[string]Allowance{ck: {Amount: 100, Day: 1}}, map[UsageKey]float64{{ck, start}: 30}, now)
	l.TryReserve(ck, "h", "", 0, now)
	s := l.Status(now)[ck]
	want := Status{Key: ck, Allowance: 100, Used: 30, Reserved: 1, Left: 70, PeriodStart: start,
		RefreshesAt: at("2026-12-01T00:00:00Z"), PacePerDay: 70.0 / 15, UsedShare: 0.3, ElapsedShare: 0.5}
	if s != want {
		t.Fatalf("status %+v, want %+v", s, want)
	}
	l.SetAllowances(map[string]Allowance{ck: {Amount: 100, Day: 1}}, map[UsageKey]float64{{ck, start}: 130}, now)
	if s := l.Status(now)[ck]; s.Left != 0 || s.PacePerDay != 0 {
		t.Fatalf("an overspent key: %+v", s)
	}
}

// An allowance edit that moves the refresh date keeps the period's use, a
// clock that steps back keeps it too, and only the end of the period resets it.
func TestUsageAcrossEditsClockSkewAndRefresh(t *testing.T) {
	now := at("2026-11-20T00:00:00Z")
	l := NewLedger(testParams)
	l.SetAllowances(map[string]Allowance{ck: {Amount: 100, Day: 15}}, nil, now)
	l.reserveUnchecked(ck, "h", "", 0, now)
	l.Charge("h", "", costs(20), false, now)
	l.SetAllowances(map[string]Allowance{ck: {Amount: 50, Day: 25}}, nil, now)
	if got := used(l, now); got != 20 {
		t.Fatalf("use after moving the refresh day: %v, want 20", got)
	}
	if got := used(l, now.Add(-2*time.Hour)); got != 20 {
		t.Fatalf("use after the clock stepped back: %v, want 20", got)
	}
	if got := used(l, at("2026-11-25T00:00:00Z")); got != 0 {
		t.Fatalf("use after the refresh: %v, want 0", got)
	}
	if got := l.Status(at("2026-11-25T00:00:00Z"))[ck].Left; got != 50 {
		t.Fatalf("credit left after the refresh: %v", got)
	}
}

// Use persists per process: the stored total less this process's own rows is
// what others used, a stale lower total never lowers it, only this process's
// own use is flushed, and a flushed row is not flushed again.
func TestUsagePersistence(t *testing.T) {
	now := at("2026-11-20T00:00:00Z")
	l := newLedger(testParams, 100, now)
	start := at("2026-11-01T00:00:00Z")
	l.SetAllowances(map[string]Allowance{ck: {Amount: 100, Day: 1}}, map[UsageKey]float64{{ck, start}: 30}, now)
	if got := used(l, now); got != 30 {
		t.Fatalf("stored use not loaded: %v", got)
	}
	if len(l.Pending()) != 0 {
		t.Fatal("loaded use must not be flushed back")
	}
	l.reserveUnchecked(ck, "h", "", 0, now)
	l.Charge("h", "", costs(10), false, now)
	rows := l.Pending()
	if len(rows) != 1 || rows[0].Used != 10 || !rows[0].PeriodStart.Equal(start) || used(l, now) != 40 {
		t.Fatalf("pending %+v", rows)
	}
	l.Persisted(rows)
	if len(l.Pending()) != 0 {
		t.Fatal("persisted rows are pending again")
	}
	l.SetAllowances(map[string]Allowance{ck: {Amount: 100, Day: 1}}, map[UsageKey]float64{{ck, start}: 35}, now)
	if got := used(l, now); got != 40 {
		t.Fatalf("a lower stored total lowered use to %v", got)
	}
	// Removed before its last use was flushed: that use is still flushed.
	l.reserveUnchecked(ck, "h", "", 0, now)
	l.Charge("h", "", costs(10), false, now)
	l.SetAllowances(map[string]Allowance{}, nil, now)
	if l.Has(ck) || l.Allows(ck, now) {
		t.Fatal("a removed key is still in the ledger")
	}
	rows = l.Pending()
	if len(rows) != 1 || rows[0].Used != 20 {
		t.Fatalf("removed key's unflushed use: %+v", rows)
	}
	l.Persisted(rows)
	if len(l.Pending()) != 0 {
		t.Fatal("a removed key's use is flushed again")
	}

	// Added back, it resumes from the stored total (30 others + 20 own). An
	// edit that moves the refresh date carries use into a new period, which
	// this process persists again under the new start.
	l.SetAllowances(map[string]Allowance{ck: {Amount: 100, Day: 1}}, map[UsageKey]float64{{ck, start}: 50}, now)
	l.SetAllowances(map[string]Allowance{ck: {Amount: 100, Day: 10}}, nil, now)
	rows = l.Pending()
	if len(rows) != 1 || rows[0].Used != 50 || !rows[0].PeriodStart.Equal(at("2026-11-10T00:00:00Z")) {
		t.Fatalf("use carried by an edit: %+v", rows)
	}
}

// Pending is ordered by key, then period.
func TestPendingOrder(t *testing.T) {
	now := at("2026-11-20T00:00:00Z")
	l := NewLedger(testParams)
	all := map[string]Allowance{"b": {Amount: 100, Day: 1}, "a": {Amount: 100, Day: 1}}
	l.SetAllowances(all, nil, now)
	for _, name := range []string{"b", "a"} {
		l.reserveUnchecked(name, "h-"+name, "", 0, now)
		l.Charge("h-"+name, "", costs(1), false, now)
	}
	// "a" is removed with unflushed use, then both are used in the next
	// period. Use of a period that ends before it is flushed, like b's
	// November use, ends with it.
	l.SetAllowances(map[string]Allowance{"b": all["b"]}, nil, now)
	later := at("2026-12-02T00:00:00Z")
	l.SetAllowances(all, nil, later)
	for _, name := range []string{"b", "a"} {
		l.reserveUnchecked(name, "h-"+name, "", 0, later)
		l.Charge("h-"+name, "", costs(2), false, later)
	}
	rows := l.Pending()
	want := []UsageRow{
		{UsageKey{"a", at("2026-11-01T00:00:00Z")}, 1},
		{UsageKey{"a", at("2026-12-01T00:00:00Z")}, 2},
		{UsageKey{"b", at("2026-12-01T00:00:00Z")}, 2},
	}
	if len(rows) != len(want) {
		t.Fatalf("pending %+v, want %+v", rows, want)
	}
	for i := range want {
		if rows[i].Key != want[i].Key || !rows[i].PeriodStart.Equal(want[i].PeriodStart) || rows[i].Used != want[i].Used {
			t.Fatalf("pending %+v, want %+v", rows, want)
		}
	}
}

// A key refused for credit with no date stays out until its allowance
// refreshes: RefreshAt reports that date for the holder routed as the key.
func TestRefreshAt(t *testing.T) {
	now := at("2026-12-03T04:00:00Z")
	l := newLedger(testParams, 200, now)
	got, ok := l.RefreshAt("h", now)
	if want := at("2027-01-01T00:00:00Z"); !ok || !got.Equal(want) {
		t.Fatalf("RefreshAt = %v, %v; want %v", got, ok, want)
	}
	if _, ok := l.RefreshAt("never-routed", now); ok {
		t.Fatal("a holder never routed as a key has no refresh")
	}
	if !l.Served("h") || l.Served("never-routed") {
		t.Fatal("Served must report holders routed as a key")
	}
	l.SetAllowances(map[string]Allowance{ck: {Amount: 0, Day: 1}}, nil, now)
	if _, ok := l.RefreshAt("h", now); ok {
		t.Fatal("a key with no allowance has no refresh")
	}
}

func TestParamsDefaults(t *testing.T) {
	d := DefaultParams()
	for _, c := range []struct {
		name string
		in   Params
		want Params
	}{
		{"zero", Params{}, Params{MarginShare: d.MarginShare, ReserveTTL: d.ReserveTTL, LearnRate: d.LearnRate}},
		{"set", Params{PriorReserve: 2, MarginShare: 0.1, PriorPerRequest: 0.3, ReserveTTL: time.Minute, LearnRate: 1},
			Params{PriorReserve: 2, MarginShare: 0.1, PriorPerRequest: 0.3, ReserveTTL: time.Minute, LearnRate: 1}},
		{"invalid", Params{PriorReserve: -1, MarginShare: math.Inf(1), PriorPerRequest: math.NaN(), ReserveTTL: -time.Minute, LearnRate: 1.5},
			Params{MarginShare: d.MarginShare, ReserveTTL: d.ReserveTTL, LearnRate: d.LearnRate}},
		{"infinite prior", Params{PriorReserve: math.Inf(1), LearnRate: math.NaN()},
			Params{MarginShare: d.MarginShare, ReserveTTL: d.ReserveTTL, LearnRate: d.LearnRate}},
	} {
		if got := c.in.withDefaults(); got != c.want {
			t.Errorf("%s: %+v, want %+v", c.name, got, c.want)
		}
	}
}

// Concurrent requests never together pass the cap: every one admitted is
// charged no more than its reservation, so use stays within the allowance.
func TestConcurrentReservationsNeverPassTheCap(t *testing.T) {
	now := at("2026-11-10T00:00:00Z")
	l := NewLedger(testParams)
	const amount = 100
	l.SetAllowances(map[string]Allowance{ck: {Amount: amount, Day: 1}}, nil, now)
	var wg sync.WaitGroup
	var mu sync.Mutex
	admitted := 0
	for g := range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			holder := string(rune('a' + g%26))
			for i := range 50 {
				trace := holder + string(rune('0'+i%10))
				if !l.TryReserve(ck, holder, trace, 0, now) {
					continue
				}
				mu.Lock()
				admitted++
				mu.Unlock()
				l.Window(ck, now)
				l.Charge(holder, trace, costs(testParams.PriorReserve), false, now)
			}
		}()
	}
	wg.Wait()
	got := used(l, now)
	if got > amount || got != float64(admitted)*testParams.PriorReserve {
		t.Fatalf("used %v of %v with %d admitted", got, amount, admitted)
	}
	if l.Allows(ck, now) {
		t.Fatalf("used %v of %v: the key must be at its cap", got, amount)
	}
}

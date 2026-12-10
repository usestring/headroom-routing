package demand

import (
	"math"
	"slices"
	"testing"
	"time"

	"github.com/usestring/headroom-routing/quota"
)

var t0 = time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)

const (
	day  = 24 * time.Hour
	week = 7 * day
)

// budget is a weekly budget window used as given and resetting in left; a
// zero left gives no reset.
func budget(used float64, left time.Duration) quota.WindowStanding {
	w := quota.WindowStanding{Window: quota.Window{Name: "week", Kind: quota.Budget, Used: used, Length: week}}
	if left != 0 {
		w.ResetsAt = t0.Add(left)
	}
	return w
}

// burst is a five-hour burst window used as given, resetting in left.
func burst(used float64, left time.Duration) quota.WindowStanding {
	return quota.WindowStanding{Window: quota.Window{Name: "burst", Kind: quota.Burst, Used: used, Length: 5 * time.Hour, ResetsAt: t0.Add(left)}}
}

// account is a usable Account destination with the given windows.
func account(id string, ws ...quota.WindowStanding) Destination {
	return Destination{ID: id, Kind: Account, Standing: quota.Standing{Account: id, Usable: true, Reason: quota.ReasonOK, Windows: ws}}
}

// counts runs n choices and tallies where they went: the only honest way to
// test a proportional algorithm, since one choice says nothing.
func counts(t *testing.T, s *Selector, n int, dests ...Destination) map[string]int {
	t.Helper()
	got := map[string]int{}
	for range n {
		c := s.Choose(dests, t0)
		if c.ID == "" {
			t.Fatalf("no destination chosen: %+v", c)
		}
		got[c.ID]++
	}
	return got
}

func near(got, want, delta int) bool { return got >= want-delta && got <= want+delta }

func standing(id string, expiring float64, resetsIn time.Duration) quota.Standing {
	return quota.Standing{Account: id, Usable: true, Expiring: expiring, ResetsAt: t0.Add(resetsIn)}
}

func TestUrgency(t *testing.T) {
	for _, tc := range []struct {
		name string
		s    quota.Standing
		want float64
	}{
		{"headroom over squared hours", standing("a", 0.5, 10*time.Hour), 0.5 / 100},
		{"floored at MinHorizon", standing("a", 0.5, time.Minute), 0.5 / (0.25 * 0.25)},
		{"a passed reset floors too", standing("a", 0.5, -time.Hour), 0.5 / (0.25 * 0.25)},
		{"nothing expiring", quota.Standing{Usable: true, Expiring: math.NaN()}, 0},
		{"no reset", quota.Standing{Usable: true, Expiring: 0.5}, 0},
		{"inside the reserve", standing("a", -0.1, 10*time.Hour), -0.1 / 100},
	} {
		if got := Urgency(tc.s, t0); math.Abs(got-tc.want) > 1e-12 {
			t.Errorf("%s: Urgency = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// Ten times nearer its reset, the same headroom scores a hundred times
// higher, so the quota closest to being lost goes first; ties go by account.
func TestRank(t *testing.T) {
	standings := []quota.Standing{
		standing("later-roomy", 0.9, 7*day),
		standing("soon", 0.2, 10*time.Hour),
		{Account: "spent", Reason: quota.ReasonLimit, Expiring: 0.9, ResetsAt: t0.Add(time.Hour)},
		standing("b-tie", 0.2, 10*time.Hour),
		standing("no-budget", math.NaN(), 0),
	}
	want := []string{"b-tie", "soon", "later-roomy", "no-budget"}
	if got := Rank(standings, t0); !slices.Equal(got, want) {
		t.Fatalf("Rank = %v, want %v", got, want)
	}
	if standings[0].Account != "later-roomy" {
		t.Fatal("Rank reordered its input")
	}
}

// Under a non-strict Policy an account may work inside its reserve. Such
// accounts go after every account clear of it, and among themselves the one
// whose quota is lost soonest still goes first: they rank on the allowance
// left per squared hour, since their headroom is negative and would invert
// the order (the reference's reserve tier).
func TestRankInsideTheReserve(t *testing.T) {
	inReserve := func(id string, used float64, left, lost time.Duration) quota.Standing {
		w := budget(used, left)
		w.Headroom = 0.92 - used
		return quota.Standing{Account: id, Usable: true, InReserve: true, Reason: quota.ReasonReserve,
			Expiring: w.Headroom, ExpiringWindow: w.Name, ResetsAt: t0.Add(lost), Windows: []quota.WindowStanding{w}}
	}
	// Clear of its budget's reserve but inside its burst window's, so its
	// Urgency is high; it still waits for the account clear of every reserve.
	burstOnly := inReserve("burst-reserve", 0.5, time.Hour, time.Hour)
	burstOnly.Windows = append(burstOnly.Windows, burst(0.97, time.Hour))
	standings := []quota.Standing{
		inReserve("low-later", 0.92, 72*time.Hour, 72*time.Hour),
		inReserve("low", 0.95, time.Hour, time.Hour),
		// The subscription ends in two hours, before the window's reset.
		inReserve("ending", 0.97, 72*time.Hour, 2*time.Hour),
		burstOnly,
		{Account: "no-budget", Usable: true, InReserve: true, Reason: quota.ReasonReserve, Expiring: math.NaN(),
			Windows: []quota.WindowStanding{burst(0.97, time.Hour)}},
		standing("roomy", 0.5, 6*day),
	}
	// burst-reserve: 0.5 left over 1h. low: 0.05 over 1h. ending: 0.03 over
	// 2h squared. low-later: 0.08 over 72h squared. no-budget: nothing to lose.
	want := []string{"roomy", "burst-reserve", "low", "ending", "low-later", "no-budget"}
	if got := Rank(standings, t0); !slices.Equal(got, want) {
		t.Fatalf("Rank = %v, want %v", got, want)
	}
}

func TestWorthSwitching(t *testing.T) {
	score := func(used float64, left time.Duration) float64 {
		return Urgency(standing("a", 1-used, left), t0)
	}
	for _, tc := range []struct {
		name     string
		from, to float64
		want     bool
	}{
		{"much nearer its loss", score(0.10, 7*day), score(0.40, 30*time.Hour), true},
		{"better, but not by the margin", score(0.10, 48*time.Hour), score(0.12, 40*time.Hour), false},
		{"exactly the margin", 2, 3, true},
		{"from nothing expiring to something", 0, 0.1, true},
		{"between two with nothing expiring", 0, 0, false},
		{"to a worse account in reserve", -1, -1.4, false},
		{"out of the reserve", -1, 0.1, true},
	} {
		if got := WorthSwitching(tc.from, tc.to); got != tc.want {
			t.Errorf("%s: WorthSwitching(%v, %v) = %v, want %v", tc.name, tc.from, tc.to, got, tc.want)
		}
	}
}

func TestAdmit(t *testing.T) {
	policy := AdmitPolicy{MinRunout: 6 * time.Hour, MinBurstHeadroom: 0.2, NewSessionShare: 0.9}
	report := func(f func(*quota.PoolReport)) *quota.PoolReport {
		r := &quota.PoolReport{Pool: "p", Accounts: 4, Windows: []quota.PoolWindow{
			{Name: "burst", Kind: quota.Burst, Used: 0.3, Headroom: 2, NextReset: t0.Add(time.Hour)},
			{Name: "week", Kind: quota.Budget, Used: 0.4, Headroom: 2},
		}}
		if f != nil {
			f(r)
		}
		return r
	}
	capped := func(used float64, enforcing bool, retry time.Time) *quota.ConsumerBudget {
		return &quota.ConsumerBudget{Enforcing: enforcing, RetryAt: retry, Windows: []quota.BudgetWindow{{Name: "day", Span: day, Used: used, Limit: 1}}}
	}
	refused := quota.Standing{Account: "a", Reason: quota.ReasonLimit, Windows: []quota.WindowStanding{
		{Window: quota.Window{Name: "burst", ResetsAt: t0.Add(time.Hour)}, Reason: quota.ReasonLimit},
		{Window: quota.Window{Name: "week", ResetsAt: t0.Add(3 * day)}, Reason: quota.ReasonLimit},
		{Window: quota.Window{Name: "other", ResetsAt: t0.Add(5 * day)}, Reason: quota.ReasonOK},
	}}
	for _, tc := range []struct {
		name string
		p    AdmitPolicy
		d    Destination
		want Admission
	}{
		{"a usable account", policy, account("a", budget(0.5, day)), Admission{Admit: true}},
		{"a benched destination", policy, Destination{Kind: Key, BenchedUntil: t0.Add(time.Minute)}, Admission{Reason: ReasonBenched, RetryAt: t0.Add(time.Minute)}},
		{"a bench that has passed", policy, Destination{Kind: Key, BenchedUntil: t0}, Admission{Admit: true}},
		{"an account at its limit, until the last refusing reset", policy, Destination{Kind: Account, Standing: refused}, Admission{Reason: ReasonNoCapacity, RetryAt: t0.Add(3 * day)}},
		{"an unread account", policy, Destination{Kind: Account, Standing: quota.Standing{Reason: quota.ReasonUnread}}, Admission{Reason: ReasonNoCapacity}},
		{"an account serving on overage", policy, Destination{Kind: Account, Overage: quota.OverageInUse, Standing: refused}, Admission{Admit: true}},
		{"a spent prepaid key, until its refresh", policy, Destination{Kind: Key, Standing: quota.Standing{Reason: quota.ReasonLimit, Windows: []quota.WindowStanding{
			{Window: quota.Window{Name: "credit", Kind: quota.Credit, Used: 1, ResetsAt: t0.Add(4 * day)}, Reason: quota.ReasonLimit},
		}}}, Admission{Reason: ReasonNoCapacity, RetryAt: t0.Add(4 * day)}},
		{"protected capacity", policy, Destination{Kind: Account, Standing: quota.Standing{Reason: quota.ReasonReservedCapacity}}, Admission{Reason: ReasonReserve}},
		{"a pool with room", policy, Destination{Kind: Pool, Report: report(nil)}, Admission{Admit: true}},
		{"a pool with nothing published", policy, Destination{Kind: Pool}, Admission{Admit: true}},
		{"a refused consumer", policy, Destination{Kind: Pool, Budget: capped(1, true, t0.Add(2*time.Hour))}, Admission{Reason: ReasonBudget, RetryAt: t0.Add(2 * time.Hour)}},
		{"near the consumer cap", policy, Destination{Kind: Pool, Budget: capped(0.95, true, time.Time{})}, Admission{Reason: ReasonBudget}},
		{"near the cap, not enforcing", policy, Destination{Kind: Pool, Budget: capped(0.95, false, time.Time{})}, Admission{Admit: true}},
		{"under the share", policy, Destination{Kind: Pool, Budget: capped(0.8, true, time.Time{})}, Admission{Admit: true}},
		{"no share holds only at the cap", AdmitPolicy{}, Destination{Kind: Pool, Budget: capped(0.95, true, time.Time{})}, Admission{Admit: true}},
		{"unlimited", policy, Destination{Kind: Pool, Budget: &quota.ConsumerBudget{Enforcing: true, Unlimited: true, RetryAt: t0.Add(time.Hour)}}, Admission{Admit: true}},
		{"run-out inside the minimum", policy, Destination{Kind: Pool, Report: report(func(r *quota.PoolReport) {
			r.Forecast = &quota.PoolForecast{RunoutP90: t0.Add(5 * time.Hour)}
		})}, Admission{Reason: ReasonRunout}},
		{"run-out beyond the minimum", policy, Destination{Kind: Pool, Report: report(func(r *quota.PoolReport) {
			r.Forecast = &quota.PoolForecast{RunoutP90: t0.Add(7 * time.Hour)}
		})}, Admission{Admit: true}},
		{"no run-out forecast", policy, Destination{Kind: Pool, Report: report(func(r *quota.PoolReport) { r.Forecast = &quota.PoolForecast{} })}, Admission{Admit: true}},
		{"run-out check off", AdmitPolicy{}, Destination{Kind: Pool, Report: report(func(r *quota.PoolReport) {
			r.Forecast = &quota.PoolForecast{RunoutP90: t0.Add(time.Minute)}
		})}, Admission{Admit: true}},
		{"thin burst headroom, until its first reset", policy, Destination{Kind: Pool, Report: report(func(r *quota.PoolReport) { r.Windows[0].Headroom = 0.4 })}, Admission{Reason: ReasonNoCapacity, RetryAt: t0.Add(time.Hour)}},
		{"thin budget headroom is the forecast's call", policy, Destination{Kind: Pool, Report: report(func(r *quota.PoolReport) { r.Windows[1].Headroom = 0 })}, Admission{Admit: true}},
	} {
		if got := Admit(tc.p, tc.d, t0); got != tc.want {
			t.Errorf("%s: Admit = %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

// With nothing measured every weight is equal: plain round-robin, two each.
func TestChooseRoundRobinsEqualWeights(t *testing.T) {
	s := NewSelector(Weights{})
	dests := []Destination{account("a"), account("b"), account("c")}
	var seq []string
	for range 6 {
		seq = append(seq, s.Choose(dests, t0).ID)
	}
	if want := []string{"a", "b", "c", "a", "b", "c"}; !slices.Equal(seq, want) {
		t.Fatalf("sequence %v, want %v", seq, want)
	}
}

// Share tracks the room left, so uneven accounts drain toward their limits
// together instead of the fuller one stopping first.
func TestChooseSplitsByHeadroom(t *testing.T) {
	got := counts(t, NewSelector(Weights{}), 100, account("full", budget(0.20, 0)), account("spent", budget(0.80, 0)))
	if !near(got["full"], 80, 2) || !near(got["spent"], 20, 2) {
		t.Fatalf("split %v, want about 80/20", got)
	}
	got = counts(t, NewSelector(Weights{}), 120, account("full", budget(0.10, 0)), account("spent", budget(0.70, 0)))
	if !near(got["full"], 90, 3) || !near(got["spent"], 30, 3) {
		t.Fatalf("split %v, want about 90/30", got)
	}
	// An account with nothing read keeps a full share.
	got = counts(t, NewSelector(Weights{}), 4, account("seen", budget(0.10, 0)), account("unseen"))
	if got["seen"] != 2 || got["unseen"] != 2 {
		t.Fatalf("split %v, want 2/2", got)
	}
}

// Smooth, not greedy: a 2:1 split interleaves instead of bursting.
func TestChooseInterleaves(t *testing.T) {
	s := NewSelector(Weights{})
	dests := []Destination{account("a", budget(0, 0)), account("b", budget(0.5, 0))}
	longest, run := 0, 0
	var prev string
	for i := range 9 {
		id := s.Choose(dests, t0).ID
		if i > 0 && id == prev {
			run++
		} else {
			run = 1
		}
		longest, prev = max(longest, run), id
	}
	if longest > 2 {
		t.Fatalf("a run of %d choices of one destination", longest)
	}
}

// Bias shifts the split without starving the de-weighted destination.
func TestChooseBias(t *testing.T) {
	a, b := account("a"), account("b")
	b.Bias = 0.25
	got := counts(t, NewSelector(Weights{}), 100, a, b)
	if !near(got["a"], 80, 3) || !near(got["b"], 20, 3) || got["b"] == 0 {
		t.Fatalf("split %v, want about 80/20", got)
	}
}

// Half a window refilling tomorrow beats a full one refilling next week, and
// an account burning over its plan drops to a trickle.
func TestChoosePacesOnTheBudgetReset(t *testing.T) {
	// Weights 0.5+3·(6/7-0.5) ≈ 1.57 against 1.0: about 61/39.
	got := counts(t, NewSelector(Weights{}), 100, account("soon", budget(0.5, day)), account("slow", budget(0, week)))
	if !near(got["soon"], 61, 4) || !near(got["slow"], 39, 4) {
		t.Fatalf("split %v, want about 61/39", got)
	}
	got = counts(t, NewSelector(Weights{}), 40, account("over", budget(0.5, 6*day)), account("plan", budget(0.1, 6*day)))
	if got["over"] > 2 {
		t.Fatalf("an over-plan account took %d of 40", got["over"])
	}
}

func TestPaceSlack(t *testing.T) {
	for _, tc := range []struct {
		name string
		ws   []quota.WindowStanding
		want float64
	}{
		{"nothing read", nil, 0},
		{"no reset", []quota.WindowStanding{budget(0.5, 0)}, 0},
		{"a reset past the window's length", []quota.WindowStanding{budget(0.5, 8*day)}, 0},
		{"a reset that has passed", []quota.WindowStanding{budget(0.5, -time.Minute)}, 0},
		{"a burst window is no plan line", []quota.WindowStanding{burst(0.1, time.Hour)}, 0},
		{"under plan with a day left", []quota.WindowStanding{budget(0.5, day)}, 6.0/7 - 0.5},
		{"a fuller burst window moves nothing", []quota.WindowStanding{budget(0.5, day), burst(0.9, time.Hour)}, 6.0/7 - 0.5},
		{"over plan with six days left", []quota.WindowStanding{budget(0.5, 6*day)}, 1.0/7 - 0.5},
		{"on plan", []quota.WindowStanding{budget(1.0/7, 6*day)}, 0},
	} {
		if got := paceSlack(tc.ws, t0); math.Abs(got-tc.want) > 1e-9 {
			t.Errorf("%s: slack %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestBurstFactor(t *testing.T) {
	for _, tc := range []struct{ used, want float64 }{
		{0.10, 1}, {0.50, 1}, {0.75, 0.25}, {0.85, 0.09}, {1.0, 0}, {1.2, 0},
	} {
		if got := burstFactor(tc.used, 0.5); math.Abs(got-tc.want) > 1e-9 {
			t.Errorf("burst at %v: factor %v, want %v", tc.used, got, tc.want)
		}
	}
	// A burst window that has reset no longer constrains.
	if w := accountWeight([]quota.WindowStanding{burst(0.95, -time.Minute)}, t0, 0.5); w != 1 {
		t.Errorf("weight with a reset burst window = %v, want 1", w)
	}
}

// A burst window near its cap sheds work to a sibling with room, even
// against a weekly pace that favours it; under the knee it changes nothing.
func TestChooseBurstKnee(t *testing.T) {
	nearCap := account("near-cap", budget(0.2, day), burst(0.8, time.Hour))
	roomy := account("roomy", budget(0.5, 84*time.Hour), burst(0.1, 3*time.Hour))
	got := counts(t, NewSelector(Weights{}), 100, nearCap, roomy)
	if got["roomy"] <= got["near-cap"] || !near(got["roomy"], 59, 4) {
		t.Fatalf("split %v, want roomy about 59", got)
	}
	weekly := counts(t, NewSelector(Weights{}), 100, account("soon", budget(0.5, day)), account("slow", budget(0.1, week)))
	low := counts(t, NewSelector(Weights{}), 100,
		account("soon", budget(0.5, day), burst(0.2, 2*time.Hour)), account("slow", budget(0.1, week), burst(0.05, 4*time.Hour)))
	if weekly["soon"] != low["soon"] || weekly["slow"] != low["slow"] {
		t.Fatalf("burst windows under the knee moved the split: %v, then %v", weekly, low)
	}
}

func TestWeight(t *testing.T) {
	s := NewSelector(Weights{})
	for _, tc := range []struct {
		name string
		d    Destination
		want float64
	}{
		{"nothing read", account("a"), 1},
		{"a quarter used", account("a", budget(0.25, 0)), 0.75},
		{"overspent is a trickle, never zero", account("a", budget(1.5, 0)), minWeight},
		{"a key", Destination{Kind: Key}, 1},
		{"a pool with no report", Destination{Kind: Pool}, 1},
		{"a pool by its least headroom", Destination{Kind: Pool, Report: &quota.PoolReport{Accounts: 4, Windows: []quota.PoolWindow{
			{Kind: quota.Burst, Used: 0.2, Headroom: 3}, {Kind: quota.Budget, Used: 0.5, Headroom: 2},
		}}}, 2},
		{"a pool near its burst cap", Destination{Kind: Pool, Report: &quota.PoolReport{Accounts: 4, Windows: []quota.PoolWindow{
			{Kind: quota.Burst, Used: 0.75, Headroom: 1}, {Kind: quota.Budget, Used: 0.5, Headroom: 2},
		}}}, 0.25},
	} {
		if got := s.weight(tc.d, t0); math.Abs(got-tc.want) > 1e-9 {
			t.Errorf("%s: weight %v, want %v", tc.name, got, tc.want)
		}
	}
}

// Past MaxUtilization a destination takes no work while one with room is
// free, but is still chosen, the least used first, when nothing else is;
// paid destinations come after every free one.
func TestChooseTiers(t *testing.T) {
	s := NewSelector(Weights{})
	hot, cool := account("hot", burst(0.9, time.Hour)), account("cool", budget(0.2, 0))
	if got := counts(t, s, 4, hot, cool); got["cool"] != 4 {
		t.Fatalf("split %v: a destination past the ceiling took work", got)
	}
	s = NewSelector(Weights{})
	if got := s.Choose([]Destination{account("a", budget(0.99, 0)), account("b", budget(0.88, 0))}, t0); got.ID != "b" {
		t.Fatalf("chose %s among destinations all past the ceiling, want the least used", got.ID)
	}
	reserve := account("reserve", budget(0.1, 0))
	reserve.Standing.InReserve = true
	key := Destination{ID: "key", Kind: Key}
	paidAccount := account("paid", budget(0, 0))
	paidAccount.Paid = true
	c := NewSelector(Weights{}).Choose([]Destination{key, paidAccount, reserve, hot, cool}, t0)
	if want := []string{"cool", "reserve", "hot", "key", "paid"}; c.ID != "cool" || c.Reason != ReasonSelected || !slices.Equal(c.Order, want) {
		t.Fatalf("choice %+v, want cool with order %v", c, want)
	}
	if got := NewSelector(Weights{}).Choose([]Destination{key, reserve}, t0); got.ID != "reserve" {
		t.Fatalf("chose %s, want free quota inside its reserve before a paid key", got.ID)
	}
	// Under a higher ceiling it rejoins the open tier, at the trickle its
	// weight earns.
	if got := counts(t, NewSelector(Weights{MaxUtilization: 0.95}), 200, hot, cool); got["hot"] == 0 {
		t.Fatalf("split %v under a higher MaxUtilization, want hot back in the open tier", got)
	}
}

func TestChooseSkipsIneligible(t *testing.T) {
	benched := account("benched")
	benched.BenchedUntil = t0.Add(10 * time.Minute)
	spent := Destination{ID: "spent", Kind: Account, Standing: quota.Standing{Reason: quota.ReasonLimit, Windows: []quota.WindowStanding{
		{Window: quota.Window{Name: "week", ResetsAt: t0.Add(5 * time.Minute)}, Reason: quota.ReasonLimit},
	}}}
	refused := Destination{ID: "refused", Kind: Pool, Budget: &quota.ConsumerBudget{RetryAt: t0.Add(time.Hour)}}
	unread := Destination{ID: "unread", Kind: Account, Standing: quota.Standing{Reason: quota.ReasonUnread}}
	s := NewSelector(Weights{})
	if got := counts(t, s, 6, benched, spent, refused, unread, account("ok")); got["ok"] != 6 {
		t.Fatalf("split %v: an ineligible destination took work", got)
	}
	c := s.Choose([]Destination{benched, spent, refused, unread}, t0)
	if c.ID != "" || c.Reason != ReasonNoCapacity || !c.RetryAt.Equal(t0.Add(5*time.Minute)) || len(c.Order) != 0 {
		t.Fatalf("choice %+v, want none, no capacity until the earliest reset", c)
	}
	if c := s.Choose([]Destination{benched, unread}, t0); c.Reason != ReasonBenched || !c.RetryAt.Equal(benched.BenchedUntil) {
		t.Fatalf("choice %+v, want benched until its bench ends", c)
	}
	if c := s.Choose([]Destination{unread}, t0); c.Reason != ReasonNoCapacity || !c.RetryAt.IsZero() {
		t.Fatalf("choice %+v, want no capacity with no known time", c)
	}
	if c := s.Choose(nil, t0); c.ID != "" || c.Reason != ReasonNoCapacity {
		t.Fatalf("choice over nothing %+v", c)
	}
}

// A destination no longer offered gives up its running weight, so it starts
// afresh when it returns.
func TestSelectorForgetsDestinationsNoLongerOffered(t *testing.T) {
	s := NewSelector(Weights{})
	s.Choose([]Destination{account("a"), account("b")}, t0)
	s.Choose([]Destination{account("a")}, t0)
	if _, ok := s.current["b"]; ok || len(s.current) != 1 {
		t.Fatalf("running weights %v, want only a", s.current)
	}
}

func TestBench(t *testing.T) {
	hour := Weights{MaxBench: time.Hour}
	for _, tc := range []struct {
		name string
		a    Attempt
		w    Weights
		want time.Time
	}{
		{"until a reset inside the cap", Attempt{Failure: FailureRateLimited, ResetsAt: t0.Add(30 * time.Minute)}, hour, t0.Add(30 * time.Minute)},
		{"capped, so a weekly limit does not remove it for days", Attempt{Failure: FailureRateLimited, ResetsAt: t0.Add(6 * day)}, hour, t0.Add(time.Hour)},
		{"no reset reported", Attempt{Failure: FailureRateLimited}, hour, t0.Add(15 * time.Minute)},
		{"a reset already passed", Attempt{Failure: FailureRateLimited, ResetsAt: t0.Add(-time.Minute)}, hour, t0.Add(15 * time.Minute)},
		{"no reset under a shorter cap", Attempt{Failure: FailureRateLimited}, Weights{MaxBench: 10 * time.Minute}, t0.Add(10 * time.Minute)},
		{"a refused credential", Attempt{Failure: FailureRefused}, Weights{}, t0.Add(30 * time.Minute)},
		{"an empty prepaid key until its refresh", Attempt{Failure: FailureRefused, ResetsAt: t0.Add(20 * time.Minute)}, hour, t0.Add(20 * time.Minute)},
		{"an empty prepaid key, capped", Attempt{Failure: FailureRefused, ResetsAt: t0.Add(9 * day)}, hour, t0.Add(time.Hour)},
		{"a refresh already passed", Attempt{Failure: FailureRefused, ResetsAt: t0.Add(-time.Minute)}, hour, t0.Add(30 * time.Minute)},
		{"the work failed", Attempt{Failure: FailureWork}, hour, time.Time{}},
		{"it succeeded", Attempt{}, hour, time.Time{}},
	} {
		if got := Bench(tc.a, tc.w, t0); !got.Equal(tc.want) {
			t.Errorf("%s: benched until %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestCanFallback(t *testing.T) {
	next, resume := Stage{Name: "next"}, Stage{Name: "resume", Resume: true}
	for _, tc := range []struct {
		name  string
		a     Attempt
		stage Stage
		want  bool
	}{
		{"a rate limit moves on", Attempt{Failure: FailureRateLimited}, next, true},
		{"a refused credential moves on", Attempt{Failure: FailureRefused}, next, true},
		{"failed work fails the same everywhere", Attempt{Failure: FailureWork}, next, false},
		{"success does not move", Attempt{}, next, false},
		{"started work is not repeated", Attempt{Failure: FailureRateLimited, StartedWork: true}, next, false},
		{"a resuming stage takes over started work", Attempt{Failure: FailureRateLimited, StartedWork: true}, resume, true},
		{"a resuming stage does not retry failed work", Attempt{Failure: FailureWork, StartedWork: true}, resume, false},
	} {
		if got := CanFallback(tc.a, tc.stage); got != tc.want {
			t.Errorf("%s: CanFallback = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// credit is a monthly credit window used as given, refreshing in left.
func credit(used float64, left time.Duration) quota.WindowStanding {
	return quota.WindowStanding{Window: quota.Window{Name: "credit", Kind: quota.Credit, Used: used, Length: 30 * day, ResetsAt: t0.Add(left)}}
}

// prepaidKey is a usable Key destination whose credit stands as given.
func prepaidKey(id string, ws ...quota.WindowStanding) Destination {
	d := account(id, ws...)
	d.Kind = Key
	return d
}

// A Key with a Credit window ranks with the free destinations by its
// standing; one without stays paid, and a spent one waits for its refresh.
func TestChoosePrepaidKey(t *testing.T) {
	metered := Destination{ID: "metered", Kind: Key}
	prepaid := prepaidKey("prepaid", credit(0.2, 10*day))
	hot := account("hot", budget(0.9, day))
	c := NewSelector(Weights{}).Choose([]Destination{metered, hot, prepaid}, t0)
	if want := []string{"prepaid", "hot", "metered"}; c.ID != "prepaid" || !slices.Equal(c.Order, want) {
		t.Fatalf("choice %+v, want prepaid with order %v", c, want)
	}
	if w := NewSelector(Weights{}).weight(prepaid, t0); math.Abs(w-NewSelector(Weights{}).weight(account("a", credit(0.2, 10*day)), t0)) > 1e-12 {
		t.Fatalf("prepaid key weight %v, want an account's on the same window", w)
	}
	// Two free destinations share launches by their room, the key's credit
	// counted like an account's quota.
	if got := counts(t, NewSelector(Weights{}), 100, prepaid, account("open", budget(0.2, 0))); got["prepaid"] == 0 || got["open"] == 0 {
		t.Fatalf("split %v, want both a prepaid key and an account taking work", got)
	}
	near := prepaidKey("near", credit(0.9, 10*day))
	if got := NewSelector(Weights{}).Choose([]Destination{near, account("open", budget(0.2, 0))}, t0); got.ID != "open" {
		t.Fatalf("chose %s, want a prepaid key near its limit after free room", got.ID)
	}
	if got := NewSelector(Weights{}).Choose([]Destination{metered, near}, t0); got.ID != "near" {
		t.Fatalf("chose %s, want prepaid credit near its limit before a metered key", got.ID)
	}
	labelled := prepaid
	labelled.Paid = true
	if got := NewSelector(Weights{}).Choose([]Destination{labelled, hot}, t0); got.ID != "hot" {
		t.Fatalf("chose %s, want a key marked Paid ordered as paid", got.ID)
	}
	spent := Destination{ID: "spent", Kind: Key, Standing: quota.Standing{Reason: quota.ReasonLimit, Windows: []quota.WindowStanding{
		{Window: credit(1, 3*day).Window, Reason: quota.ReasonLimit},
	}}}
	if got := NewSelector(Weights{}).Choose([]Destination{spent}, t0); got.ID != "" || !got.RetryAt.Equal(t0.Add(3*day)) {
		t.Fatalf("choice %+v, want none until the key's refresh", got)
	}
	if got := NewSelector(Weights{}).Choose([]Destination{spent, metered}, t0); got.ID != "metered" {
		t.Fatalf("chose %s, want the metered key past a spent prepaid one", got.ID)
	}
}

// An Account whose spent windows still serve on overage stays eligible, as
// paid; one whose overage is off or unknown waits for its reset.
func TestChooseOverage(t *testing.T) {
	spent := func(id string, o quota.Overage) Destination {
		return Destination{ID: id, Kind: Account, Overage: o, Standing: quota.Standing{Reason: quota.ReasonLimit, Windows: []quota.WindowStanding{
			{Window: quota.Window{Name: "week", Kind: quota.Budget, Used: 1, ResetsAt: t0.Add(day)}, Reason: quota.ReasonLimit},
		}}}
	}
	for _, tc := range []struct {
		o    quota.Overage
		want string
	}{
		{quota.OverageInUse, "spent"},
		{quota.OverageAvailable, "spent"},
		{quota.OverageOff, ""},
		{quota.OverageUnknown, ""},
	} {
		if got := NewSelector(Weights{}).Choose([]Destination{spent("spent", tc.o)}, t0); got.ID != tc.want {
			t.Errorf("overage %d: chose %q, want %q", tc.o, got.ID, tc.want)
		}
	}
	if got := NewSelector(Weights{}).Choose([]Destination{spent("spent", quota.OverageInUse), account("hot", budget(0.95, day))}, t0); got.ID != "hot" {
		t.Fatalf("chose %s, want free quota near its limit before billed overage", got.ID)
	}
	stale := spent("stale", quota.OverageInUse)
	stale.Standing.Reason = quota.ReasonStale
	if got := NewSelector(Weights{}).Choose([]Destination{stale}, t0); got.ID != "" {
		t.Fatalf("chose %s, want a stale reading to hold whatever its overage", got.ID)
	}
}

func TestOrderStages(t *testing.T) {
	names := func(ss []Stage) []string {
		out := make([]string, len(ss))
		for i, s := range ss {
			out[i] = s.Name
		}
		return out
	}
	pool := Stage{Name: "pool"}
	own := Stage{Name: "own"}
	credit := Stage{Name: "credit", UnitPrice: 3, Lapsing: true}
	large := Stage{Name: "large", UnitPrice: 15}
	small := Stage{Name: "small", UnitPrice: 3}
	smallToo := Stage{Name: "small-too", UnitPrice: 3}
	unpriced := Stage{Name: "unpriced", UnitPrice: math.NaN()}
	for _, tc := range []struct {
		name   string
		stages []Stage
		units  float64
		want   []string
	}{
		{"free stages keep their order", []Stage{own, pool}, 100, []string{"own", "pool"}},
		{"billed after free", []Stage{large, pool, small}, 100, []string{"pool", "small", "large"}},
		{"lapsing credit with the free", []Stage{large, credit, pool}, 100, []string{"credit", "pool", "large"}},
		{"cheaper model first", []Stage{pool, large, small}, 100, []string{"pool", "small", "large"}},
		{"ties keep their order", []Stage{smallToo, small}, 100, []string{"small-too", "small"}},
		{"no estimate orders by price", []Stage{large, small}, 0, []string{"small", "large"}},
		{"an infinite estimate orders by price", []Stage{large, small}, math.Inf(1), []string{"small", "large"}},
		{"an unpriced stage last", []Stage{unpriced, large, pool}, 100, []string{"pool", "large", "unpriced"}},
		{"none", nil, 100, []string{}},
	} {
		in := slices.Clone(tc.stages)
		if got := names(OrderStages(tc.stages, tc.units)); !slices.Equal(got, tc.want) {
			t.Errorf("%s: order %v, want %v", tc.name, got, tc.want)
		}
		if !slices.EqualFunc(in, tc.stages, func(a, b Stage) bool { return a.Name == b.Name }) {
			t.Errorf("%s: OrderStages modified its input", tc.name)
		}
	}
}

func TestAffordable(t *testing.T) {
	for _, tc := range []struct {
		name          string
		left, minimum float64
		want          bool
	}{
		{"enough left", 9, 1, true},
		{"exactly the minimum", 1, 1, true},
		{"under the minimum", 0.5, 1, false},
		{"overspent", -2, 1, false},
		{"no budget", math.Inf(1), 1, true},
		{"no minimum", 0, 0, true},
		{"an unknown amount left", math.NaN(), 1, false},
	} {
		if got := Affordable(tc.left, tc.minimum); got != tc.want {
			t.Errorf("%s: Affordable(%v, %v) = %v, want %v", tc.name, tc.left, tc.minimum, got, tc.want)
		}
	}
}

package quota

import (
	"math"
	"testing"
	"time"
)

var epoch = time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)

const (
	hour = time.Hour
	week = 7 * 24 * time.Hour
)

// burst and budget are windows read at epoch with the given share used and
// their reset the given span after epoch.
func burst(used float64, left time.Duration) Window {
	return Window{Name: "burst", Kind: Burst, Used: used, ResetsAt: epoch.Add(left), Length: 5 * hour,
		ObservedAt: epoch, BurnPerHour: math.NaN()}
}

func budget(used float64, left time.Duration) Window {
	return Window{Name: "budget", Kind: Budget, Used: used, ResetsAt: epoch.Add(left), Length: week,
		ObservedAt: epoch, BurnPerHour: math.NaN()}
}

// pair is a reading with a burst window and a budget window, both required.
func pair(burstUsed, budgetUsed float64, budgetLeft time.Duration) Reading {
	return Reading{Account: "a", Windows: []Window{burst(burstUsed, 5*hour), budget(budgetUsed, budgetLeft)}}
}

func required() Policy {
	p := DefaultPolicy()
	p.Required = []string{"burst", "budget"}
	return p
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestTaperReserve(t *testing.T) {
	taper := DefaultPolicy().Taper
	for _, tc := range []struct {
		name          string
		until, length time.Duration
		want          float64
	}{
		{"just after a reset", week, week, 0.15},
		{"half way", week / 2, week, 0.10},
		{"at the reset", 0, week, 0.05},
		{"past the reset clamps", -hour, week, 0.05},
		{"beyond the length clamps", 2 * week, week, 0.15},
		{"unknown length keeps the larger", hour, 0, 0.15},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := taper.Reserve(tc.until, tc.length); !near(got, tc.want) {
				t.Fatalf("Reserve(%v, %v) = %v, want %v", tc.until, tc.length, got, tc.want)
			}
		})
	}
	if got := (Taper{AfterReset: 0.1, BeforeReset: 0.1}).Reserve(3*hour, week); !near(got, 0.1) {
		t.Fatalf("a flat taper = %v, want 0.1", got)
	}
}

func TestPolicyCeiling(t *testing.T) {
	p := DefaultPolicy()
	w := budget(0.2, 42*hour)
	// 1 less a reserve of 5% plus 10% of the 42 hours left of 168.
	if got := p.Ceiling(w, epoch); !near(got, 0.925) {
		t.Fatalf("Ceiling = %v, want 0.925", got)
	}
	unstarted := w
	unstarted.Used, unstarted.ResetsAt = 0, time.Time{}
	if got := p.Ceiling(unstarted, epoch); !near(got, 0.85) {
		t.Fatalf("a window not started has its whole length ahead: %v, want 0.85", got)
	}
	unknown := w
	unknown.Length = 0
	if got := p.Ceiling(unknown, epoch); !near(got, 0.9) {
		t.Fatalf("unknown length = %v, want 1 less FallbackReserve", got)
	}
	p.Reserved = map[string]float64{"budget": 0.2}
	if got := p.Ceiling(w, epoch); !near(got, 0.725) {
		t.Fatalf("protected = %v, want 0.725", got)
	}
	p.UseReserved = true
	if got := p.Ceiling(w, epoch); !near(got, 0.925) {
		t.Fatalf("UseReserved = %v, want 0.925", got)
	}
	p.UseReserved, p.Reserved["budget"] = false, 1
	if got := p.Ceiling(w, epoch); got != 0 {
		t.Fatalf("ceiling below 0 = %v", got)
	}
}

func TestAssessRefusesReadingsThatCannotAuthorize(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Reading)
		reason Reason
	}{
		{"fresh", func(*Reading) {}, ReasonOK},
		{"missing a required window", func(r *Reading) { r.Windows = r.Windows[:1] }, ReasonUnread},
		{"no windows", func(r *Reading) { r.Windows = nil }, ReasonUnread},
		{"a name twice", func(r *Reading) { r.Windows[0].Name = "budget" }, ReasonUnread},
		{"unknown share", func(r *Reading) { r.Windows[0].Used = math.NaN() }, ReasonUnread},
		{"negative share", func(r *Reading) { r.Windows[0].Used = -0.1 }, ReasonUnread},
		{"infinite share", func(r *Reading) { r.Windows[0].Used = math.Inf(1) }, ReasonUnread},
		{"no observation time", func(r *Reading) { r.Windows[1].ObservedAt = time.Time{} }, ReasonUnread},
		{"started without a reset", func(r *Reading) { r.Windows[1].ResetsAt = time.Time{} }, ReasonUnread},
		{"not started, unknown length", func(r *Reading) {
			r.Windows[1].Used, r.Windows[1].ResetsAt, r.Windows[1].Length = 0, time.Time{}, 0
		}, ReasonUnread},
		{"negative length", func(r *Reading) { r.Windows[1].Length = -hour }, ReasonUnread},
		{"reset beyond its length", func(r *Reading) { r.Windows[1].ResetsAt = epoch.Add(200 * hour) }, ReasonOK},
		{"three minutes old", func(r *Reading) { r.Windows[1].ObservedAt = epoch.Add(-3 * time.Minute) }, ReasonStale},
		{"an hour ahead", func(r *Reading) { r.Windows[1].ObservedAt = epoch.Add(hour) }, ReasonStale},
		{"reset since the reading", func(r *Reading) { r.Windows[1].ResetsAt = epoch }, ReasonStale},
		{"unread beats stale", func(r *Reading) {
			r.Windows[0].Used = math.NaN()
			r.Windows[1].ObservedAt = epoch.Add(-3 * time.Minute)
		}, ReasonUnread},
		{"stale beats spent", func(r *Reading) {
			r.Windows[0].Used = 1
			r.Windows[1].ObservedAt = epoch.Add(-3 * time.Minute)
		}, ReasonStale},
		{"burst spent", func(r *Reading) { r.Windows[0].Used = 1 }, ReasonLimit},
		{"billed past the allowance", func(r *Reading) { r.Windows[1].Used = 1.05 }, ReasonLimit},
		{"budget inside its reserve", func(r *Reading) { r.Windows[1] = budget(0.86, week) }, ReasonReserve},
		{"burst not started", func(r *Reading) { r.Windows[0].Used, r.Windows[0].ResetsAt = 0, time.Time{} }, ReasonOK},
		{"expired", func(r *Reading) { r.ExpiresAt = epoch }, ReasonExpired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := pair(0.2, 0.2, week)
			tc.change(&r)
			st := Assess(r, epoch, required())
			if st.Usable != (tc.reason == ReasonOK) || st.Reason != tc.reason || st.Account != "a" {
				t.Fatalf("Assess = %+v, want reason %q", st, tc.reason)
			}
		})
	}
}

// A window refills at least once a Length, so a reset reported later than
// that after the reading is read as exactly one Length after it.
func TestAssessReadsAResetBeyondItsLengthAsOneLength(t *testing.T) {
	for _, tc := range []struct {
		name  string
		w     Window
		reset time.Time // the reset the standing carries
		want  Reason
	}{
		{"a day beyond", budget(0.2, week+24*hour), epoch.Add(week), ReasonOK},
		{"rounded up by seconds", budget(0.2, week+30*time.Second), epoch.Add(week), ReasonOK},
		{"exactly one length", budget(0.2, week), epoch.Add(week), ReasonOK},
		// The whole period ahead keeps the widest reserve, 15%.
		{"inside the reserve a whole period ahead", budget(0.86, 200*hour), epoch.Add(week), ReasonReserve},
		{"measured from the observation", func() Window {
			w := budget(0.2, week)
			w.ObservedAt = epoch.Add(-time.Minute)
			return w
		}(), epoch.Add(week - time.Minute), ReasonOK},
		{"still stale", func() Window {
			w := budget(0.2, week)
			w.ObservedAt = epoch.Add(-3 * time.Minute)
			return w
		}(), epoch.Add(week - 3*time.Minute), ReasonStale},
		{"unknown length is not clamped", func() Window {
			w := budget(0.2, 200*hour)
			w.Length = 0
			return w
		}(), epoch.Add(200 * hour), ReasonOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := Reading{Account: "a", Windows: []Window{burst(0.1, 5*hour), tc.w}}
			st := Assess(r, epoch, required())
			if st.Reason != tc.want || !st.Windows[1].ResetsAt.Equal(tc.reset) {
				t.Fatalf("Assess = %+v, window reset %v; want %q resetting at %v",
					st, st.Windows[1].ResetsAt, tc.want, tc.reset)
			}
			if tc.want != ReasonOK || tc.w.Length == 0 {
				return
			}
			// It stands exactly as a reading resetting there would.
			exact := r
			exact.Windows = []Window{r.Windows[0], tc.w}
			exact.Windows[1].ResetsAt = tc.reset
			want := Assess(exact, epoch, required())
			if st.Windows[1].Ceiling != want.Windows[1].Ceiling || st.Expiring != want.Expiring ||
				!st.ResetsAt.Equal(want.ResetsAt) {
				t.Fatalf("Assess = %+v, want %+v", st, want)
			}
		})
	}
	// The reading itself is left as read.
	r := Reading{Windows: []Window{budget(0.2, 200*hour)}}
	Assess(r, epoch, DefaultPolicy())
	if !r.Windows[0].ResetsAt.Equal(epoch.Add(200 * hour)) {
		t.Fatalf("the reading's reset was changed to %v", r.Windows[0].ResetsAt)
	}
}

func TestAssessWithoutRequiredWindowsTakesWhatTheReadingReports(t *testing.T) {
	r := Reading{Windows: []Window{budget(0.2, week)}}
	if st := Assess(r, epoch, DefaultPolicy()); !st.Usable {
		t.Fatalf("a window an account does not have does not apply: %+v", st)
	}
}

func TestAssessFreshnessIsRecomputedOnReuse(t *testing.T) {
	r, p := pair(0.2, 0.2, 84*hour), required()
	for _, tc := range []struct {
		at     time.Time
		reason Reason
	}{
		{epoch, ReasonOK},
		{epoch.Add(2 * time.Minute), ReasonOK},
		{epoch.Add(5 * time.Minute), ReasonStale},
		{epoch.Add(-3 * time.Second), ReasonOK},
		{epoch.Add(-10 * time.Second), ReasonStale},
	} {
		if st := Assess(r, tc.at, p); st.Reason != tc.reason {
			t.Fatalf("at %v: %+v, want %q", tc.at.Sub(epoch), st, tc.reason)
		}
	}
	p.Freshness.MaxAge = 86 * hour
	if st := Assess(r, epoch.Add(85*hour), p); st.Reason != ReasonStale {
		t.Fatalf("a passed reset invented a refill: %+v", st)
	}
}

func TestAssessReportsHeadroomMarginAndTheBindingBudget(t *testing.T) {
	st := Assess(pair(0.8, 0.7, 42*hour), epoch, required())
	if !st.Usable || st.ExpiringWindow != "budget" || !st.ResetsAt.Equal(epoch.Add(42*hour)) {
		t.Fatalf("Assess = %+v", st)
	}
	// 1 less a reserve of 5% plus 10% of 42/168, less the 0.7 used.
	if !near(st.Expiring, 0.225) || !near(st.Windows[1].Headroom, 0.225) || !near(st.Windows[1].Ceiling, 0.925) {
		t.Fatalf("expiring %v, window %+v, want 0.225 under 0.925", st.Expiring, st.Windows[1])
	}
	// The burst window is the tightest, so it sets the margin but never the
	// expiring quota.
	if st.MarginWindow != "burst" || !near(st.Margin, st.Windows[0].Headroom) || st.Margin >= st.Expiring {
		t.Fatalf("margin %v on %q, want the burst window's", st.Margin, st.MarginWindow)
	}
}

func TestAssessExpiringIgnoresWindowsThatNeverExpire(t *testing.T) {
	r := Reading{Windows: []Window{burst(0.1, hour)}}
	unknown := budget(0.1, hour)
	unknown.Kind = KindUnknown
	r.Windows = append(r.Windows, unknown)
	st := Assess(r, epoch, DefaultPolicy())
	if !st.Usable || !math.IsNaN(st.Expiring) || st.ExpiringWindow != "" || !st.ResetsAt.IsZero() {
		t.Fatalf("burst and unknown windows set the expiring quota: %+v", st)
	}
	credit := budget(0.5, 10*hour)
	credit.Name, credit.Kind = "credit", Credit
	r.Windows = append(r.Windows, credit)
	if st := Assess(r, epoch, DefaultPolicy()); st.ExpiringWindow != "credit" {
		t.Fatalf("a credit window is lost at its refresh: %+v", st)
	}
}

func TestAssessBindingBudgetWeighsHeadroomByTimeLeft(t *testing.T) {
	// A roomy window about to reset does not bind; one with little left a
	// week out does.
	roomy, tight := budget(0.1, 10*hour), budget(0.8, 160*hour)
	roomy.Name, tight.Name = "roomy", "tight"
	st := Assess(Reading{Windows: []Window{roomy, tight}}, epoch, DefaultPolicy())
	if st.ExpiringWindow != "tight" || !st.ResetsAt.Equal(tight.ResetsAt) {
		t.Fatalf("binding window = %q, want tight", st.ExpiringWindow)
	}
	// At the same reset the window with less headroom binds.
	a, b := budget(0.6, 42*hour), budget(0.4, 42*hour)
	b.Name = "other"
	p := DefaultPolicy()
	p.Reserved = map[string]float64{"budget": 0.2, "other": 0.45}
	if st := Assess(Reading{Windows: []Window{a, b}}, epoch, p); !st.Usable || st.ExpiringWindow != "other" || !near(st.Expiring, 0.075) {
		t.Fatalf("additional budget window = %+v", st)
	}
}

func TestAssessUsesTheSubscriptionEndBeforeTheNextReset(t *testing.T) {
	r := pair(0.2, 0.2, week)
	r.ExpiresAt = epoch.Add(hour)
	st := Assess(r, epoch, required())
	if !st.Usable || !st.ResetsAt.Equal(r.ExpiresAt) {
		t.Fatalf("Assess = %+v, want the subscription end as the deadline", st)
	}
	// The reserve tapers toward the end, not the later reset.
	if want := 1 - DefaultPolicy().Taper.Reserve(hour, week) - 0.2; !near(st.Expiring, want) {
		t.Fatalf("expiring %v, want %v", st.Expiring, want)
	}
	later := pair(0.2, 0.2, week)
	later.ExpiresAt = epoch.Add(8 * 24 * hour)
	got, ordinary := Assess(later, epoch, required()), Assess(pair(0.2, 0.2, week), epoch, required())
	if got.Expiring != ordinary.Expiring || !got.ResetsAt.Equal(ordinary.ResetsAt) {
		t.Fatalf("a later end changed the next reset: %+v", got)
	}
	unstarted := Reading{ExpiresAt: epoch.Add(hour), Windows: []Window{budget(0, 0)}}
	unstarted.Windows[0].ResetsAt = time.Time{}
	if st := Assess(unstarted, epoch, DefaultPolicy()); !st.ResetsAt.Equal(unstarted.ExpiresAt) {
		t.Fatalf("a window not started still ends with the subscription: %+v", st)
	}
}

func TestAssessRejectsExpiredSubscriptions(t *testing.T) {
	for _, until := range []time.Duration{-time.Second, 0, time.Nanosecond} {
		r := pair(0.2, 0.2, week)
		r.ExpiresAt = epoch.Add(until)
		st := Assess(r, epoch, required())
		if until <= 0 {
			if st.Usable || st.Reason != ReasonExpired || !st.ResetsAt.Equal(r.ExpiresAt) || st.Windows != nil {
				t.Fatalf("Assess at %v = %+v, want expired", until, st)
			}
		} else if !st.Usable || math.IsInf(st.Expiring, 0) {
			t.Fatalf("Assess before the end = %+v, want usable", st)
		}
	}
}

func TestAssessTheWindowShutLongestGivesTheReason(t *testing.T) {
	// The burst window is spent for two hours; the budget window is inside
	// its reserve for three days.
	r := Reading{Windows: []Window{burst(1, 2*hour), budget(0.95, 72*hour)}}
	if st := Assess(r, epoch, DefaultPolicy()); st.Usable || st.Reason != ReasonReserve {
		t.Fatalf("strict = %+v, want reserve", st)
	}
	p := DefaultPolicy()
	p.Strict = false
	if st := Assess(r, epoch, p); st.Usable || st.Reason != ReasonLimit || st.InReserve {
		t.Fatalf("non-strict = %+v, want limit", st)
	}
	if st := Assess(r, epoch, p); st.Windows[0].Reason != ReasonLimit || st.Windows[1].Reason != ReasonReserve {
		t.Fatalf("window reasons = %q, %q", st.Windows[0].Reason, st.Windows[1].Reason)
	}
}

func TestAssessNonStrictKeepsAReserveAccountUsableUntilSpent(t *testing.T) {
	p := DefaultPolicy()
	p.Strict = false
	st := Assess(Reading{Windows: []Window{budget(0.95, 84*hour)}}, epoch, p)
	if !st.Usable || !st.InReserve || st.Reason != ReasonReserve || st.Margin >= 0 {
		t.Fatalf("reserve account = %+v", st)
	}
	if st := Assess(Reading{Windows: []Window{budget(1, 84*hour)}}, epoch, p); st.Usable || st.Reason != ReasonLimit {
		t.Fatalf("spent account = %+v", st)
	}
	p.Reserved = map[string]float64{"budget": 0.2}
	if st := Assess(Reading{Windows: []Window{budget(0.75, 84*hour)}}, epoch, p); st.Usable || st.Reason != ReasonReservedCapacity {
		t.Fatalf("non-strict crossed protected capacity: %+v", st)
	}
}

func TestAssessFlatReserve(t *testing.T) {
	r := Reading{Windows: []Window{budget(0.93, hour)}}
	if st := Assess(r, epoch, DefaultPolicy()); !st.Usable {
		t.Fatalf("an hour from its reset the taper is near 5%%: %+v", st)
	}
	p := DefaultPolicy()
	p.Taper = Taper{AfterReset: 0.1, BeforeReset: 0.1}
	if st := Assess(r, epoch, p); st.Usable || st.Reason != ReasonReserve {
		t.Fatalf("a flat 10%% reserve = %+v", st)
	}
}

func TestProtectedCapacitySeparatesOrdinaryAndAuthorizedWork(t *testing.T) {
	r := pair(0.7, 0.7, week)
	p := required()
	p.Reserved = map[string]float64{"burst": 0.2, "budget": 0.1}
	if st := Assess(r, epoch, p); st.Usable || st.Reason != ReasonReservedCapacity {
		t.Fatalf("ordinary = %+v", st)
	}
	p.UseReserved = true
	if st := Assess(r, epoch, p); !st.Usable || st.Expiring != Assess(r, epoch, required()).Expiring {
		t.Fatalf("authorized = %+v", st)
	}
	if st := Assess(pair(0.86, 0.7, week), epoch, p); st.Usable || st.Reason != ReasonReserve {
		t.Fatalf("authorized work crossed the reserve: %+v", st)
	}
	if st := Assess(pair(0.2, 1, week), epoch, p); st.Usable || st.Reason != ReasonLimit {
		t.Fatalf("authorized work crossed the limit: %+v", st)
	}
}

func TestProtectedCapacityLowersHeadroomAndMargin(t *testing.T) {
	r := pair(0.2, 0.6, 42*hour)
	p := required()
	p.Reserved = map[string]float64{"budget": 0.2}
	before, after := Assess(r, epoch, required()), Assess(r, epoch, p)
	if !after.Usable || !near(after.Expiring, before.Expiring-0.2) || after.Margin != after.Expiring {
		t.Fatalf("before %+v, after %+v", before, after)
	}
}

func TestProtectedCapacityDoesNotAuthorizeInvalidReadings(t *testing.T) {
	p := required()
	p.UseReserved, p.Reserved = true, map[string]float64{"budget": 0.2}
	r := pair(0.2, 0.2, hour)
	r.Windows[1].ObservedAt = epoch.Add(-3 * time.Minute)
	if st := Assess(r, epoch, p); st.Usable || st.Reason != ReasonStale {
		t.Fatalf("stale reading = %+v", st)
	}
	r = pair(0.2, math.NaN(), hour)
	if st := Assess(r, epoch, p); st.Usable || st.Reason != ReasonUnread {
		t.Fatalf("unknown share = %+v", st)
	}
}

func TestAssessRejectsInvalidPolicies(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Policy)
	}{
		{"negative reserve", func(p *Policy) { p.Reserved = map[string]float64{"burst": -0.01} }},
		{"reserve above the window", func(p *Policy) { p.Reserved = map[string]float64{"budget": 1.01} }},
		{"NaN reserve", func(p *Policy) { p.Reserved = map[string]float64{"budget": math.NaN()} }},
		{"infinite reserve", func(p *Policy) { p.Reserved = map[string]float64{"burst": math.Inf(1)} }},
		{"reserve for a window not read", func(p *Policy) { p.Reserved = map[string]float64{"budgets": 0.1} }},
		{"taper above 1", func(p *Policy) { p.Taper.AfterReset = 1.5 }},
		{"NaN taper", func(p *Policy) { p.Taper.BeforeReset = math.NaN() }},
		{"negative fallback", func(p *Policy) { p.FallbackReserve = -0.1 }},
		{"negative age", func(p *Policy) { p.Freshness.MaxAge = -time.Second }},
		{"negative skew", func(p *Policy) { p.Freshness.MaxSkew = -time.Second }},
	} {
		for _, access := range []bool{false, true} {
			p := required()
			tc.change(&p)
			p.UseReserved = access
			if st := Assess(pair(0.1, 0.1, hour), epoch, p); st.Usable || st.Reason != ReasonInvalidOptions {
				t.Fatalf("%s, UseReserved %v: %+v", tc.name, access, st)
			}
		}
	}
}

func TestAssessProjectsUnusedQuotaFromTheObservation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		window Window
		policy func(*Policy)
		want   float64
	}{
		// 0.2 used over the 84 hours since the window opened, 84 to go.
		{"window average", budget(0.2, 84*hour), nil, 0.6},
		// 0.4 used, 18 hours from the observation to the reset at 0.02 an hour.
		{"measured pace", func() Window {
			w := budget(0.4, 12*hour)
			w.ObservedAt, w.BurnPerHour = epoch.Add(-6*hour), 0.02
			return w
		}(), func(p *Policy) { p.Freshness.MaxAge = 6 * hour }, 0.24},
		{"under an hour into the window", budget(0.2, 167*hour+30*time.Minute), nil, math.NaN()},
		{"unknown length without a pace", func() Window { w := budget(0.2, 200*hour); w.Length = 0; return w }(), nil, math.NaN()},
		{"unknown length with a pace", func() Window {
			w := budget(0.2, 200*hour)
			w.Length, w.BurnPerHour = 0, 0.001
			return w
		}(), nil, 0.6},
		{"not started", func() Window { w := budget(0, 0); w.ResetsAt = time.Time{}; return w }(), nil, math.NaN()},
		{"negative pace", func() Window { w := budget(0.2, 84*hour); w.BurnPerHour = -0.01; return w }(), nil, math.NaN()},
		{"spent before the reset", func() Window { w := budget(0.9, 84*hour); w.BurnPerHour = 0.01; return w }(), nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := DefaultPolicy()
			if tc.policy != nil {
				tc.policy(&p)
			}
			st := Assess(Reading{Windows: []Window{tc.window}}, epoch, p)
			got := st.Windows[0].ProjectedUnused
			if math.IsNaN(tc.want) != math.IsNaN(got) || (!math.IsNaN(tc.want) && !near(got, tc.want)) {
				t.Fatalf("ProjectedUnused = %v, want %v (%+v)", got, tc.want, st.Windows[0])
			}
		})
	}
}

func TestAssessUnknownLengthUsesTheFallbackReserve(t *testing.T) {
	w := budget(0.2, 200*hour)
	w.Length = 0
	st := Assess(Reading{Windows: []Window{w}}, epoch, DefaultPolicy())
	if !st.Usable || !near(st.Windows[0].Ceiling, 0.9) || !near(st.Expiring, 0.7) {
		t.Fatalf("Assess = %+v", st)
	}
}

func TestAssessNotStartedWindowHasItsWholeLengthAhead(t *testing.T) {
	w := budget(0, 0)
	w.ResetsAt = time.Time{}
	st := Assess(Reading{Windows: []Window{w}}, epoch, DefaultPolicy())
	if !st.Usable || !near(st.Expiring, 0.85) || !st.ResetsAt.Equal(epoch.Add(week)) || !st.Windows[0].ResetsAt.IsZero() {
		t.Fatalf("Assess = %+v", st)
	}
}

func TestAssessLeavesTheReadingIntact(t *testing.T) {
	r := pair(0.2, 0.2, week)
	r.ExpiresAt = epoch.Add(hour)
	st := Assess(r, epoch, required())
	st.Windows[1].Used = 0.9
	if w := r.Windows[1]; w.Used != 0.2 || !w.ResetsAt.Equal(epoch.Add(week)) {
		t.Fatalf("Assess changed or shares the caller's reading: %+v", w)
	}
}

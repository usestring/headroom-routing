package budget

import (
	"math"
	"math/rand/v2"
	"strings"
	"testing"
	"time"
)

// hourStart is the start of the hour the tests' now falls in.
var hourStart = time.Date(2026, 12, 1, 7, 0, 0, 0, time.UTC)

// byAge is use given by age, newest first (ages[0] is the hour now is in),
// as an Hourly.
func byAge(ages ...float64) Hourly {
	h := Hourly{Start: hourStart.Add(-time.Duration(len(ages)-1) * time.Hour), Units: make([]float64, len(ages))}
	for a, u := range ages {
		h.Units[len(ages)-1-a] = u
	}
	return h
}

func at(elapsed time.Duration) time.Time { return hourStart.Add(elapsed) }

func TestUsedSlides(t *testing.T) {
	h := byAge(0.1, 0, 0, 0, 0.2, 0.3)
	for _, tc := range []struct {
		name    string
		span    time.Duration
		elapsed time.Duration
		want    float64
	}{
		{"the oldest hour two-thirds in at :20", 5 * time.Hour, 20 * time.Minute, 0.3 + 0.3*2.0/3},
		{"the oldest hour whole at :00", 5 * time.Hour, 0, 0.6},
		{"a span past all use", 24 * time.Hour, 59 * time.Minute, 0.6},
		{"an hour span holds the hour now is in", time.Hour, 30 * time.Minute, 0.1},
	} {
		if got := Used(h, tc.span, at(tc.elapsed)); math.Abs(got-tc.want) > 1e-12 {
			t.Errorf("%s: used %v, want %v", tc.name, got, tc.want)
		}
	}
	future := Hourly{Start: hourStart.Add(time.Hour), Units: []float64{5}}
	if got := Used(future, 5*time.Hour, at(0)); got != 0 {
		t.Errorf("an hour not yet started counted %v", got)
	}
}

func TestFreeIn(t *testing.T) {
	h := byAge(0.1, 0, 0, 0, 0.2, 0.3)
	// 0.5 at :20 against 0.45: the oldest hour (0.3) has 0.2 in the window;
	// it falls to 0.15 at :30, one second past which the window is under.
	if got := freeIn(h, 5*time.Hour, at(20*time.Minute), 0.45); got != 10*time.Minute+time.Second {
		t.Fatalf("freeIn = %v", got)
	}
	if got := freeIn(h, 5*time.Hour, at(20*time.Minute), 0.6); got != 0 {
		t.Fatalf("freeIn under the limit = %v", got)
	}
	if got := freeIn(h, 5*time.Hour, at(20*time.Minute), 0); got != 6*time.Hour {
		t.Fatalf("freeIn under a zero limit = %v, want the span and an hour", got)
	}
	// The wait is the first moment the window is under.
	r := rand.New(rand.NewPCG(1, 2))
	for i := range 2000 {
		ages := make([]float64, 25)
		for a := range ages {
			if r.IntN(3) == 0 {
				ages[a] = r.Float64()
			}
		}
		h := byAge(ages...)
		span := []time.Duration{5 * time.Hour, 24 * time.Hour}[i%2]
		now := at(time.Duration(r.IntN(3600)) * time.Second)
		limit := r.Float64() * 2
		d := freeIn(h, span, now, limit)
		if got := Used(h, span, now.Add(d)); got >= limit {
			t.Fatalf("case %d: at +%v the window holds %v >= %v", i, d, got, limit)
		}
		if d >= 2*time.Second {
			if got := Used(h, span, now.Add(d-2*time.Second)); got < limit {
				t.Fatalf("case %d: under %v already at +%v, not first at +%v", i, limit, d-2*time.Second, d)
			}
		}
	}
}

// Used sums newest hour first and takes the oldest hour's share as the
// time into the hour in seconds over 3600, so callers that count use the
// same way get the same bits.
func TestUsedBits(t *testing.T) {
	newest, mid, oldest := 0.1, 0.2, 0.3
	if got, want := Used(byAge(newest, mid, oldest), 5*time.Hour, at(0)), newest+mid+oldest; got != want {
		t.Errorf("newest first: %v, want %v", got, want)
	}
	if got := Check(Caps{Windows: []Cap{{"5h", 5 * time.Hour, 0.6}}}, byAge(newest, mid, oldest), at(0), false); got.Allowed {
		t.Errorf("use summed newest first reaches 0.6: %+v", got)
	}
	// A minute and 44ns in, the oldest hour's share taken as seconds over
	// 3600 differs in the last bit from nanoseconds over an hour.
	if got := Used(byAge(0.1, 0, 0, 0, 0, 0.3), 5*time.Hour, at(time.Minute+44)); got != 0.3949999999963334 {
		t.Errorf("share of the oldest hour: %v, want 0.3949999999963334", got)
	}
}

// The crossing is rounded to the second, not truncated: 0.4 at :23 against
// 0.25 falls under 419.9999999999999s on, which is 7m, and a second past it.
func TestFreeInRounds(t *testing.T) {
	if got := freeIn(byAge(0.1, 0, 0, 0, 0, 0.3), 5*time.Hour, at(23*time.Minute), 0.25); got != 7*time.Minute+time.Second {
		t.Fatalf("freeIn = %v, want 7m1s", got)
	}
}

// Waits are bounded before the pick, so caps past RetryMax tie and the first
// listed names the refusal.
func TestCheckBounds(t *testing.T) {
	now := at(20 * time.Minute)
	c := caps(0.65, 1.5)
	if got := Check(c, byAge(2), now, false); got.Window != "24h" {
		t.Fatalf("unbounded: %+v, want the 24h cap", got)
	}
	c.RetryMin, c.RetryMax = time.Minute, time.Hour
	if got := Check(c, byAge(2), now, false); got != (CheckResult{Window: "5h", RetryAfter: time.Hour}) {
		t.Fatalf("both past RetryMax: %+v, want the 5h cap at an hour", got)
	}
	// 0.6 in the hour from 5h ago is 0.5 in 5h at :10; it is under 0.45 a
	// quarter into that hour (5m1s on) and under 0.4 a third in (10m1s on).
	// Both are under RetryMin, so they tie at it and the first listed names
	// the refusal.
	h, now := byAge(0, 0, 0, 0, 0, 0.6), at(10*time.Minute)
	two := Caps{Windows: []Cap{{"a", 5 * time.Hour, 0.45}, {"b", 5 * time.Hour, 0.4}}}
	if got := Check(two, h, now, false); got != (CheckResult{Window: "b", RetryAfter: 10*time.Minute + time.Second}) {
		t.Fatalf("unbounded: %+v", got)
	}
	two.RetryMin = 15 * time.Minute
	if got := Check(two, h, now, false); got != (CheckResult{Window: "a", RetryAfter: 15 * time.Minute}) {
		t.Fatalf("both under RetryMin: %+v", got)
	}
}

func TestAccountWindows(t *testing.T) {
	for _, tc := range []struct {
		name             string
		spend, perWindow []float64
		want             float64
	}{
		{"two classes", []float64{30, 10}, []float64{100, 50}, 0.5},
		{"a class with no cost per window counts nothing", []float64{30, 10}, []float64{100, 0}, 0.3},
		{"a class past the costs given counts nothing", []float64{30, 10}, []float64{100}, 0.3},
		{"nothing spent", nil, []float64{100}, 0},
	} {
		if got := AccountWindows(tc.spend, tc.perWindow); math.Abs(got-tc.want) > 1e-12 {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestEnforcing(t *testing.T) {
	both := Trigger{BelowRunout: 36 * time.Hour, BelowBurstHeadroom: 0.4}
	none := time.Duration(math.MaxInt64)
	for _, tc := range []struct {
		name     string
		t        Trigger
		runout   time.Duration
		headroom float64
		want     bool
	}{
		{"a near run-out", both, 12 * time.Hour, 0.9, true},
		{"a run-out already passed", both, -time.Hour, 0.9, true},
		{"a far run-out", both, 48 * time.Hour, 0.9, false},
		{"no run-out forecast", both, none, 0.9, false},
		{"thin burst headroom", both, none, 0.3, true},
		{"unknown burst headroom", both, none, math.NaN(), false},
		{"run-out trigger off", Trigger{BelowBurstHeadroom: 0.4}, 0, 0.9, false},
		{"headroom trigger off", Trigger{BelowRunout: 36 * time.Hour}, none, 0, false},
		{"no triggers", Trigger{}, 0, 0, false},
	} {
		if got := Enforcing(tc.t, tc.runout, tc.headroom); got != tc.want {
			t.Errorf("%s: Enforcing = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func caps(short, day float64) Caps {
	return Caps{Windows: []Cap{{"5h", 5 * time.Hour, short}, {"24h", 24 * time.Hour, day}}, NewSessionShare: 0.9}
}

func TestAdmit(t *testing.T) {
	now := at(20 * time.Minute)
	near := byAge(0.6) // 0.6 of 0.65 in 5h, all in this hour
	for _, tc := range []struct {
		name       string
		c          Caps
		h          Hourly
		newSession bool
		want       CheckResult
	}{
		{"a running session under the cap", caps(0.65, 1.5), near, false, CheckResult{Allowed: true}},
		// 0.6 all in this hour falls under 0.585 only as the hour leaves the
		// window, 5h from its start (4h40m from :20), spread evenly over it:
		// a fortieth of the hour, 1m30s, later, and a second.
		{"a new session past its share of the cap", caps(0.65, 1.5), near, true, CheckResult{Window: "5h", RetryAfter: 4*time.Hour + 41*time.Minute + 31*time.Second}},
		{"no new-session share", Caps{Windows: caps(0.65, 1.5).Windows}, near, true, CheckResult{Allowed: true}},
		{"a share of one", Caps{Windows: caps(0.65, 1.5).Windows, NewSessionShare: 1}, near, true, CheckResult{Allowed: true}},
		{"unlimited", Caps{Windows: caps(0.65, 1.5).Windows, Unlimited: true}, byAge(5), true, CheckResult{Allowed: true}},
		{"higher caps", caps(2, 3), near, true, CheckResult{Allowed: true}},
		{"past the whole cap, even running", caps(0.65, 1.5), byAge(0.7), false, CheckResult{Window: "5h", RetryAfter: 4*time.Hour + 44*time.Minute + 18*time.Second}},
		{"a fresh consumer", caps(0.65, 1.5), Hourly{}, true, CheckResult{Allowed: true}},
		{"a zero cap refuses", caps(0, 1.5), Hourly{}, false, CheckResult{Window: "5h", RetryAfter: 6 * time.Hour}},
	} {
		if got := Check(tc.c, tc.h, now, tc.newSession); got != tc.want {
			t.Errorf("%s: %+v, want %+v", tc.name, got, tc.want)
		}
	}
	// 1.4 ten hours ago and 0.2 now is past 1.5 in 24h but not 0.65 in 5h.
	ages := make([]float64, 11)
	ages[0], ages[10] = 0.2, 1.4
	if got := Check(caps(0.65, 1.5), byAge(ages...), now, false); got.Allowed || got.Window != "24h" {
		t.Fatalf("24h cap: %+v", got)
	}
	// Past both caps, the refusal names the one that frees last.
	if got := Check(caps(0.65, 1.5), byAge(ages...), now, false); got.RetryAfter <= 4*time.Hour {
		t.Fatalf("24h cap frees in %v", got.RetryAfter)
	}
	both := byAge(2)
	if got := Check(caps(0.65, 1.5), both, now, false); got.Window != "24h" || got.RetryAfter != 23*time.Hour+55*time.Minute+time.Second {
		t.Fatalf("both caps: %+v, want the 24h cap, which frees last", got)
	}
}

// label makes a metric label from a consumer name, replacing characters a
// label may not hold.
func label(name string) string {
	return strings.NewReplacer(":", "-", ";", "-").Replace(strings.ToLower(name))
}

func TestPolicyFor(t *testing.T) {
	def := caps(0.65, 1.5)
	def.RetryMax = time.Hour
	p := Policy{Default: def, Overrides: map[string]Caps{
		" Team:0xBob ": {Unlimited: true},
		"big":          {Windows: []Cap{{"24h", 24 * time.Hour, 3}}, NewSessionShare: 0.5, RetryMax: 2 * time.Hour},
		"carol":        {Windows: []Cap{{"5h", 5 * time.Hour, 2}, {"1h", time.Hour, 0.3}}},
	}}
	if got := p.For("TEAM:0xbob", "team-0xbob"); !got.Unlimited {
		t.Fatalf("override by name, any case: %+v", got)
	}
	if got := p.For("nobody", "team-0xbob"); got.Unlimited || got.Windows[0].Limit != 0.65 {
		t.Fatalf("an override by name does not match its label in For: %+v", got)
	}
	got := p.For("big")
	if got.Windows[0].Limit != 0.65 || got.Windows[1].Limit != 3 || got.NewSessionShare != 0.5 || got.RetryMax != 2*time.Hour {
		t.Fatalf("an override keeps the default caps it leaves out: %+v", got)
	}
	got = p.For("carol")
	if len(got.Windows) != 3 || got.Windows[0].Limit != 2 || got.Windows[2].Name != "1h" || got.NewSessionShare != 0.9 || got.RetryMax != time.Hour {
		t.Fatalf("an override adds caps and inherits the share and bounds: %+v", got)
	}
	if got := p.For("dave"); got.Windows[0].Limit != 0.65 || got.Unlimited {
		t.Fatalf("no override: %+v", got)
	}
	if def.Windows[0].Limit != 0.65 {
		t.Fatal("an override changed Default")
	}
}

// An override written by a consumer's name applies where the consumer is
// known only by its label, and one written by the label applies too.
func TestPolicyForLabel(t *testing.T) {
	def := caps(0.65, 1.5)
	for _, overrides := range []map[string]Caps{
		{"team:0xbob": {Unlimited: true}},
		{"team-0xbob": {Unlimited: true}},
	} {
		p := Policy{Default: def, Overrides: overrides}
		if got := p.ForLabel("team-0xbob", label); !got.Unlimited {
			t.Fatalf("overrides %v: %+v", overrides, got)
		}
		if got := p.ForLabel("team-dave", label); got.Unlimited {
			t.Fatalf("overrides %v: another label matched: %+v", overrides, got)
		}
	}
	// Two names with one label resolve to the least, whatever the map order.
	p := Policy{Default: def, Overrides: map[string]Caps{
		"x;y": {Windows: []Cap{{"5h", 5 * time.Hour, 2}}},
		"x:y": {Windows: []Cap{{"5h", 5 * time.Hour, 1}}},
	}}
	for range 20 {
		if got := p.ForLabel("x-y", label); got.Windows[0].Limit != 1 {
			t.Fatalf("label shared by two names: %+v, want the override of x:y", got)
		}
	}
}

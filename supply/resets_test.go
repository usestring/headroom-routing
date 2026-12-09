package supply

import (
	"cmp"
	"encoding/json"
	"math"
	"os"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/usestring/headroom-routing/quota"
)

var epoch = time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)

const (
	hour = time.Hour
	week = 7 * 24 * time.Hour
)

// shapes gives each window name the fixtures use its Kind and Length.
var shapes = map[string]struct {
	kind   quota.Kind
	length time.Duration
}{
	"burst":  {quota.Burst, 5 * hour},
	"budget": {quota.Budget, week},
	"model":  {quota.Budget, week},
}

// window is a fixture window read at epoch, resetting left after it.
func window(name string, used float64, left time.Duration) quota.Window {
	s := shapes[name]
	return quota.Window{Name: name, Kind: s.kind, Used: used, ResetsAt: epoch.Add(left), Length: s.length,
		ObservedAt: epoch, BurnPerHour: math.NaN()}
}

// policy requires the burst and budget windows, as the fixtures assume.
func policy() quota.Policy {
	p := quota.DefaultPolicy()
	p.Required = []string{"burst", "budget"}
	return p
}

func TestResetRecommendations(t *testing.T) {
	data, err := os.ReadFile("testdata/reset-recommendations.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name     string
		Accounts []struct {
			ID            string
			ObservedHours int
			Windows       map[string]struct {
				Used  float64
				Reset int
			}
		}
		Offers []struct {
			ID, Account   string
			Hours         int
			Windows       []string
			MinUsed       float64
			RedeemedHours *int
		}
		Want *struct{ ID, Reason string }
	}
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	at := func(hours int) time.Time { return epoch.Add(time.Duration(hours) * hour) }

	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			readings := make(map[string]quota.Reading, len(tc.Accounts))
			for _, account := range tc.Accounts {
				r := quota.Reading{Account: account.ID}
				for name, w := range account.Windows {
					if _, ok := shapes[name]; !ok {
						t.Fatalf("fixture window %q has no shape", name)
					}
					qw := window(name, w.Used, time.Duration(w.Reset)*hour)
					qw.ObservedAt = at(account.ObservedHours)
					r.Windows = append(r.Windows, qw)
				}
				// Map order is random; Assess does not depend on order, but
				// a stable order keeps failures reproducible.
				slices.SortFunc(r.Windows, func(a, b quota.Window) int { return cmp.Compare(a.Name, b.Name) })
				readings[account.ID] = r
			}
			var offers []ResetOffer
			var want *ResetRecommendation
			for _, fixture := range tc.Offers {
				offer := ResetOffer{
					ID: fixture.ID, Account: fixture.Account, ExpiresAt: at(fixture.Hours), Windows: fixture.Windows,
					MinUsed: fixture.MinUsed,
				}
				if fixture.RedeemedHours != nil {
					offer.RedeemedAt = at(*fixture.RedeemedHours)
				}
				offers = append(offers, offer)
				if tc.Want != nil && fixture.ID == tc.Want.ID {
					want = &ResetRecommendation{
						OfferID: offer.ID, Account: offer.Account, ExpiresAt: offer.ExpiresAt,
						Reason: ResetReason(tc.Want.Reason),
					}
				}
			}
			if tc.Want != nil && want == nil {
				t.Fatalf("fixture has no offer named %q", tc.Want.ID)
			}
			if got := RecommendReset(epoch, readings, offers, policy()); !reflect.DeepEqual(got, want) {
				t.Fatalf("got %+v, want %+v", got, want)
			}
			for _, account := range tc.Accounts {
				for _, w := range readings[account.ID].Windows {
					if fixture := account.Windows[w.Name]; w.Used != fixture.Used {
						t.Errorf("%s/%s was changed to %v", account.ID, w.Name, w.Used)
					}
				}
			}
		})
	}
}

// recommends reports whether RecommendReset picks the single offer of a
// single account under the fixtures' policy.
func recommends(t *testing.T, r quota.Reading, offer ResetOffer) bool {
	t.Helper()
	r.Account, offer.Account = "account", "account"
	if offer.ID == "" {
		offer.ID = "reset"
	}
	got := RecommendReset(epoch, map[string]quota.Reading{"account": r}, []ResetOffer{offer}, policy())
	if got != nil && got.OfferID != offer.ID {
		t.Fatalf("recommended %q, an offer it was not given", got.OfferID)
	}
	return got != nil
}

func TestResetForecastSubscriptionExpiration(t *testing.T) {
	// Each budget window reaches its limit at the given span after epoch.
	limit42 := window("budget", 0.72, 60*hour)
	// In float arithmetic this one reaches its limit a nanosecond before 38
	// hours unless the projection is rounded.
	limit38 := window("budget", 0.05, 166*hour)
	for _, tc := range []struct {
		name      string
		budget    quota.Window
		expiresAt time.Time
		want      bool
	}{
		{name: "before exhaustion", budget: limit42, expiresAt: epoch.Add(12 * hour)},
		{name: "at exhaustion", budget: limit42, expiresAt: epoch.Add(42 * hour)},
		{name: "after exhaustion", budget: limit42, expiresAt: epoch.Add(48 * hour), want: true},
		{name: "no fixed expiration", budget: limit42, want: true},
		{name: "at an exhaustion float arithmetic misses", budget: limit38, expiresAt: epoch.Add(38 * hour)},
		{name: "after an exhaustion float arithmetic misses", budget: limit38, expiresAt: epoch.Add(39 * hour), want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := quota.Reading{
				ExpiresAt: tc.expiresAt,
				Windows:   []quota.Window{window("burst", 0.1, 3*hour), tc.budget},
			}
			if got := recommends(t, r, ResetOffer{ExpiresAt: epoch.Add(24 * hour)}); got != tc.want {
				t.Fatalf("got recommendation %v, want %v", got, tc.want)
			}
		})
	}
}

func TestResetForecastOtherBudgetWindow(t *testing.T) {
	for _, tc := range []struct {
		name    string
		windows []string
		want    bool
	}{
		{name: "all windows", want: true},
		{name: "the binding window", windows: []string{"model"}, want: true},
		{name: "only a window that does not bind", windows: []string{"budget"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := quota.Reading{Windows: []quota.Window{
				window("burst", 0.1, 3*hour), window("budget", 0.1, 60*hour), window("model", 0.72, 60*hour),
			}}
			if got := recommends(t, r, ResetOffer{ExpiresAt: epoch.Add(24 * hour), Windows: tc.windows}); got != tc.want {
				t.Fatalf("got recommendation %v, want %v", got, tc.want)
			}
		})
	}
}

// The projection reads each window's Kind, Length and pace rather than its
// name.
func TestResetForecastWindowShape(t *testing.T) {
	// binding is a window that, at its average pace, reaches its limit 42
	// hours after epoch, 18 hours before its reset.
	binding := func(kind quota.Kind) quota.Window {
		w := window("budget", 0.72, 60*hour)
		w.Kind = kind
		return w
	}
	for _, tc := range []struct {
		name   string
		budget quota.Window
		offer  time.Duration
		want   bool
	}{
		{name: "budget", budget: binding(quota.Budget), offer: 24 * hour, want: true},
		{name: "credit", budget: binding(quota.Credit), offer: 24 * hour, want: true},
		{name: "a burst window never binds", budget: binding(quota.Burst), offer: 24 * hour},
		{name: "a window of unknown kind never binds", budget: binding(quota.KindUnknown), offer: 24 * hour},
		{
			name: "a measured pace replaces the average",
			budget: func() quota.Window {
				w := binding(quota.Budget)
				w.BurnPerHour = 0.28 / 30 // the limit comes 30 hours after epoch
				return w
			}(),
			offer: 36 * hour,
		},
		{
			name: "a measured pace projects without a length",
			budget: func() quota.Window {
				w := binding(quota.Budget)
				w.Length, w.BurnPerHour = 0, 0.28/42
				return w
			}(),
			offer: 24 * hour, want: true,
		},
		{
			name: "no pace without a length",
			budget: func() quota.Window {
				w := binding(quota.Budget)
				w.Length = 0
				return w
			}(),
			offer: 24 * hour,
		},
		{
			name: "under an hour of history has no average",
			// Half an hour at this pace would reach the limit 9.5 hours
			// after epoch, after the offer expires.
			budget: window("budget", 0.05, week-30*time.Minute),
			offer:  6 * hour,
		},
		{
			name: "a measured pace of zero never binds",
			budget: func() quota.Window {
				w := binding(quota.Budget)
				w.BurnPerHour = 0
				return w
			}(),
			offer: 24 * hour,
		},
		{
			// Read as resetting a week after epoch, it reaches its limit
			// after that reset rather than before the 200 hours reported.
			name: "a reset beyond the period is read as one period",
			budget: func() quota.Window {
				w := window("budget", 0.72, 200*hour)
				w.BurnPerHour = 0.28 / 180
				return w
			}(),
			offer: 24 * hour,
		},
		{
			name: "an offer that outlives the period waits",
			budget: func() quota.Window {
				w := binding(quota.Budget)
				w.Length, w.ResetsAt, w.BurnPerHour = 20*hour, epoch.Add(20*hour), 0.28/18
				return w
			}(),
			offer: 21 * hour,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := quota.Reading{Windows: []quota.Window{window("burst", 0.1, 3*hour), tc.budget}}
			if got := recommends(t, r, ResetOffer{ExpiresAt: epoch.Add(tc.offer)}); got != tc.want {
				t.Fatalf("got recommendation %v, want %v", got, tc.want)
			}
		})
	}
}

func TestResetForecastEdges(t *testing.T) {
	burst := window("burst", 0.1, 3*hour)
	binding := window("budget", 0.72, 60*hour) // reaches its limit 42 hours after epoch
	for _, tc := range []struct {
		name    string
		windows []quota.Window
		want    bool
	}{
		{
			// Its projection is far past any time a Duration can hold.
			name:    "a window too slow to bind does not block",
			windows: []quota.Window{burst, binding, window("model", 1e-9, 60*hour)},
			want:    true,
		},
		{
			// At its average pace it reaches its limit 126 hours after
			// epoch, as it resets.
			name:    "a window that runs out as it refills leaves no gap",
			windows: []quota.Window{burst, window("budget", 0.25, 126*hour)},
		},
		{
			name: "a window not yet started never binds",
			windows: []quota.Window{burst, func() quota.Window {
				w := window("budget", 0, 0)
				w.ResetsAt, w.BurnPerHour = time.Time{}, 0.01
				return w
			}()},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := quota.Reading{Windows: tc.windows}
			if got := recommends(t, r, ResetOffer{ExpiresAt: epoch.Add(24 * hour)}); got != tc.want {
				t.Fatalf("got recommendation %v, want %v", got, tc.want)
			}
		})
	}
}

func TestResetMinUsed(t *testing.T) {
	// The account is spent, so an offer that may be redeemed adds capacity.
	spent := quota.Reading{Windows: []quota.Window{window("burst", 0.1, 3*hour), window("budget", 1, 60*hour)}}
	for _, tc := range []struct {
		name    string
		minUsed float64
		want    bool
	}{
		{name: "none", minUsed: 0, want: true},
		{name: "below a cleared window's use", minUsed: 0.99, want: true},
		{name: "at a cleared window's use", minUsed: 1},
		{name: "negative", minUsed: -0.1},
		{name: "above a whole window", minUsed: 1.1},
		{name: "not a number", minUsed: math.NaN()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			offer := ResetOffer{ExpiresAt: epoch.Add(24 * hour), MinUsed: tc.minUsed}
			if got := recommends(t, spent, offer); got != tc.want {
				t.Fatalf("got recommendation %v, want %v", got, tc.want)
			}
		})
	}
}

// A reading the policy refuses to judge never establishes exhaustion, and the
// reopened account must pass the caller's policy, not a default.
func TestResetUsesPolicy(t *testing.T) {
	spent := quota.Reading{Account: "a", Windows: []quota.Window{window("burst", 0.1, 3*hour), window("budget", 1, 60*hour)}}
	offers := []ResetOffer{{ID: "reset", Account: "a", ExpiresAt: epoch.Add(24 * hour)}}
	readings := map[string]quota.Reading{"a": spent}

	if got := RecommendReset(epoch, readings, offers, policy()); got == nil || got.Reason != ResetForExhaustion {
		t.Fatalf("got %+v, want exhaustion", got)
	}

	strict := policy()
	strict.Required = append(strict.Required, "model")
	if got := RecommendReset(epoch, readings, offers, strict); got != nil {
		t.Fatalf("a reading missing a required window gave %+v", got)
	}

	// Protecting most of the burst window leaves it refusing after the
	// offer clears only the budget window.
	protected := policy()
	protected.Reserved = map[string]float64{"burst": 0.85}
	offers[0].Windows = []string{"budget"}
	if got := RecommendReset(epoch, readings, offers, protected); got != nil {
		t.Fatalf("a reset that leaves protected capacity refusing gave %+v", got)
	}
	protected.UseReserved = true
	if got := RecommendReset(epoch, readings, offers, protected); got == nil {
		t.Fatal("a reset that reopens the account under UseReserved gave none")
	}
}

func TestResetNoOffersOrReadings(t *testing.T) {
	r := map[string]quota.Reading{"a": {Account: "a", Windows: []quota.Window{
		window("burst", 0.1, 3*hour), window("budget", 1, 60*hour),
	}}}
	if got := RecommendReset(epoch, r, nil, policy()); got != nil {
		t.Fatalf("no offers gave %+v", got)
	}
	offers := []ResetOffer{{ID: "reset", Account: "a", ExpiresAt: epoch.Add(hour)}}
	if got := RecommendReset(epoch, nil, offers, policy()); got != nil {
		t.Fatalf("no readings gave %+v", got)
	}
}

func TestResetOfferClears(t *testing.T) {
	all := ResetOffer{}
	some := ResetOffer{Windows: []string{"budget"}}
	switch {
	case !all.Clears("burst"), !all.Clears("anything"):
		t.Fatal("an offer without windows must clear every window")
	case !some.Clears("budget"):
		t.Fatal("an offer must clear the windows it names")
	case some.Clears("burst"):
		t.Fatal("an offer must not clear a window it does not name")
	}
}

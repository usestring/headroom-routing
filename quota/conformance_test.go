package quota_test

import (
	"cmp"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/usestring/headroom-routing/quota"
)

// The conformance fixtures are the canonical statement of the policy every
// implementation must follow. See ../conformance/README.md. This runner
// checks quota.Assess against them as implementation "quota".

type caseWindow struct {
	UsedPercent *float64 `json:"usedPercent"`
	ResetsAt    string   `json:"resetsAt"`
}

type caseAccount struct {
	ID         string                `json:"id"`
	ObservedAt string                `json:"observedAt"`
	ExpiresAt  string                `json:"expiresAt"`
	Windows    map[string]caseWindow `json:"windows"`
}

type wantAccount struct {
	Usable *bool  `json:"usable"`
	Reason string `json:"reason"`
}

type conformanceCase struct {
	Name     string        `json:"name"`
	Now      string        `json:"now"`
	Accounts []caseAccount `json:"accounts"`
	Want     struct {
		Accounts map[string]wantAccount `json:"accounts"`
		Rank     *[]string              `json:"rank"`
	} `json:"want"`
}

type divergence struct {
	Case  string `json:"case"`
	Impl  string `json:"impl"`
	Field string `json:"field"`
	Why   string `json:"why"`
}

// The fixtures name their windows; the README gives each name its kind and
// length. Every window other than the burst window is a weekly budget.
const burstWindow = "five_hour"

var fixturePolicy = func() quota.Policy {
	p := quota.DefaultPolicy()
	p.Required = []string{burstWindow, "seven_day"}
	return p
}()

func readJSON[T any](t *testing.T, path string) T {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var out T
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	return out
}

func mustTime(t *testing.T, value, what string) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339, value)
	if err != nil {
		t.Fatalf("%s %q: %v", what, value, err)
	}
	return at
}

func readingOf(t *testing.T, a caseAccount, now time.Time) quota.Reading {
	t.Helper()
	r := quota.Reading{Account: a.ID}
	observed := now
	if a.ObservedAt != "" {
		observed = mustTime(t, a.ObservedAt, "observedAt")
	}
	if a.ExpiresAt != "" {
		r.ExpiresAt = mustTime(t, a.ExpiresAt, "expiresAt")
	}
	names := make([]string, 0, len(a.Windows))
	for name := range a.Windows {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		fw := a.Windows[name]
		w := quota.Window{Name: name, Kind: quota.Budget, Length: 7 * 24 * time.Hour,
			Used: math.NaN(), ObservedAt: observed, BurnPerHour: math.NaN()}
		if name == burstWindow {
			w.Kind, w.Length = quota.Burst, 5*time.Hour
		}
		if fw.UsedPercent != nil {
			w.Used = *fw.UsedPercent / 100
		}
		if fw.ResetsAt != "" {
			w.ResetsAt = mustTime(t, fw.ResetsAt, name+".resetsAt")
		}
		r.Windows = append(r.Windows, w)
	}
	return r
}

// canonicalReason maps the package's reasons onto the fixture vocabulary.
func canonicalReason(r quota.Reason) string {
	switch r {
	case quota.ReasonOK, quota.ReasonUnread, quota.ReasonStale, quota.ReasonLimit, quota.ReasonExpired:
		return string(r)
	case quota.ReasonReserve, quota.ReasonReservedCapacity:
		return "reserve"
	}
	return "error"
}

// rank is the order the fixtures specify: usable accounts by the budget
// headroom left per squared hour to its loss, the hours floored at a
// quarter, then by account. It reads only what a Standing carries.
func rank(standings []quota.Standing, now time.Time) []string {
	urgency := func(s quota.Standing) float64 {
		hours := max(s.ResetsAt.Sub(now).Hours(), 0.25)
		return s.Expiring / (hours * hours)
	}
	usable := slices.DeleteFunc(slices.Clone(standings), func(s quota.Standing) bool { return !s.Usable })
	slices.SortFunc(usable, func(a, b quota.Standing) int {
		return cmp.Or(cmp.Compare(urgency(b), urgency(a)), cmp.Compare(a.Account, b.Account))
	})
	ids := make([]string, len(usable))
	for i, s := range usable {
		ids[i] = s.Account
	}
	return ids
}

func TestConformance(t *testing.T) {
	dir := filepath.Join("..", "conformance")
	cases := readJSON[[]conformanceCase](t, filepath.Join(dir, "cases.json"))
	known := readJSON[[]divergence](t, filepath.Join(dir, "known-divergences.json"))
	if len(cases) == 0 {
		t.Fatal("no conformance cases")
	}
	xfail := map[string]string{}
	for _, d := range known {
		if d.Impl == "quota" {
			xfail[d.Case+"/"+d.Field] = d.Why
		}
	}

	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			now := mustTime(t, tc.Now, "now")
			standings := make([]quota.Standing, len(tc.Accounts))
			byID := make(map[string]quota.Standing, len(tc.Accounts))
			for i, a := range tc.Accounts {
				standings[i] = quota.Assess(readingOf(t, a, now), now, fixturePolicy)
				byID[a.ID] = standings[i]
			}

			type failure struct{ field, got, want string }
			var failures []failure
			for id, want := range tc.Want.Accounts {
				got, ok := byID[id]
				if !ok {
					t.Fatalf("fixture expects account %q it does not define", id)
				}
				if want.Usable != nil && got.Usable != *want.Usable {
					failures = append(failures, failure{id + ".usable", boolText(got.Usable), boolText(*want.Usable)})
				}
				if want.Reason != "" && canonicalReason(got.Reason) != want.Reason {
					failures = append(failures, failure{id + ".reason", canonicalReason(got.Reason), want.Reason})
				}
			}
			if tc.Want.Rank != nil {
				if got := rank(standings, now); !slices.Equal(got, *tc.Want.Rank) {
					failures = append(failures, failure{"rank", "[" + strings.Join(got, " ") + "]", "[" + strings.Join(*tc.Want.Rank, " ") + "]"})
				}
			}

			seen := map[string]bool{}
			for _, f := range failures {
				key := tc.Name + "/" + f.field
				if why, expected := xfail[key]; expected {
					seen[key] = true
					t.Logf("known divergence %s: got %s, fixture says %s (%s)", f.field, f.got, f.want, why)
					continue
				}
				t.Errorf("%s: got %s, fixture says %s", f.field, f.got, f.want)
			}
			for key, why := range xfail {
				if field, ok := strings.CutPrefix(key, tc.Name+"/"); ok && !seen[key] {
					t.Errorf("%s no longer diverges: remove the known-divergence entry (%s)", field, why)
				}
			}
		})
	}
}

func boolText(v bool) string {
	if v {
		return "true"
	}
	return "false"
}

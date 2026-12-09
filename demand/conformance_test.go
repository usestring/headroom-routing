package demand_test

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/usestring/headroom-routing/demand"
	"github.com/usestring/headroom-routing/quota"
)

// The conformance fixtures pin the order usable accounts are chosen in. This
// runner assesses each fixture account with quota.Assess, as the quota runner
// does, and checks demand.Rank against want.rank. See ../conformance/README.md.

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

type conformanceCase struct {
	Name     string        `json:"name"`
	Now      string        `json:"now"`
	Accounts []caseAccount `json:"accounts"`
	Want     struct {
		Rank *[]string `json:"rank"`
	} `json:"want"`
}

type divergence struct {
	Case  string `json:"case"`
	Impl  string `json:"impl"`
	Field string `json:"field"`
}

const burstWindow = "five_hour"

func TestConformanceRank(t *testing.T) {
	dir := filepath.Join("..", "conformance")
	var cases []conformanceCase
	readJSON(t, filepath.Join(dir, "cases.json"), &cases)
	var known []divergence
	readJSON(t, filepath.Join(dir, "known-divergences.json"), &known)
	policy := quota.DefaultPolicy()
	policy.Required = []string{burstWindow, "seven_day"}

	ranked := 0
	for _, tc := range cases {
		if tc.Want.Rank == nil || slices.ContainsFunc(known, func(d divergence) bool {
			return d.Case == tc.Name && d.Field == "rank" && (d.Impl == "quota" || d.Impl == "demand")
		}) {
			continue
		}
		ranked++
		t.Run(tc.Name, func(t *testing.T) {
			now := mustTime(t, tc.Now)
			standings := make([]quota.Standing, len(tc.Accounts))
			for i, a := range tc.Accounts {
				standings[i] = quota.Assess(readingOf(t, a, now), now, policy)
			}
			if got := demand.Rank(standings, now); !slices.Equal(got, *tc.Want.Rank) {
				t.Errorf("rank %v, fixture says %v", got, *tc.Want.Rank)
			}
		})
	}
	if ranked == 0 {
		t.Fatal("no conformance case pins a rank")
	}
}

func readJSON(t *testing.T, path string, out any) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
}

func mustTime(t *testing.T, value string) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339, value)
	if err != nil {
		t.Fatalf("time %q: %v", value, err)
	}
	return at
}

// readingOf gives each fixture window the kind and length the README assigns:
// five_hour is a five-hour burst window, every other window a weekly budget.
func readingOf(t *testing.T, a caseAccount, now time.Time) quota.Reading {
	t.Helper()
	r := quota.Reading{Account: a.ID}
	observed := now
	if a.ObservedAt != "" {
		observed = mustTime(t, a.ObservedAt)
	}
	if a.ExpiresAt != "" {
		r.ExpiresAt = mustTime(t, a.ExpiresAt)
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
			w.ResetsAt = mustTime(t, fw.ResetsAt)
		}
		r.Windows = append(r.Windows, w)
	}
	return r
}

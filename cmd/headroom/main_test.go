package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/usestring/headroom-routing/demand"
	"github.com/usestring/headroom-routing/quota"
)

var now = time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)

func at(hours float64) time.Time { return now.Add(time.Duration(hours * float64(time.Hour))) }

func pct(v float64) *float64 { return &v }

// weekly is a budget window 20% used that resets in 84 hours, changed by
// edit.
func weekly(edit func(*window)) window {
	w := window{Name: "weekly", Kind: kind(quota.Budget), UsedPercent: pct(20), DurationHours: 168,
		ObservedAt: now, ResetsAt: at(84)}
	if edit != nil {
		edit(&w)
	}
	return w
}

type result struct {
	code           int
	stdout, stderr string
}

func runWith(t *testing.T, in any, args ...string) result {
	t.Helper()
	raw, ok := in.(string)
	if !ok {
		b, err := json.Marshal(in)
		if err != nil {
			t.Fatal(err)
		}
		raw = string(b)
	}
	var stdout, stderr bytes.Buffer
	code := run(args, strings.NewReader(raw), &stdout, &stderr, now)
	return result{code, stdout.String(), stderr.String()}
}

func selectedID(t *testing.T, r result) string {
	t.Helper()
	var s standing
	if err := json.Unmarshal([]byte(r.stdout), &s); err != nil {
		t.Fatalf("exit %d, stdout %q: %v", r.code, r.stdout, err)
	}
	return s.ID
}

func TestReportAndExitStatuses(t *testing.T) {
	one := input{Accounts: []account{{ID: "local", Provider: "p", Windows: []window{weekly(nil)}}}}
	r := runWith(t, one, "quota")
	var rep report
	if err := json.Unmarshal([]byte(r.stdout), &rep); r.code != 0 || err != nil {
		t.Fatalf("report: exit %d, %v", r.code, err)
	}
	got := rep.Accounts[0]
	if !got.Usable || got.Reason != quota.ReasonOK || *got.MarginPercent != 70 || *got.Windows[0].ProjectedUnusedPercent != 60 {
		t.Fatalf("report %+v; want usable ok, 70%% margin, 60%% projected unused", got)
	}
	if r := runWith(t, one, "quota", "--select"); r.code != 0 || selectedID(t, r) != "local" {
		t.Fatalf("select: exit %d, %q", r.code, r.stdout)
	}
	if r := runWith(t, one, "--select", "quota"); r.code != 0 || selectedID(t, r) != "local" {
		t.Fatalf("flags before the command: exit %d, %q", r.code, r.stdout)
	}
	if r := runWith(t, one, "quota", "--select", "--provider", "other"); r.code != exitNoCapacity || r.stdout != "" {
		t.Fatalf("filtered out: exit %d, %q", r.code, r.stdout)
	}

	low := input{Accounts: []account{{ID: "low", Windows: []window{weekly(func(w *window) { w.UsedPercent = pct(95) })}}}}
	if r := runWith(t, low, "quota", "--select"); r.code != exitNoCapacity || r.stderr != "no account has usable headroom\n" {
		t.Fatalf("inside the reserve: exit %d, %q", r.code, r.stderr)
	}
	if r := runWith(t, low, "quota", "--select", "--strict-reserve", "false"); r.code != 0 || selectedID(t, r) != "low" {
		t.Fatalf("non-strict reserve: exit %d", r.code)
	}

	for name, args := range map[string][]string{
		"bad reserve":        {"quota", "--reserve", "lots"},
		"reserve over 100":   {"quota", "--reserve", "101"},
		"bad strict reserve": {"quota", "--strict-reserve", "maybe"},
		"negative max age":   {"quota", "--max-age-seconds", "-1"},
		"bad now":            {"quota", "--now", "yesterday"},
		"unknown option":     {"quota", "--fast"},
		"unknown command":    {"forecast"},
		"two commands":       {"quota", "quota"},
		"unknown account":    {"quota", "--account", "missing"},
	} {
		if r := runWith(t, low, args...); r.code != exitError || !strings.HasPrefix(r.stderr, "headroom: ") {
			t.Errorf("%s: exit %d, stderr %q", name, r.code, r.stderr)
		}
	}
	if r := runWith(t, low); r.code != exitUsage || !strings.HasPrefix(r.stderr, "Usage:") {
		t.Errorf("no command: exit %d", r.code)
	}
	if r := runWith(t, low, "--help"); r.code != 0 || !strings.HasPrefix(r.stdout, "Usage:") {
		t.Errorf("help: exit %d", r.code)
	}
}

func TestInputIsCheckedNotGuessed(t *testing.T) {
	for name, raw := range map[string]string{
		"not json":          "not json",
		"two documents":     `{"accounts":[]} {}`,
		"unknown field":     `{"accounts":[{"id":"a","status":"unavailable","windows":[]}]}`,
		"unknown kind":      `{"accounts":[{"id":"a","windows":[{"name":"w","kind":"hourly","usedPercent":1}]}]}`,
		"negative use":      `{"accounts":[{"id":"a","windows":[{"name":"w","usedPercent":-1}]}]}`,
		"duplicate id":      `{"accounts":[{"id":"a","windows":[]},{"id":"a","windows":[]}]}`,
		"empty id":          `{"accounts":[{"id":"","windows":[]}]}`,
		"unnamed window":    `{"accounts":[{"id":"a","windows":[{"usedPercent":1}]}]}`,
		"negative length":   `{"accounts":[{"id":"a","windows":[{"name":"w","durationHours":-5}]}]}`,
		"negative burn":     `{"accounts":[{"id":"a","windows":[{"name":"w","burnPercentPerHour":-1}]}]}`,
		"time with no zone": `{"accounts":[{"id":"a","windows":[{"name":"w","resetsAt":"2026-11-01T12:00:00"}]}]}`,
	} {
		if r := runWith(t, raw, "quota"); r.code != exitError {
			t.Errorf("%s: exit %d; want an error", name, r.code)
		}
	}
}

func TestAccountFilterAndRequiredWindows(t *testing.T) {
	in := input{Accounts: []account{
		{ID: "a", Windows: []window{weekly(nil)}},
		{ID: "b", Windows: []window{weekly(nil)}},
	}}
	var rep report
	r := runWith(t, in, "quota", "--account", "b", "--account", "b", "--require", "five_hour")
	if err := json.Unmarshal([]byte(r.stdout), &rep); err != nil {
		t.Fatal(err)
	}
	if len(rep.Accounts) != 1 || rep.Accounts[0].ID != "b" || rep.Accounts[0].Reason != quota.ReasonUnread {
		t.Fatalf("got %+v; want only b, unread for lack of five_hour", rep.Accounts)
	}
}

// TestSelectOrder ports the reference's ranking case: quota that resets
// sooner first, the reserve tier after it and deprioritized providers last.
// Inside the reserve tier quota that resets sooner still wins.
func TestSelectOrder(t *testing.T) {
	notStarted := window{Name: "five_hour", Kind: kind(quota.Burst), UsedPercent: pct(0), DurationHours: 5, ObservedAt: now}
	soon := account{ID: "soon", Provider: "p", Windows: []window{weekly(func(w *window) { w.UsedPercent, w.ResetsAt = pct(60), at(12) })}}
	later := account{ID: "later", Provider: "q", Windows: []window{weekly(func(w *window) { w.UsedPercent, w.ResetsAt = pct(10), at(72) }), notStarted}}
	low := account{ID: "low", Provider: "p", Windows: []window{weekly(func(w *window) { w.UsedPercent, w.ResetsAt = pct(95), at(1) })}}
	fallback := account{ID: "fallback", Provider: "r", Windows: []window{weekly(func(w *window) { w.UsedPercent, w.ResetsAt = pct(0), at(1) })}}
	rep, err := assess(input{Accounts: []account{soon, later, low, fallback}}, nil, nonStrict(), now)
	if err != nil {
		t.Fatal(err)
	}
	if got := ids(order(rep.Accounts, nil, "", []string{"r"}, now)); !slices.Equal(got, []string{"soon", "later", "low", "fallback"}) {
		t.Fatalf("order %v", got)
	}
	if got := ids(order(rep.Accounts, nil, "", nil, now)); got[0] != "fallback" {
		t.Fatalf("without deprioritizing, the account about to lose the most comes first; got %v", got)
	}

	lowLater := later
	lowLater.ID = "low-later"
	lowLater.Windows = []window{weekly(func(w *window) { w.UsedPercent, w.ResetsAt = pct(92), at(72) }), notStarted}
	rep, err = assess(input{Accounts: []account{lowLater, low}}, nil, nonStrict(), now)
	if err != nil {
		t.Fatal(err)
	}
	if got := ids(order(rep.Accounts, nil, "", nil, now)); !slices.Equal(got, []string{"low", "low-later"}) {
		t.Fatalf("reserve tier order %v; want the sooner reset first", got)
	}

	// Equal urgency: preferred wins before the account id.
	twin := func(id, provider string) account {
		return account{ID: id, Provider: provider, Windows: []window{weekly(nil)}}
	}
	rep, err = assess(input{Accounts: []account{twin("a", "p"), twin("b", "q")}}, nil, quota.DefaultPolicy(), now)
	if err != nil {
		t.Fatal(err)
	}
	if got := ids(order(rep.Accounts, nil, "q", nil, now)); !slices.Equal(got, []string{"b", "a"}) {
		t.Fatalf("preferred tie-break %v", got)
	}
}

func nonStrict() quota.Policy {
	p := quota.DefaultPolicy()
	p.Strict = false
	return p
}

func ids(s []standing) []string {
	out := make([]string, len(s))
	for i, a := range s {
		out[i] = a.ID
	}
	return out
}

// TestConformanceFixtures runs the shared fixtures through the command: its
// decisions match the canonical ones and, with no ordering options, it
// takes accounts in the order demand.Rank gives and the fixtures pin.
func TestConformanceFixtures(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "conformance", "cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name     string
		Now      time.Time
		Accounts []struct {
			ID         string
			ObservedAt time.Time
			ExpiresAt  time.Time
			Windows    map[string]struct {
				UsedPercent *float64
				ResetsAt    time.Time
			}
		}
		Want struct {
			Accounts map[string]struct {
				Usable *bool
				Reason string
			}
			Rank *[]string
		}
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			var in input
			for _, a := range c.Accounts {
				observed := a.ObservedAt
				if observed.IsZero() {
					observed = c.Now
				}
				acct := account{ID: a.ID, ExpiresAt: a.ExpiresAt}
				for name, w := range a.Windows {
					cw := window{Name: name, Kind: kind(quota.Budget), DurationHours: 168, UsedPercent: w.UsedPercent,
						ObservedAt: observed, ResetsAt: w.ResetsAt}
					if name == "five_hour" {
						cw.Kind, cw.DurationHours = kind(quota.Burst), 5
					}
					acct.Windows = append(acct.Windows, cw)
				}
				in.Accounts = append(in.Accounts, acct)
			}
			p := quota.DefaultPolicy()
			p.Required = []string{"five_hour", "seven_day"}
			rep, err := assess(in, nil, p, c.Now)
			if err != nil {
				t.Fatal(err)
			}
			byID := map[string]standing{}
			for _, s := range rep.Accounts {
				byID[s.ID] = s
			}
			for id, want := range c.Want.Accounts {
				got := byID[id]
				if want.Usable != nil && got.Usable != *want.Usable {
					t.Errorf("%s usable %v; want %v", id, got.Usable, *want.Usable)
				}
				reason := string(got.Reason)
				if got.Reason == quota.ReasonReservedCapacity {
					reason = "reserve"
				}
				if want.Reason != "" && reason != want.Reason {
					t.Errorf("%s reason %s; want %s", id, reason, want.Reason)
				}
			}
			got := ids(order(rep.Accounts, nil, "", nil, c.Now))
			if c.Want.Rank != nil && !slices.Equal(got, *c.Want.Rank) {
				t.Errorf("order %v; want %v", got, *c.Want.Rank)
			}
			var standings []quota.Standing
			for _, a := range in.Accounts {
				r, err := a.reading()
				if err != nil {
					t.Fatal(err)
				}
				standings = append(standings, quota.Assess(r, c.Now, p))
			}
			if want := demand.Rank(standings, c.Now); !slices.Equal(got, want) && !(len(got) == 0 && len(want) == 0) {
				t.Errorf("order %v; demand.Rank gives %v", got, want)
			}

			// The command takes the first of that order, or exits 75.
			raw, _ := json.Marshal(in)
			args := []string{"quota", "--select", "--now", c.Now.Format(time.RFC3339), "--require", "five_hour", "--require", "seven_day"}
			r := runWith(t, string(raw), args...)
			switch {
			case len(got) == 0 && r.code != exitNoCapacity:
				t.Errorf("select with nothing usable: exit %d", r.code)
			case len(got) > 0 && (r.code != 0 || selectedID(t, r) != got[0]):
				t.Errorf("select: exit %d, %q; want %s", r.code, r.stdout, got[0])
			}
		})
	}
}

package headroom_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/usestring/headroom-routing/headroom"
)

// The conformance fixtures are the canonical statement of the policy both
// implementations must follow. See ../conformance/README.md.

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
	Why      string        `json:"why"`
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

// failure is one assertion the implementation does not meet. Field is
// "<account>.usable", "<account>.reason" or "rank".
type failure struct {
	field string
	got   string
	want  string
}

func conformanceDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join("..", "conformance")
	if _, err := os.Stat(filepath.Join(dir, "cases.json")); err != nil {
		t.Fatalf("conformance fixtures not found: %v", err)
	}
	return dir
}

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

// canonicalReason maps the package's reasons onto the fixture vocabulary.
func canonicalReason(reason string) string {
	switch reason {
	case "":
		return "ok"
	case "unread", "stale", "limit", "expired":
		return reason
	case "reserve", "reserved_capacity":
		return "reserve"
	default:
		return "error"
	}
}

func usageOf(t *testing.T, account caseAccount, now time.Time) headroom.Usage {
	t.Helper()
	usage := headroom.Usage{
		ObservedAt: now,
		Windows:    make(map[string]headroom.Window, len(account.Windows)),
	}
	if account.ObservedAt != "" {
		usage.ObservedAt = mustTime(t, account.ObservedAt, "observedAt")
	}
	if account.ExpiresAt != "" {
		usage.ExpiresAt = mustTime(t, account.ExpiresAt, "expiresAt")
	}
	for name, window := range account.Windows {
		parsed := headroom.Window{Utilization: window.UsedPercent}
		if window.ResetsAt != "" {
			parsed.ResetsAt = mustTime(t, window.ResetsAt, name+".resetsAt")
		}
		usage.Windows[name] = parsed
	}
	return usage
}

func TestConformance(t *testing.T) {
	dir := conformanceDir(t)
	cases := readJSON[[]conformanceCase](t, filepath.Join(dir, "cases.json"))
	known := readJSON[[]divergence](t, filepath.Join(dir, "known-divergences.json"))

	xfail := map[string]string{}
	for _, entry := range known {
		if entry.Impl == "go" {
			xfail[entry.Case+"/"+entry.Field] = entry.Why
		}
	}

	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			now := mustTime(t, tc.Now, "now")
			standings := make(map[string]headroom.Standing, len(tc.Accounts))
			for _, account := range tc.Accounts {
				standings[account.ID] = headroom.Assess(usageOf(t, account, now), now)
			}

			var failures []failure
			for id, want := range tc.Want.Accounts {
				got := standings[id]
				if want.Usable != nil && got.Usable != *want.Usable {
					failures = append(failures, failure{id + ".usable", boolText(got.Usable), boolText(*want.Usable)})
				}
				if want.Reason != "" && canonicalReason(got.Reason) != want.Reason {
					failures = append(failures, failure{id + ".reason", canonicalReason(got.Reason), want.Reason})
				}
			}
			if tc.Want.Rank != nil {
				got := rank(standings)
				if !slices.Equal(got, *tc.Want.Rank) {
					failures = append(failures, failure{"rank", join(got), join(*tc.Want.Rank)})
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
				if len(key) <= len(tc.Name) || key[:len(tc.Name)+1] != tc.Name+"/" || seen[key] {
					continue
				}
				t.Errorf("%s no longer diverges: remove the known-divergence entry (%s)", key[len(tc.Name)+1:], why)
			}
		})
	}
}

// rank is the order the fixtures assert: the accounts a launch may use, by
// score, the id breaking a tie.
func rank(standings map[string]headroom.Standing) []string {
	ids := make([]string, 0, len(standings))
	for id := range standings {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	slices.SortStableFunc(ids, func(a, b string) int {
		sa, sb := standings[a], standings[b]
		switch {
		case sa.Usable != sb.Usable:
			if sa.Usable {
				return -1
			}
			return 1
		case sa.Score > sb.Score:
			return -1
		case sa.Score < sb.Score:
			return 1
		}
		return 0
	})
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if standings[id].Usable {
			out = append(out, id)
		}
	}
	return out
}

func boolText(value bool) string {
	if value {
		return "true"
	}
	return "false"
}

func join(values []string) string {
	if len(values) == 0 {
		return "[]"
	}
	out := "["
	for i, value := range values {
		if i > 0 {
			out += " "
		}
		out += value
	}
	return out + "]"
}

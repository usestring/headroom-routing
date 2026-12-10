package credit

import (
	"slices"
	"testing"
	"time"
)

func TestOverflowOrder(t *testing.T) {
	now := at("2026-11-10T12:00:00Z")
	const fresh = 10 * time.Minute
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	for _, c := range []struct {
		name  string
		cands []Overflow
		bound string
		want  []string
	}{
		{"none", nil, "", nil},
		{"known available before not known, each by name",
			[]Overflow{{Account: "d"}, {Account: "c", Known: true, Available: true, At: ago(time.Hour)},
				{Account: "b"}, {Account: "a", Known: true, Available: true, At: ago(time.Minute)}},
			"", []string{"a", "c", "b", "d"}},
		{"known available however old",
			[]Overflow{{Account: "b"}, {Account: "a", Known: true, Available: true, At: ago(30 * 24 * time.Hour)}},
			"", []string{"a", "b"}},
		{"known spent recently is left out",
			[]Overflow{{Account: "a", Known: true, At: ago(fresh - time.Nanosecond)}, {Account: "b"}},
			"", []string{"b"}},
		{"known spent at the freshness bound is not known",
			[]Overflow{{Account: "a", Known: true, At: ago(fresh)}, {Account: "b", Known: true, Available: true}},
			"", []string{"b", "a"}},
		{"known spent with no time is not known",
			[]Overflow{{Account: "b"}, {Account: "a", Known: true}},
			"", []string{"a", "b"}},
		{"availability without Known is not known",
			[]Overflow{{Account: "b"}, {Account: "a", Available: true}, {Account: "c", Known: true, Available: true}},
			"", []string{"c", "a", "b"}},
		{"bound first",
			[]Overflow{{Account: "a", Known: true, Available: true}, {Account: "b", Known: true, Available: true}, {Account: "c"}},
			"c", []string{"c", "a", "b"}},
		{"bound already first",
			[]Overflow{{Account: "a", Known: true, Available: true}, {Account: "b"}},
			"a", []string{"a", "b"}},
		{"bound left out stays out",
			[]Overflow{{Account: "a", Known: true, At: ago(time.Minute)}, {Account: "b"}},
			"a", []string{"b"}},
		{"bound not a candidate",
			[]Overflow{{Account: "b"}, {Account: "a"}},
			"z", []string{"a", "b"}},
	} {
		if got := OverflowOrder(c.cands, c.bound, fresh, now); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

package price

import (
	"math"
	"strings"
	"testing"
)

// Synthetic rates: round numbers that make each adjustment visible.
var plain = Rate{Input: 2, Output: 10, CacheRead: 0.2, WriteShort: 2.5, WriteLong: 4}

func near(a, b float64) bool { return math.Abs(a-b) <= 1e-12*math.Max(1, math.Abs(b)) }

func TestPricesBase(t *testing.T) {
	got := plain.Prices(Usage{Uncached: 10}, Terms{})
	want := Prices{Input: 2, Output: 10, CacheRead: 0.2, WriteShort: 2.5, WriteLong: 4}
	if got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestPricesLong(t *testing.T) {
	r := plain
	r.LongThreshold = 1000
	r.LongInput, r.LongOutput = 4, 15
	// The prompt counts every input bucket; output does not.
	short := Usage{Uncached: 400, CacheRead: 300, WriteShort: 200, WriteLong: 100, Output: 5000}
	if got := r.Prices(short, Terms{}); got.Input != 2 || got.Output != 10 {
		t.Fatalf("at the threshold: got %+v, want base rates", got)
	}
	long := short
	long.Uncached++
	got := r.Prices(long, Terms{})
	// Unset long cache rates fall back to their base rates.
	want := Prices{Input: 4, Output: 15, CacheRead: 0.2, WriteShort: 2.5, WriteLong: 4}
	if got != want {
		t.Fatalf("past the threshold: got %+v, want %+v", got, want)
	}
	// A long rate below its base never lowers the price.
	r.LongOutput = 1
	if got := r.Prices(long, Terms{}); got.Output != 10 {
		t.Fatalf("long output below base: got %v, want 10", got.Output)
	}
	// A zero threshold turns the long rates off.
	r.LongThreshold = 0
	if got := r.Prices(long, Terms{}); got.Input != 2 {
		t.Fatalf("threshold 0: got %v, want 2", got.Input)
	}
}

func TestPricesPriority(t *testing.T) {
	terms := Terms{PriorityMultiple: 3}
	u := Usage{Priority: true}
	got := plain.Prices(u, terms)
	want := Prices{Input: 6, Output: 30, CacheRead: 0.6, WriteShort: 7.5, WriteLong: 12}
	if !pricesNear(got, want) {
		t.Fatalf("multiple: got %+v, want %+v", got, want)
	}

	r := plain
	r.PriorityInput, r.PriorityOutput = 5, 20
	got = r.Prices(u, terms)
	want = Prices{Input: 5, Output: 20, CacheRead: 0.5, WriteShort: 6.25, WriteLong: 10}
	if !pricesNear(got, want) {
		t.Fatalf("set rates: got %+v, want %+v", got, want)
	}

	// Priority never costs less than normal serving.
	r.PriorityInput, r.PriorityOutput = 1, 1
	if got := r.Prices(u, terms); got != plain.Prices(Usage{}, terms) {
		t.Fatalf("priority below base: got %+v", got)
	}
	// With no multiple, an unset priority rate is the base rate.
	if got := plain.Prices(u, Terms{}); got != plain.Prices(Usage{}, Terms{}) {
		t.Fatalf("no multiple: got %+v", got)
	}
}

func TestPricesPriorityLong(t *testing.T) {
	r := plain
	r.LongThreshold = 100
	r.LongInput, r.LongOutput = 4, 15
	got := r.Prices(Usage{Uncached: 101, Priority: true}, Terms{PriorityMultiple: 2})
	// Priority input 4 scaled by long/base 2; output 20 scaled by 1.5.
	want := Prices{Input: 8, Output: 30, CacheRead: 0.4, WriteShort: 5, WriteLong: 8}
	if !pricesNear(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestPricesRegional(t *testing.T) {
	terms := Terms{RegionalMultiple: 1.5}
	got := plain.Prices(Usage{Regional: true}, terms)
	want := Prices{Input: 3, Output: 15, CacheRead: 0.3, WriteShort: 3.75, WriteLong: 6}
	if !pricesNear(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	if got := plain.Prices(Usage{Regional: true}, Terms{}); got != plain.Prices(Usage{}, Terms{}) {
		t.Fatalf("no multiple changed the price: %+v", got)
	}
}

func TestCost(t *testing.T) {
	terms := Terms{PerCall: 0.5}
	u := Usage{Uncached: 1_000_000, CacheRead: 2_000_000, WriteShort: 1_000_000, WriteLong: 500_000, Output: 100_000, Calls: 3}
	got := Cost(plain.Prices(u, terms), u, terms)
	want := 2 + 0.4 + 2.5 + 2 + 1 + 1.5
	if !near(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	neg := Usage{Uncached: -5, Output: -1, Calls: -2}
	if got := Cost(plain.Prices(neg, terms), neg, terms); got != 0 {
		t.Fatalf("negative counts: got %v, want 0", got)
	}
}

func TestUsageEmpty(t *testing.T) {
	if !(Usage{Priority: true, Uncached: -1}).Empty() {
		t.Fatal("flags alone made usage non-empty")
	}
	if (Usage{Calls: 1}).Empty() {
		t.Fatal("a call is usage")
	}
}

func TestLookup(t *testing.T) {
	small := Rate{Input: 1, Output: 5, CacheRead: 0.1, WriteShort: 1.25, WriteLong: 2}
	big := Rate{Input: 3, Output: 15, CacheRead: 0.3, WriteShort: 3.75, WriteLong: 6, PriorityInput: 9}
	table := NewTable(map[string]Rate{"model-a": small, "model-a-2": big}, Rate{}, Terms{}, strings.ToLower)
	for _, c := range []struct {
		model string
		want  Rate
		known bool
	}{
		{"model-a", small, true},
		{"MODEL-A", small, true},
		{"model-a-1", small, true},
		{"model-a-2", big, true},
		{"model-a-2-preview", big, true},
		{"model-ab", table.Unpriced(), false},
		{"model", table.Unpriced(), false},
	} {
		got, known := table.Lookup(c.model)
		if got != c.want || known != c.known {
			t.Errorf("Lookup(%q) = %+v, %v; want %+v, %v", c.model, got, known, c.want, c.known)
		}
	}
}

func TestUnpriced(t *testing.T) {
	floor := Rate{Input: 2, Output: 8, CacheRead: 0.5, WriteShort: 2.5, WriteLong: 4}
	rates := map[string]Rate{
		"a": {Input: 1, Output: 10, CacheRead: 0.1, WriteShort: 1, WriteLong: 1, LongThreshold: 50, LongInput: 7},
		"b": {Input: 3, Output: 1, CacheRead: 0.1, WriteShort: 5, WriteLong: 1, PriorityOutput: 40},
	}
	got := NewTable(rates, floor, Terms{PriorityMultiple: 2}, nil).Unpriced()
	want := Rate{Input: 3, Output: 10, CacheRead: 0.5, WriteShort: 5, WriteLong: 4,
		PriorityInput: 7, PriorityOutput: 40}
	if got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	// The multiple lifts a priority rate no entry sets that high.
	got = NewTable(rates, floor, Terms{PriorityMultiple: 3}, nil).Unpriced()
	if got.PriorityInput != 9 || got.PriorityOutput != 40 {
		t.Fatalf("multiple 3: got %+v", got)
	}
	// An empty table prices at the floor.
	if got := NewTable(nil, floor, Terms{}, nil).Unpriced(); got != floor {
		t.Fatalf("empty table: got %+v, want %+v", got, floor)
	}
}

func TestZeroTable(t *testing.T) {
	if r, known := (Table{}).Lookup("m"); known || r != (Rate{}) {
		t.Fatalf("zero Table: got %+v, %v", r, known)
	}
}

func TestTableCopiesRates(t *testing.T) {
	rates := map[string]Rate{"m": plain}
	table := NewTable(rates, Rate{}, Terms{}, nil)
	rates["m"] = Rate{}
	if got, _ := table.Lookup("m"); got != plain {
		t.Fatalf("a later edit to the caller's map changed the table: %+v", got)
	}
}

func pricesNear(a, b Prices) bool {
	return near(a.Input, b.Input) && near(a.Output, b.Output) && near(a.CacheRead, b.CacheRead) &&
		near(a.WriteShort, b.WriteShort) && near(a.WriteLong, b.WriteLong)
}

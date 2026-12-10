package price

import (
	"math"
	"strings"
)

// Table resolves a model id to its Rate. A Table is immutable once built and
// safe for concurrent use.
type Table struct {
	rates     map[string]Rate
	unpriced  Rate
	normalize func(string) string
}

// NewTable builds a Table over rates, keyed by normalized model id.
//
// normalize maps a model id as callers see it to the form rates is keyed by
// (case, a version suffix, decorations); nil uses ids as given. A model no
// entry matches is priced at Unpriced: floor raised to the highest rate in
// rates in every category, with its priority rates at least the highest
// priority or long rate the floor or any entry sets, and at least
// t.PriorityMultiple times its own base rates. Unpriced has no long
// threshold, since its priority rates already cover the long ones.
func NewTable(rates map[string]Rate, floor Rate, t Terms, normalize func(string) string) Table {
	table := make(map[string]Rate, len(rates))
	for k, v := range rates {
		table[k] = v
	}
	return Table{rates: table, unpriced: unpriced(table, floor, t), normalize: normalize}
}

func unpriced(table map[string]Rate, floor Rate, t Terms) Rate {
	u := Rate{Input: floor.Input, Output: floor.Output, CacheRead: floor.CacheRead,
		WriteShort: floor.WriteShort, WriteLong: floor.WriteLong}
	pin := math.Max(floor.PriorityInput, floor.LongInput)
	pout := math.Max(floor.PriorityOutput, floor.LongOutput)
	for _, r := range table {
		u.Input, u.Output = math.Max(u.Input, r.Input), math.Max(u.Output, r.Output)
		u.WriteShort, u.WriteLong = math.Max(u.WriteShort, r.WriteShort), math.Max(u.WriteLong, r.WriteLong)
		u.CacheRead = math.Max(u.CacheRead, r.CacheRead)
		// A long rate counts toward the priority floor: Unpriced has no
		// threshold, so its priority rates are what covers a long prompt.
		pin = math.Max(pin, math.Max(r.PriorityInput, r.LongInput))
		pout = math.Max(pout, math.Max(r.PriorityOutput, r.LongOutput))
	}
	u.PriorityInput = math.Max(pin, t.PriorityMultiple*u.Input)
	u.PriorityOutput = math.Max(pout, t.PriorityMultiple*u.Output)
	return u
}

// Lookup returns model's Rate: the entry for its normalized id, else the
// entry for the longest id that prefixes it at a "-" separator (a dated or
// suffixed variant), else Unpriced with known false.
func (t Table) Lookup(model string) (r Rate, known bool) {
	if k, ok := t.match(model); ok {
		return t.rates[k], true
	}
	return t.unpriced, false
}

// match returns the table id that prices model, if any.
func (t Table) match(model string) (id string, ok bool) {
	m := model
	if t.normalize != nil {
		m = t.normalize(model)
	}
	if _, ok := t.rates[m]; ok {
		return m, true
	}
	best := ""
	for k := range t.rates {
		if len(k) > len(best) && strings.HasPrefix(m, k+"-") {
			best = k
		}
	}
	return best, best != ""
}

// Unpriced is the Rate a model no entry matches is charged at.
func (t Table) Unpriced() Rate { return t.unpriced }

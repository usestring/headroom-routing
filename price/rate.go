package price

// Rate is what one million units of each kind of usage cost one model.
//
// The Long rates apply instead of the base ones when a request's prompt
// (uncached input, cache reads and cache writes together) exceeds
// LongThreshold units; a threshold of 0 turns them off, and a long rate left
// at 0 is its base rate. PriorityInput and PriorityOutput replace Input and
// Output for priority serving; one left at 0 is Terms.PriorityMultiple times
// its base rate.
type Rate struct {
	Input, Output, CacheRead float64
	// WriteShort and WriteLong are cache writes by lifetime class.
	WriteShort, WriteLong float64

	LongThreshold                 float64
	LongInput, LongOutput         float64
	LongRead                      float64
	LongWriteShort, LongWriteLong float64
	PriorityInput, PriorityOutput float64
}

// Usage is one response's units in mutually exclusive buckets, its priced
// calls (a server-side tool, for example) and the options that raise its
// price. A negative count is treated as zero.
type Usage struct {
	Uncached, CacheRead, WriteShort, WriteLong, Output int64
	Calls                                              int64
	Priority                                           bool
	Regional                                           bool
}

// Empty reports whether u has no units and no calls.
func (u Usage) Empty() bool {
	return u.Uncached <= 0 && u.CacheRead <= 0 && u.WriteShort <= 0 && u.WriteLong <= 0 && u.Output <= 0 && u.Calls <= 0
}

// Terms are the caller's adjustments on top of a Rate.
type Terms struct {
	// PriorityMultiple prices a priority rate a Rate leaves unset as this
	// multiple of its base rate. Priority serving never costs less than
	// normal serving, so 0 prices it as normal serving.
	PriorityMultiple float64
	// RegionalMultiple multiplies every category of a Usage with Regional
	// set. A value of 0 or less leaves the prices unchanged.
	RegionalMultiple float64
	// PerCall is the price of each of a Usage's Calls.
	PerCall float64
}

// Prices are the per-million-unit rates one response is charged at, every
// adjustment applied.
type Prices struct {
	Input, Output, CacheRead, WriteShort, WriteLong float64
}

// Prices returns r's rates for usage u: the long rates for a prompt past the
// threshold, the priority rates for priority serving and the regional
// multiple. A long prompt never costs less per unit than a short one, and
// priority serving never less than normal serving, even where a caller's
// base rates exceed the long or priority ones.
func (r Rate) Prices(u Usage, t Terms) Prices {
	r.fillLong()
	in, out, ws, wl, read := r.Input, r.Output, r.WriteShort, r.WriteLong, r.CacheRead
	long := r.LongThreshold > 0 && float64(u.Uncached+u.CacheRead+u.WriteShort+u.WriteLong) > r.LongThreshold
	if long {
		in, out = max(r.LongInput, in), max(r.LongOutput, out)
		ws, wl, read = max(r.LongWriteShort, ws), max(r.LongWriteLong, wl), max(r.LongRead, read)
	}
	if u.Priority {
		// The cache rates scale with input, and a long prompt raises the
		// priority rates as it raises the base ones.
		pin, pout := r.PriorityInput, r.PriorityOutput
		if pin <= 0 {
			pin = t.PriorityMultiple * r.Input
		}
		if pout <= 0 {
			pout = t.PriorityMultiple * r.Output
		}
		if long && r.Input > 0 {
			pin *= in / r.Input
		}
		if long && r.Output > 0 {
			pout *= out / r.Output
		}
		pin, pout = max(pin, in), max(pout, out)
		scale := 1.0
		if in > 0 {
			scale = pin / in
		}
		in, out, ws, wl, read = pin, pout, ws*scale, wl*scale, read*scale
	}
	p := Prices{Input: in, Output: out, CacheRead: read, WriteShort: ws, WriteLong: wl}
	if m := t.RegionalMultiple; u.Regional && m > 0 {
		p = Prices{Input: in * m, Output: out * m, CacheRead: read * m, WriteShort: ws * m, WriteLong: wl * m}
	}
	return p
}

// fillLong gives a rate with a threshold but no long rate for a category the
// category's own rate, so a long prompt is never free.
func (r *Rate) fillLong() {
	if r.LongThreshold <= 0 {
		return
	}
	for _, f := range [...]struct{ long, base *float64 }{
		{&r.LongInput, &r.Input},
		{&r.LongOutput, &r.Output},
		{&r.LongWriteShort, &r.WriteShort},
		{&r.LongWriteLong, &r.WriteLong},
		{&r.LongRead, &r.CacheRead},
	} {
		if *f.long <= 0 {
			*f.long = *f.base
		}
	}
}

// Cost is what usage u costs at prices p: each bucket's units at its rate per
// million, plus t.PerCall for each call.
func Cost(p Prices, u Usage, t Terms) float64 {
	const million = 1e6
	units := (float64(max(u.Uncached, 0))*p.Input + float64(max(u.CacheRead, 0))*p.CacheRead +
		float64(max(u.WriteShort, 0))*p.WriteShort + float64(max(u.WriteLong, 0))*p.WriteLong +
		float64(max(u.Output, 0))*p.Output) / million
	return units + float64(max(u.Calls, 0))*t.PerCall
}

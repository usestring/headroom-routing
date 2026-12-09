package credit

import (
	"cmp"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/usestring/headroom-routing/quota"
)

// WindowName is the name of the window Ledger.Window returns. A caller that
// already uses it for another window of the same account renames it.
const WindowName = "credit"

// Params tunes a Ledger. Zero fields take DefaultParams, except the priors,
// which are in the caller's credit unit: a negative or non-finite prior is 0.
type Params struct {
	// PriorReserve is the least a routed request holds until its charge
	// arrives. With 0, a key holds nothing for a request before its first
	// charge, so concurrent first requests can together pass the cap.
	PriorReserve float64
	// MarginShare is the share of the allowance kept unused at the cap, at
	// least one reservation.
	MarginShare float64
	// PriorPerRequest is the credits a request is taken to use before the
	// key's first charge, which sets the window's capacity in requests. With
	// 0 that capacity is unknown until the first charge.
	PriorPerRequest float64
	// ReserveTTL is how long a reservation holds credit with no charge.
	ReserveTTL time.Duration
	// LearnRate floors the weight of each charge in the learned credits per
	// request: the first 1/LearnRate charges are averaged, later ones decay
	// at this rate. It is above 0 and at most 1.
	LearnRate float64
}

// DefaultParams returns a Ledger's defaults. They are tuning constants, not
// measurements; the priors are the caller's and default to 0.
func DefaultParams() Params {
	return Params{MarginShare: 0.005, ReserveTTL: 15 * time.Minute, LearnRate: 0.05}
}

func (p Params) withDefaults() Params {
	d := DefaultParams()
	prior := func(x *float64) {
		if !(*x >= 0) || math.IsInf(*x, 0) {
			*x = 0
		}
	}
	prior(&p.PriorReserve)
	prior(&p.PriorPerRequest)
	if !(p.MarginShare > 0) || math.IsInf(p.MarginShare, 0) {
		p.MarginShare = d.MarginShare
	}
	if p.ReserveTTL <= 0 {
		p.ReserveTTL = d.ReserveTTL
	}
	if !(p.LearnRate > 0 && p.LearnRate <= 1) {
		p.LearnRate = d.LearnRate
	}
	return p
}

// reservation holds credit for one routed request until its charge arrives.
// holder and trace find it again at charge time, and flags go back to the
// caller's cost function, so a request's own options price its usage.
type reservation struct {
	at            time.Time
	amount        float64
	holder, trace string
	flags         uint32
}

// A key's use this period is what other processes have persisted (others,
// loaded at each SetAllowances, less this process's own stored rows) plus
// what this process has used (own). Each process persists only its own row,
// so concurrent processes add up instead of hiding each other.
type key struct {
	allowance  Allowance
	start, end time.Time
	others     float64 // credits other processes have persisted this period
	own        float64 // credits this process has used this period
	ownStored  float64 // the part of own last persisted
	reserved   []reservation
	maxReq     float64 // most credits one request has used
	avgReq     float64 // credits per request: the mean of the first ones, then an EWMA
	charged    int
}

func (k *key) used() float64 { return k.others + k.own }

func (k *key) reserve(p *Params) float64 { return math.Max(k.maxReq, p.PriorReserve) }

func (k *key) margin(p *Params) float64 {
	return math.Max(p.MarginShare*k.allowance.Amount, k.reserve(p))
}

// inFlight is the credit held by reservations younger than ReserveTTL, and
// drops the older ones.
func (k *key) inFlight(p *Params, now time.Time) float64 {
	live := k.reserved[:0]
	total := 0.0
	for _, r := range k.reserved {
		if now.Sub(r.at) < p.ReserveTTL {
			live = append(live, r)
			total += r.amount
		}
	}
	k.reserved = live
	return total
}

// roll moves k to the period containing now. Use resets only when the period
// it was counted in has ended: an allowance edit that moves the refresh date
// keeps it, and so does a clock that steps backwards.
func (k *key) roll(now time.Time) {
	start, end := k.allowance.Period(now)
	if start.Equal(k.start) && end.Equal(k.end) {
		return
	}
	if k.end.IsZero() || !now.Before(k.end) {
		k.own = 0
	} else {
		// Use carried into a new period is persisted again under its start,
		// as this process's own, so a restart after an edit that moved the
		// refresh date still finds it. Another process carrying it too can
		// only over-count.
		k.own += k.others
	}
	k.others, k.ownStored = 0, 0
	k.start, k.end = start, end
}

// take removes and returns the reservation of request trace by holder: the
// oldest with both matching, else the oldest by holder, else the oldest.
func (k *key) take(holder, trace string) (reservation, bool) {
	i := -1
	if trace != "" {
		i = slices.IndexFunc(k.reserved, func(r reservation) bool { return r.holder == holder && r.trace == trace })
	}
	if i < 0 {
		i = slices.IndexFunc(k.reserved, func(r reservation) bool { return r.holder == holder })
	}
	if i < 0 && len(k.reserved) > 0 {
		i = 0
	}
	if i < 0 {
		return reservation{}, false
	}
	r := k.reserved[i]
	k.reserved = slices.Delete(k.reserved, i, i+1)
	return r, true
}

// Ledger tracks the credit each key has used and holds this period. It is
// safe for concurrent use.
//
// A key is the caller's name for one prepaid allowance. A holder is the
// caller's name for what a request was routed as, such as a credential;
// TryReserve learns which key a holder spends, so Charge needs only the
// holder.
type Ledger struct {
	p       Params
	mu      sync.Mutex
	keys    map[string]*key
	holders map[string]string // holder -> key, learned at TryReserve
	// removed holds the unpersisted use of keys that lost their allowance,
	// so a key added back resumes from it.
	removed []UsageRow
}

// NewLedger returns an empty Ledger.
func NewLedger(p Params) *Ledger {
	return &Ledger{p: p.withDefaults(), keys: map[string]*key{}, holders: map[string]string{}}
}

// UsageKey names one key's use in one period.
type UsageKey struct {
	Key         string
	PeriodStart time.Time
}

// UsageRow is this process's credit used on one key in one period, to
// persist as its own row.
type UsageRow struct {
	UsageKey
	Used float64
}

// SetAllowances installs every key's allowance, and the use persisted for
// each key's period by every process, summed. What other processes used is
// that total less this process's own persisted rows. A key left out loses
// its allowance; its unpersisted use stays in Pending.
func (l *Ledger) SetAllowances(allowances map[string]Allowance, stored map[UsageKey]float64, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for name, k := range l.keys {
		if _, ok := allowances[name]; !ok {
			if k.own > k.ownStored && !k.start.IsZero() {
				l.removed = append(l.removed, UsageRow{UsageKey{name, k.start}, k.own})
			}
			delete(l.keys, name)
		}
	}
	for name, a := range allowances {
		k, ok := l.keys[name]
		if !ok {
			k = &key{}
			l.keys[name] = k
		}
		k.allowance = a
		k.roll(now)
		// Rows only rise, so a lower total is a stale read and never lowers it.
		k.others = max(k.others, stored[UsageKey{name, k.start}]-k.ownStored)
	}
}

// Has reports whether name has an allowance installed.
func (l *Ledger) Has(name string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	_, ok := l.keys[name]
	return ok
}

// Served reports whether holder has been routed as a key, which TryReserve
// learns before the request's charge arrives.
func (l *Ledger) Served(holder string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	_, ok := l.holders[holder]
	return ok
}

// RefreshAt is when the allowance of the key holder was last routed as
// refreshes; false for a holder never routed, or a key with no allowance.
func (l *Ledger) RefreshAt(holder string, now time.Time) (time.Time, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	k, ok := l.keys[l.holders[holder]]
	if !ok || k.allowance.Amount <= 0 {
		return time.Time{}, false
	}
	k.roll(now)
	return k.end, !k.end.IsZero()
}

// Allows reports whether a request may start on the key now: the credit
// left covers the in-flight reservations, the next reservation and the
// margin. A key at its cap is out of scope, so requests never fail on an
// empty key or fall through to billing. It only pre-filters: TryReserve
// decides.
func (l *Ledger) Allows(name string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.allows(name, now)
}

func (l *Ledger) allows(name string, now time.Time) bool {
	k, ok := l.keys[name]
	if !ok || k.allowance.Amount <= 0 {
		return false
	}
	k.roll(now)
	return k.used()+k.inFlight(&l.p, now)+k.reserve(&l.p)+k.margin(&l.p) <= k.allowance.Amount
}

// CanEverAdmit reports whether the key admits a request once nothing is used
// or in flight, as after its refresh. A key spent until its refresh can; one
// with no allowance, or an allowance below a reservation and the margin,
// never can.
func (l *Ledger) CanEverAdmit(name string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	k, ok := l.keys[name]
	return ok && k.allowance.Amount > 0 && k.reserve(&l.p)+k.margin(&l.p) <= k.allowance.Amount
}

// TryReserve holds credit for a request routed to the key as holder if Allows
// still holds, in one step, so concurrent requests cannot together pass a
// check that only one of them fits. trace identifies the request, and flags
// are handed back to Charge's cost function.
func (l *Ledger) TryReserve(name, holder, trace string, flags uint32, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.allows(name, now) {
		return false
	}
	k := l.keys[name]
	l.holders[holder] = name
	k.reserved = append(k.reserved, reservation{at: now, amount: k.reserve(&l.p), holder: holder, trace: trace, flags: flags})
	return true
}

// Charge records one finished request, trace by holder, and releases its
// reservation. cost prices the request's usage given the flags its
// reservation was made with; ok is false when the response carried no usage.
// A failed request with no usage is then charged nothing and a successful
// one its reservation, so missing usage can only under-use credit. cost runs
// under the Ledger's lock, must not call the Ledger, and returns a finite
// amount at least 0.
func (l *Ledger) Charge(holder, trace string, cost func(flags uint32) (credits float64, ok bool), failed bool, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	name, ok := l.holders[holder]
	if !ok {
		return
	}
	k, ok := l.keys[name]
	if !ok {
		return
	}
	k.roll(now)
	k.inFlight(&l.p, now)
	held, ok := k.take(holder, trace)
	if !ok {
		held.amount = k.reserve(&l.p)
	}
	used, priced := 0.0, false
	if cost != nil {
		used, priced = cost(held.flags)
	}
	switch {
	case priced:
	case failed:
		return
	default:
		used = held.amount
	}
	k.own += used
	k.maxReq = math.Max(k.maxReq, used)
	k.charged++
	k.avgReq += max(1/float64(k.charged), l.p.LearnRate) * (used - k.avgReq)
}

// Window is the key's credit as a quota window for placement: its use is
// what is used, in flight and kept as margin over the allowance, capped at
// 1, and it resets at the refresh. capacity is the allowance in requests at
// the learned credits per request, or PriorPerRequest before the first
// charge; 0 when neither is known. A key with no allowance reads as full for
// the next hour with a capacity of one request.
func (l *Ledger) Window(name string, now time.Time) (w quota.Window, capacity float64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	w = quota.Window{Name: WindowName, Kind: quota.Credit, ObservedAt: now, BurnPerHour: math.NaN()}
	k, ok := l.keys[name]
	if !ok || k.allowance.Amount <= 0 {
		w.Used, w.ResetsAt = 1, now.Add(time.Hour)
		return w, 1
	}
	k.roll(now)
	u := (k.used() + k.inFlight(&l.p, now) + k.margin(&l.p)) / k.allowance.Amount
	w.Used, w.ResetsAt, w.Length = math.Min(u, 1), k.end, k.end.Sub(k.start)
	capacity, _ = l.requests(k)
	return w, capacity
}

// requests is the allowance of k, which has one, over its credits per
// request: learned, else PriorPerRequest; false when neither is known.
func (l *Ledger) requests(k *key) (float64, bool) {
	per := k.avgReq
	if per <= 0 {
		per = l.p.PriorPerRequest
	}
	if per <= 0 {
		return 0, false
	}
	return k.allowance.Amount / per, true
}

// Requests is how many requests the key's whole allowance buys at its
// learned credits per request, or PriorPerRequest before its first charge;
// false for a key with no allowance or no per-request cost known.
func (l *Ledger) Requests(name string) (float64, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	k, ok := l.keys[name]
	if !ok || k.allowance.Amount <= 0 {
		return 0, false
	}
	return l.requests(k)
}

// Pending returns the usage rows that grew since they were last persisted,
// ordered by key and period.
func (l *Ledger) Pending() []UsageRow {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := append([]UsageRow(nil), l.removed...)
	for name, k := range l.keys {
		if k.own > k.ownStored && !k.start.IsZero() {
			out = append(out, UsageRow{UsageKey{name, k.start}, k.own})
		}
	}
	slices.SortStableFunc(out, func(a, b UsageRow) int {
		return cmp.Or(cmp.Compare(a.Key, b.Key), a.PeriodStart.Compare(b.PeriodStart))
	})
	return out
}

// Persisted marks rows, as Pending returned them, stored.
func (l *Ledger) Persisted(rows []UsageRow) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, r := range rows {
		if k, ok := l.keys[r.Key]; ok && k.start.Equal(r.PeriodStart) && r.Used > k.ownStored {
			k.ownStored = r.Used
		}
	}
	l.removed = slices.DeleteFunc(l.removed, func(r UsageRow) bool { return slices.Contains(rows, r) })
}

// Status is one key's credit at a moment.
type Status struct {
	Key       string
	Allowance float64
	Used      float64
	// Reserved is what in-flight requests hold.
	Reserved float64
	// Left is the allowance less Used, at least 0.
	Left        float64
	PeriodStart time.Time
	RefreshesAt time.Time
	// PacePerDay is the credit a day that would use Left by the refresh.
	PacePerDay float64
	// UsedShare and ElapsedShare compare use with the time gone this period.
	UsedShare    float64
	ElapsedShare float64
}

// Status reports every key at now.
func (l *Ledger) Status(now time.Time) map[string]Status {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make(map[string]Status, len(l.keys))
	for name, k := range l.keys {
		k.roll(now)
		s := Status{Key: name, Allowance: k.allowance.Amount, Used: k.used(), Reserved: k.inFlight(&l.p, now),
			PeriodStart: k.start, RefreshesAt: k.end}
		s.Left = math.Max(k.allowance.Amount-s.Used, 0)
		if days := k.end.Sub(now).Hours() / 24; days > 0 {
			s.PacePerDay = s.Left / days
		}
		if k.allowance.Amount > 0 {
			s.UsedShare = s.Used / k.allowance.Amount
		}
		if span := k.end.Sub(k.start); span > 0 {
			s.ElapsedShare = math.Min(float64(now.Sub(k.start))/float64(span), 1)
		}
		out[name] = s
	}
	return out
}

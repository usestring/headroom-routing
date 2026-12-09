package reserve

import (
	"math"
	"slices"
	"sort"
	"time"

	"github.com/usestring/headroom-routing/supply/forecast"
)

// Constants of the owner pace ledger.
const (
	// maxWait bounds how long a pace no reading has replaced holds past
	// Quiet: readings that stopped leave the caller steering on stale ones
	// anyway.
	maxWait = 2 * time.Hour
	// minSample is how often a reading with no change is kept as a sample:
	// often enough to show quiet, without a sample per served response.
	minSample = time.Minute
	// sameReset is how far apart two readings of one window may give its
	// reset.
	sameReset = time.Minute
)

// OwnerPace is one account's recent short-window samples and the units the
// caller has served on it, for the owner slowdown. The caller keeps one per
// account, counts what it serves with Spend and Unknown, records each
// short-window reading with Read, and passes Rate as Input.OwnerRate.
type OwnerPace struct {
	// Served is the caller's cumulative served units on the account, in the
	// units κ is fitted in.
	Served float64
	// Gaps counts spans whose served units are not all known.
	Gaps int
	// Samples are the readings Slowdown.Window and Slowdown.Quiet reach back
	// to, and the one before them, the base of the first rise.
	Samples []Sample
}

// Spend adds units the caller served on the account. A count that is not a
// positive finite number is ignored.
func (o *OwnerPace) Spend(units float64) {
	if !(units > 0) || math.IsInf(units, 0) {
		return
	}
	o.Served += units
}

// Unknown marks that the caller served the account with units it cannot
// count, such as a response it could not price or another process whose
// counts stopped arriving. The span it falls in says nothing.
func (o *OwnerPace) Unknown() { o.Gaps++ }

// Read records the account's short-window reading u, resetting at reset and
// taken at at, when it is newer than the last, with the owner's pace over
// s.Window to it. kappa is the short-window share per served unit, NaN when
// unknown: a span the caller served then says nothing. A reading that
// repeats the last within a minute adds no sample.
func (o *OwnerPace) Read(at time.Time, u float64, reset time.Time, kappa float64, s Slowdown) {
	if at.IsZero() || math.IsNaN(u) {
		return
	}
	if n := len(o.Samples); n > 0 {
		last := o.Samples[n-1]
		if !at.After(last.At) {
			return
		}
		same := u == last.Used && absDuration(reset.Sub(last.ResetsAt)) <= sameReset && o.Served == last.Served && o.Gaps == last.Gaps
		if same && at.Sub(last.At) < minSample {
			return
		}
	}
	o.Samples = append(o.Samples, Sample{At: at, Used: u, ResetsAt: reset, Served: o.Served, Gaps: o.Gaps})
	from := at.Add(-max(s.Window, s.Quiet))
	if i := sort.Search(len(o.Samples), func(i int) bool { return o.Samples[i].At.After(from) }); i > 1 {
		o.Samples = slices.Delete(o.Samples, 0, i-1)
	}
	out := OutsideUse(o.Samples, at.Add(-s.Window), kappa)
	o.Samples[len(o.Samples)-1].Rate = max(out-s.Rounding, 0) / s.Window.Hours()
}

// Rate is the owner's pace at now in short window per hour: the highest of
// the latest sample's and those less than s.Quiet before it, so a lull
// between readings is not taken for the owner stopping. NaN when no sample
// tells it, or when readings stopped more than s.Quiet plus two hours ago.
func (o *OwnerPace) Rate(s Slowdown, now time.Time) float64 {
	if o == nil || len(o.Samples) == 0 {
		return math.NaN()
	}
	latest := o.Samples[len(o.Samples)-1].At
	if now.Sub(latest) > s.Quiet+maxWait {
		return math.NaN()
	}
	r := math.NaN()
	for _, x := range o.Samples {
		if x.At.After(latest.Add(-s.Quiet)) || x.At.Equal(latest) {
			if math.IsNaN(r) || x.Rate > r {
				r = x.Rate
			}
		}
	}
	return r
}

func absDuration(d time.Duration) time.Duration {
	if d < 0 {
		return -d
	}
	return d
}

// FitOwner fits an account's κ and ρ from its hourly history: long and short
// are the hourly readings of its long and short windows, and served the
// units the caller served it in each of the short window's hours (NaN for an
// hour not recorded).
//
// κ is the short-window share one served unit uses. It is NaN unless the
// caller served the account and forecast.SplitTrusted trusts the split: a κ
// borrowed from another account, whose plan may be a different size, would
// read the caller's own traffic as the owner's.
//
// ρ is the long window's use per unit of the short window's, over hours
// read in both. It is NaN until those hours sum to one full short window. A
// caller may take a missing ρ from comparable accounts: one too large only
// slows lending more.
func FitOwner(long, short []forecast.Reading, served []float64) (kappa, rho float64) {
	kappa, rho = math.NaN(), math.NaN()
	use := forecast.Increments(forecast.WithoutCaps(short))
	busy := 0
	for i, c := range served {
		if i < len(use) && c > 0 && !math.IsNaN(use[i]) {
			busy++
		}
	}
	// The split pairs each hour's use with that hour's served units, so a
	// history whose lengths differ fits no κ.
	if busy > 0 && len(served) == len(use) && forecast.SplitTrusted(use, served) {
		if _, k, ok := forecast.OwnerUsage(use, served); ok && k > 0 {
			kappa = k
		}
	}
	l := forecast.Increments(long)
	var sl, ss float64
	for i := range min(len(l), len(use)) {
		if !math.IsNaN(l[i]) && !math.IsNaN(use[i]) {
			sl, ss = sl+l[i], ss+use[i]
		}
	}
	if ss >= minRhoUse && sl > 0 {
		rho = sl / ss
	}
	return kappa, rho
}

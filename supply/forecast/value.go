package forecast

import (
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"time"
)

// The window value: what one account's whole long window is worth in
// list-price cost, per cost class (a model family, or any grouping the caller
// chooses). It converts what a consumer was served into account-windows, so
// caps can be set in a unit that does not drift with the class mix.
//
// A window fills as the supplier serves on it, and how fast depends on the
// class: a unit of cost in one class uses more of the window than a unit in
// another. Over spans where the window's rise is all use,
//
//	rise = Σ_class cost_class / value_class + owner · hours
//
// so a least-squares fit of each span's rise on its cost by class gives
// 1/value per class. owner is the account's own rate of use outside the
// supplier, one constant per account.
//
// Classes are indices into the prior passed to FitWindowValue and into each
// hour's Cost. The module names none and ships no values: the caller decides
// the classes and supplies a prior value for each.

// CostHour is one hour of one account's long window as history keeps it.
type CostHour struct {
	// U is the utilization at the end of the hour, NaN when unread; Reset is
	// that reading's reset time.
	U     float64
	Reset time.Time
	// Cost is what the supplier served on the account in the hour at list
	// price, indexed by cost class. Known is false when some of it was not
	// attributed to a class.
	Cost  []float64
	Known bool
	// Restart marks an hour in which a replica started, whose counts may be
	// incomplete.
	Restart bool
}

// CostBlock is one span of an account's history where the window's rise is
// all use: its length in hours, the cost served in it by class, and the rise.
type CostBlock struct {
	Account string
	Hours   float64
	Cost    []float64
	Rise    float64
}

// CostSkips counts the hour-to-hour steps left out of blocks, by reason.
type CostSkips struct {
	// Unread is a step with a reading missing at either end, or cost not
	// known by class.
	Unread int
	// Reset is a step the window reset in: its reset time moved.
	Reset int
	// Fell is a step the utilization fell in with the reset time unchanged:
	// a redeemed one-off reset, or a reading that lost its window.
	Fell int
	// Capped is a step with a reading at Full at either end.
	Capped int
	// Restart is a step into an hour a replica started in.
	Restart int
}

// costResetSlack is how far a reading's reset time may move between two
// hours of one window.
const costResetSlack = 5 * time.Minute

// CostBlocks cuts an account's consecutive hours into blocks of up to span
// hours. A block only crosses steps where the rise is all use: both ends read
// below Full, the reset time unchanged, no fall beyond rounding, cost known
// by class and no replica started. A run's last block takes up the remainder
// when it would otherwise be under half a span.
func CostBlocks(account string, hours []CostHour, span int) ([]CostBlock, CostSkips) {
	var out []CostBlock
	var skips CostSkips
	span = max(span, 1)
	clean := func(i int) bool {
		a, b := hours[i-1], hours[i]
		switch {
		case math.IsNaN(a.U) || math.IsNaN(b.U) || !b.Known:
			skips.Unread++
		case b.Restart:
			skips.Restart++
		case !a.Reset.IsZero() && !b.Reset.IsZero() && b.Reset.Sub(a.Reset).Abs() > costResetSlack:
			skips.Reset++
		case b.U < a.U-dropSlack:
			skips.Fell++
		case a.U >= Full || b.U >= Full:
			skips.Capped++
		default:
			return true
		}
		return false
	}
	ok := make([]bool, len(hours))
	for i := 1; i < len(hours); i++ {
		ok[i] = clean(i)
	}
	for i := 1; i < len(hours); {
		if !ok[i] {
			i++
			continue
		}
		j := i
		for j+1 < len(hours) && ok[j+1] {
			j++
		}
		// Steps i..j are clean: hours i-1..j are one run.
		for from := i; from <= j; {
			to := min(from+span-1, j)
			if j-to < (span+1)/2 {
				to = j
			}
			b := CostBlock{Account: account, Hours: float64(to - from + 1), Rise: hours[to].U - hours[from-1].U}
			for k := from; k <= to; k++ {
				b.Cost = addCost(b.Cost, hours[k].Cost)
			}
			out = append(out, b)
			from = to + 1
		}
		i = j + 1
	}
	return out, skips
}

// addCost adds x to sum class by class, growing sum to x's length.
func addCost(sum, x []float64) []float64 {
	if len(x) > len(sum) {
		sum = append(sum, make([]float64, len(x)-len(sum))...)
	}
	for f, v := range x {
		sum[f] += v
	}
	return sum
}

// WindowValueFit is a fit of the window value per cost class.
type WindowValueFit struct {
	// Value is the list-price cost of one account-window per class, one entry
	// per class of the prior; NaN for a class that was not fitted or whose
	// fit is not above zero. Lo and Hi bound it at 95%, from resampling
	// blocks within each account.
	Value, Lo, Hi []float64
	// Evidence is the rise, in account-windows, the fit attributes to each
	// class.
	Evidence []float64
	// Pooled is cost per account-window at the fitted blocks' own class mix:
	// all their cost over all their rise.
	Pooled float64
	// Accounts were fitted; Left were excluded: on another plan or mostly
	// used by their owner (valueOffPlan), or served too little to judge
	// (valueMinJudge).
	Accounts, Left []string
	// Ratios is each judged account's rise per rise its cost predicts, over
	// the pool's: near 1 on the pool's plan.
	Ratios map[string]float64
	// Blocks is how many blocks the fit used, Cost their total cost and Rise
	// their total rise.
	Blocks     int
	Cost, Rise float64
}

const (
	// valueMinClass is the rise, in account-windows at its prior value, a
	// class's cost must come to before it gets a coefficient of its own.
	// Below it the class is taken at its prior value.
	valueMinClass = 0.25
	// valueOffPlan is how far an account's rise per predicted rise may sit
	// from the pool's before it is left out: a smaller plan fills faster, and
	// so does an account its owner mostly uses directly.
	valueOffPlan = 1.5
	// valueMinJudge is the predicted rise, in account-windows, an account
	// needs before valueOffPlan judges it. An account with less is left out:
	// it says nothing about any class.
	valueMinJudge = 0.05
	// valueRounds is how many times the pool's plan is re-judged.
	valueRounds = 5
)

// FitWindowValue fits the window value per cost class on blocks. prior holds
// each class's value, used when its cost is too little to fit
// (valueMinClass); a class with no prior value (0, or an index past the end
// of prior) is never fitted and its cost is left out of the fit, though it
// counts in Cost and Pooled. draws is how many resamples bound the fit,
// seeded by seed, so the same blocks always give the same fit.
func FitWindowValue(blocks []CostBlock, prior []float64, draws int, seed uint64) WindowValueFit {
	n := len(prior)
	out := WindowValueFit{
		Value: nanSlice(n), Lo: nanSlice(n), Hi: nanSlice(n),
		Evidence: make([]float64, n), Pooled: math.NaN(),
	}
	blocks = slices.Clone(blocks)
	slices.SortStableFunc(blocks, func(a, b CostBlock) int { return strings.Compare(a.Account, b.Account) })
	byAccount := map[string][]CostBlock{}
	var accounts []string
	for _, b := range blocks {
		if _, ok := byAccount[b.Account]; !ok {
			accounts = append(accounts, b.Account)
		}
		byAccount[b.Account] = append(byAccount[b.Account], b)
	}
	// Pick the accounts on the pool's plan: fit without owner rates, so an
	// owner's use and a smaller plan both show as rise the cost does not
	// explain, drop the accounts far from the pool's ratio, and repeat.
	kept := slices.Clone(accounts)
	for range valueRounds {
		var rows []CostBlock
		for _, a := range kept {
			rows = append(rows, byAccount[a]...)
		}
		fitted := valueFitted(rows, prior)
		beta, ok := valueSolve(rows, fitted, prior, false)
		if !ok {
			break
		}
		type ratio struct{ r, w float64 }
		ratios := map[string]ratio{}
		var judged []ratio
		for _, a := range accounts {
			var rise, pred float64
			for _, b := range byAccount[a] {
				rise += b.Rise
				for f, x := range b.Cost[:min(len(b.Cost), n)] {
					pred += x * beta[f]
				}
			}
			if pred >= valueMinJudge {
				ratios[a] = ratio{rise / pred, pred}
				if slices.Contains(kept, a) {
					judged = append(judged, ratios[a])
				}
			}
		}
		if len(judged) == 0 {
			break
		}
		slices.SortFunc(judged, func(a, b ratio) int {
			switch {
			case a.r < b.r:
				return -1
			case a.r > b.r:
				return 1
			}
			return 0
		})
		var total, run float64
		for _, j := range judged {
			total += j.w
		}
		median := judged[len(judged)-1].r
		for _, j := range judged {
			if run += j.w; run >= total/2 {
				median = j.r
				break
			}
		}
		var next []string
		out.Ratios = map[string]float64{}
		for _, a := range accounts {
			j, ok := ratios[a]
			if !ok {
				continue
			}
			out.Ratios[a] = j.r / median
			if j.r <= median*valueOffPlan && j.r >= median/valueOffPlan {
				next = append(next, a)
			}
		}
		if slices.Equal(next, kept) {
			break
		}
		kept = next
	}
	var rows []CostBlock
	for _, a := range kept {
		rows = append(rows, byAccount[a]...)
	}
	for _, a := range accounts {
		if !slices.Contains(kept, a) {
			out.Left = append(out.Left, a)
		}
	}
	out.Accounts, out.Blocks = kept, len(rows)
	sums := make([]float64, n)
	for _, b := range rows {
		out.Rise += b.Rise
		for f, x := range b.Cost {
			if f < n {
				sums[f] += x
			}
			out.Cost += x
		}
	}
	if out.Rise > 0 {
		out.Pooled = out.Cost / out.Rise
	}
	fitted := valueFitted(rows, prior)
	beta, ok := valueSolve(rows, fitted, prior, true)
	if !ok {
		return out
	}
	for f := range n {
		if fitted[f] && beta[f] > 0 {
			out.Value[f] = 1 / beta[f]
			out.Evidence[f] = beta[f] * sums[f]
		}
	}
	if draws <= 0 {
		return out
	}
	rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
	samples := make([][]float64, n)
	sample := make([]CostBlock, 0, len(rows))
	for range draws {
		sample = sample[:0]
		for _, a := range kept {
			bs := byAccount[a]
			for range bs {
				sample = append(sample, bs[rng.IntN(len(bs))])
			}
		}
		b, ok := valueSolve(sample, fitted, prior, true)
		if !ok {
			continue
		}
		for f := range samples {
			if fitted[f] && b[f] > 0 {
				samples[f] = append(samples[f], 1/b[f])
			}
		}
	}
	for f, s := range samples {
		// A bound needs most resamples to have a value above zero.
		if math.IsNaN(out.Value[f]) || len(s) == 0 || len(s) < draws*9/10 {
			continue
		}
		slices.Sort(s)
		out.Lo[f], out.Hi[f] = quantile(s, 0.025), quantile(s, 0.975)
	}
	return out
}

func nanSlice(n int) []float64 {
	s := make([]float64, n)
	for i := range s {
		s[i] = math.NaN()
	}
	return s
}

// valueFitted is the classes whose cost in rows is enough to fit.
func valueFitted(rows []CostBlock, prior []float64) []bool {
	sums := make([]float64, len(prior))
	for _, b := range rows {
		for f, x := range b.Cost[:min(len(b.Cost), len(prior))] {
			sums[f] += x
		}
	}
	fitted := make([]bool, len(prior))
	for f, s := range sums {
		fitted[f] = prior[f] > 0 && s/prior[f] >= valueMinClass
	}
	return fitted
}

// valueSolve is the least-squares rise per unit cost of each fitted class
// over rows; the other classes' cost is taken at its prior value. With owner,
// each account also has its own rate of rise per hour. The rate is not held
// above zero: on an account nobody else uses it is noise around zero, and
// clamping it would only ever take rise away from the classes. ok is false
// when the classes cannot be told apart.
func valueSolve(rows []CostBlock, fitted []bool, prior []float64, owner bool) (beta []float64, ok bool) {
	var cols []int
	for f, on := range fitted {
		if on {
			cols = append(cols, f)
		}
	}
	n := len(cols)
	if n == 0 || len(rows) == 0 {
		return nil, false
	}
	// Normal equations over the class columns, and per account the sums an
	// owner rate needs. rows are grouped by account.
	type acct struct {
		hh, hy float64
		hx     []float64
	}
	a := make([]float64, n*n)
	b := make([]float64, n)
	var accts []acct
	last := ""
	x := make([]float64, n)
	for i, r := range rows {
		y := r.Rise
		for f, v := range r.Cost[:min(len(r.Cost), len(prior))] {
			if !fitted[f] && prior[f] > 0 {
				y -= v / prior[f]
			}
		}
		for j, f := range cols {
			x[j] = 0
			if f < len(r.Cost) {
				x[j] = r.Cost[f]
			}
		}
		for j := range n {
			b[j] += x[j] * y
			for k := range n {
				a[j*n+k] += x[j] * x[k]
			}
		}
		if !owner {
			continue
		}
		if i == 0 || r.Account != last {
			accts = append(accts, acct{hx: make([]float64, n)})
			last = r.Account
		}
		c := &accts[len(accts)-1]
		c.hh += r.Hours * r.Hours
		c.hy += r.Hours * y
		for j := range n {
			c.hx[j] += r.Hours * x[j]
		}
	}
	for _, c := range accts {
		if c.hh <= 0 {
			continue
		}
		for j := range n {
			b[j] -= c.hx[j] * c.hy / c.hh
			for k := range n {
				a[j*n+k] -= c.hx[j] * c.hx[k] / c.hh
			}
		}
	}
	sol, ok := solveLinear(a, b, n)
	if !ok {
		return nil, false
	}
	beta = make([]float64, len(prior))
	for f, p := range prior {
		if p > 0 {
			beta[f] = 1 / p
		}
	}
	for j, f := range cols {
		beta[f] = sol[j]
	}
	return beta, true
}

// solveLinear solves the n by n system m·x = v by Gaussian elimination with
// partial pivoting, overwriting m and v. ok is false when m is singular.
func solveLinear(m, v []float64, n int) ([]float64, bool) {
	scale := 0.0
	for i := range n {
		scale = max(scale, math.Abs(m[i*n+i]))
	}
	for c := range n {
		p := c
		for r := c + 1; r < n; r++ {
			if math.Abs(m[r*n+c]) > math.Abs(m[p*n+c]) {
				p = r
			}
		}
		if !(math.Abs(m[p*n+c]) > scale*1e-12) {
			return nil, false
		}
		if p != c {
			for k := range n {
				m[c*n+k], m[p*n+k] = m[p*n+k], m[c*n+k]
			}
			v[c], v[p] = v[p], v[c]
		}
		for r := c + 1; r < n; r++ {
			f := m[r*n+c] / m[c*n+c]
			for k := c; k < n; k++ {
				m[r*n+k] -= f * m[c*n+k]
			}
			v[r] -= f * v[c]
		}
	}
	x := make([]float64, n)
	for i := n - 1; i >= 0; i-- {
		s := v[i]
		for k := i + 1; k < n; k++ {
			s -= m[i*n+k] * x[k]
		}
		x[i] = s / m[i*n+i]
	}
	return x, true
}

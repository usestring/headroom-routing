package budget

import (
	"math"
	"math/rand/v2"
	"slices"
	"testing"
	"time"
)

// TestSpareReplay replays the expiring-spare release over a generated pool,
// as a fluid replay: the pool's own use is fixed in advance, and what a
// release lets the consumers at a cap draw is added to the accounts it is
// drawn from, soonest reset first. At each account's weekly reset what it
// drew is set against the quota the account lost: up to the loss it was
// recovered, beyond it it was moved from the consumers within their caps.
//
// The demand quantile trades the two: a higher tau releases less and moves
// less. Netting demand at all is what keeps the release from mostly moving
// quota, so the test also replays a release of every lot's room unnetted.
func TestSpareReplay(t *testing.T) {
	p := generatePool(rand.New(rand.NewPCG(1, 7)))
	cal := p.calibrate([]float64{0.5, 0.75, 0.9}, []float64{3, 6, 12, 24})
	type row struct {
		name      string
		tau       float64
		netted    bool
		bonus     float64
		recovered float64
		moved     float64
	}
	rows := []row{{name: "unnetted", netted: false}, {name: "tau 0.5", tau: 0.5, netted: true},
		{name: "tau 0.75", tau: 0.75, netted: true}, {name: "tau 0.9", tau: 0.9, netted: true}}
	for i := range rows {
		r := &rows[i]
		s := Spare{Horizon: 48 * time.Hour, Tau: r.tau, RateFloor: 0.002, Open: 0.03, Close: 0.01, Calibration: cal}
		if !r.netted {
			s.Calibration = Calibration{Quantiles: []float64{0.5}, Hours: []float64{1}, Ratios: [][]float64{{0}}}
		}
		r.bonus, r.recovered, r.moved = p.replay(s)
		t.Logf("%-9s drew %.3f, recovered %.3f, moved %.3f", r.name, r.bonus, r.recovered, r.moved)
	}
	for i, r := range rows {
		// What was drawn in the last days is not yet settled.
		if r.bonus <= 0 || r.recovered+r.moved > r.bonus+1e-9 {
			t.Errorf("%s: drew %v, recovered %v and moved %v", r.name, r.bonus, r.recovered, r.moved)
		}
		if i > 0 && (r.moved > rows[i-1].moved || r.bonus > rows[i-1].bonus) {
			t.Errorf("%s releases or moves more than %s", r.name, rows[i-1].name)
		}
	}
	if un, hi := rows[0], rows[len(rows)-1]; !(hi.moved < un.moved/4) || !(hi.moved < hi.bonus/4) {
		t.Errorf("netting at the highest quantile moved %v of %v drawn, against %v unnetted", hi.moved, hi.bonus, un.moved)
	}
}

const (
	poolAccounts = 6
	week         = 168
	poolWeeks    = 8
	// capped is how many consumers sit at a cap, each wanting capWant
	// account-windows an hour more than its cap allows.
	capped  = 3
	capWant = 0.004
	// memory is the hours the pool's demand rate is measured over.
	memory = 6
)

// pool is a generated pool of accounts, each holding one account-window a
// week and resetting at its own hour of the week, and the hourly demand the
// pool serves from them, soonest reset first.
type pool struct {
	demand []float64
	// used is each account's use since its last reset, at the start of each
	// hour; lost what it lost at a reset at the start of each hour.
	used, lost [][poolAccounts]float64
}

// phase is the hour of the week account a resets at.
func phase(a int) int { return (a*28 + 5) % week }

// resetsIn is the hours from the start of hour h to account a's next
// reset, a reset at the start of h itself being past.
func resetsIn(a, h int) int {
	if d := ((phase(a)-h)%week + week) % week; d > 0 {
		return d
	}
	return week
}

// generatePool draws demand with a daily cycle, a level that moves between
// days and noise autocorrelated over a few hours, at a mean of 85% of the
// pool's quota, and serves it.
func generatePool(rng *rand.Rand) *pool {
	n := poolWeeks * week
	p := &pool{demand: make([]float64, n), used: make([][poolAccounts]float64, n), lost: make([][poolAccounts]float64, n)}
	mean := 0.85 * poolAccounts / week
	day, z := 1.0, 0.0
	for h := range n {
		if h%24 == 0 {
			day = math.Exp(0.35 * rng.NormFloat64())
		}
		z = 0.8*z + 0.3*rng.NormFloat64()
		p.demand[h] = mean * day * (1 + 0.6*math.Sin(2*math.Pi*float64(h)/24)) * math.Exp(z-0.25)
	}
	var used [poolAccounts]float64
	order := make([]int, poolAccounts)
	for h := range n {
		for a := range poolAccounts {
			if h%week == phase(a) {
				p.lost[h][a] = 1 - used[a]
				used[a] = 0
			}
			order[a] = a
		}
		p.used[h] = used
		slices.SortFunc(order, func(x, y int) int { return resetsIn(x, h) - resetsIn(y, h) })
		need := p.demand[h]
		for _, a := range order {
			x := min(need, 1-used[a])
			used[a] += x
			need -= x
		}
	}
	return p
}

// calibrate measures realized over predicted demand at each quantile and
// horizon, predicted as the rate over the last memory hours times the
// horizon: in sample, as a caller would on its own ledger.
func (p *pool) calibrate(quantiles, horizons []float64) Calibration {
	c := Calibration{Quantiles: quantiles, Hours: horizons}
	for range quantiles {
		c.Ratios = append(c.Ratios, make([]float64, len(horizons)))
	}
	for j, hz := range horizons {
		var ratios []float64
		for h := memory; h+int(hz) <= len(p.demand); h++ {
			ratios = append(ratios, sum(p.demand[h:h+int(hz)])/(p.rate(h)*hz))
		}
		slices.Sort(ratios)
		for i, q := range quantiles {
			c.Ratios[i][j] = ratios[int(q*float64(len(ratios)-1))]
		}
	}
	return c
}

// rate is the pool's demand an hour over the memory hours before h.
func (p *pool) rate(h int) float64 { return sum(p.demand[h-memory:h]) / memory }

// replay releases the spare under s to the capped consumers from the second
// week on, and returns what they drew, how much of it was quota the accounts
// would have lost, and how much was moved from the pool's own use.
func (p *pool) replay(s Spare) (drew, recovered, moved float64) {
	var bonus [poolAccounts]float64
	draws := make([][capped]float64, len(p.demand))
	var r Release
	for h := week; h < len(p.demand); h++ {
		for a := range poolAccounts {
			if h%week == phase(a) {
				recovered += min(bonus[a], p.lost[h][a])
				moved += max(bonus[a]-p.lost[h][a], 0)
				bonus[a] = 0
			}
		}
		lots := make([]Lot, poolAccounts)
		for a := range lots {
			lots[a] = Lot{ResetsIn: time.Duration(resetsIn(a, h)) * time.Hour, Room: max(1-p.used[h][a]-bonus[a], 0)}
		}
		var drawn [capped]float64
		for k := range drawn {
			for _, d := range draws[max(h-24, 0):h] {
				drawn[k] += d[k]
			}
		}
		r = Refresh(r, lots, p.rate(h), drawn[:], s)
		order := make([]int, poolAccounts)
		for a := range order {
			order[a] = a
		}
		slices.SortFunc(order, func(x, y int) int { return resetsIn(x, h) - resetsIn(y, h) })
		for k := range drawn {
			take := min(capWant, r.Share(drawn[k], true))
			for _, a := range order {
				if take <= 0 || lots[a].ResetsIn > r.Binding {
					break
				}
				x := min(take, lots[a].Room)
				lots[a].Room -= x
				bonus[a] += x
				draws[h][k] += x
				drew += x
				take -= x
			}
		}
	}
	return drew, recovered, moved
}

func sum(xs []float64) float64 {
	s := 0.0
	for _, x := range xs {
		s += x
	}
	return s
}

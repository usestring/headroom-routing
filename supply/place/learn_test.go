package place

import (
	"fmt"
	"math"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/usestring/headroom-routing/quota"
)

// TestStaleReadingKeepsCapacity: readings in whole percent that now and then
// step one point back, as when a response that left earlier arrives after a
// later one, or a second source rounds the same use the other way. Each step
// back used to become the baseline, so the next step up was charged to the
// few requests served since: the learned capacity fell below a hundredth
// of the true one and the account drained at 18% use, far from its limit.
func TestStaleReadingKeepsCapacity(t *testing.T) {
	const trueK = 10000.0 // requests in the short window
	p := testPlacer(1, Params{})
	rng := rand.New(rand.NewPCG(3, 3))
	reset := t0.Add(5 * time.Hour)
	used, now := 0.0, t0
	p.RestoreLearned([]Learned{{Account: "a", Class: "c", Windows: []LearnedWindow{{Name: "short", Length: shortLen, PerRequest: 1 / trueK}}}})
	drained, minK := 0, math.Inf(1)
	for n := 0; now.Before(t0.Add(3 * time.Hour)); n++ {
		now = now.Add(6 * time.Second) // 600 requests an hour
		read := math.Floor(used*100) / 100
		if rng.Float64() < 0.05 {
			read = math.Round(used*100) / 100
		}
		if rng.Float64() < 0.05 {
			read = math.Max(read-0.01, 0)
		}
		c := Candidate{ID: "a", Class: "c", Weight: 1, Windows: []quota.Window{
			{Name: "short", Kind: quota.Burst, Used: read, ResetsAt: reset, Length: shortLen, ObservedAt: now},
		}}
		p.Route(now, Request{Scope: "t", Session: fmt.Sprint("s", n%10)}, []Candidate{c})
		used += 1 / trueK
		if kk := 1 / p.accounts["a"].learn["short"].kappa; kk < minK {
			minK = kk
		}
		if s, _ := p.AccountState("a"); s.Draining {
			drained++
		}
	}
	if minK < trueK/2 {
		t.Errorf("learned capacity fell to %.0f requests, want near %.0f", minK, trueK)
	}
	if drained > 0 {
		t.Errorf("drained on %d requests with at most %.0f%% of the window used", drained, 100*used)
	}
}

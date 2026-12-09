package plan

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
)

// Defaults for zero Input fields.
const (
	defaultMaxStates = 50_000
	defaultBeamWidth = 32
	// maxBeamWidth bounds the beam so a request cannot ask for an exact
	// search by another name.
	maxBeamWidth = 256
	// maxRequests bounds a forecast.
	maxRequests = 100
	// maxCapacity keeps squared burst usage, which the score sums, exact in float64.
	maxCapacity = 1_000_000
)

const never = Minute(math.MaxInt64)

// pending is spend committed to a subscription that lands at a later minute.
type pending struct {
	at    Minute
	units int
}

// entry is one subscription's state during a search.
type entry struct {
	sub          *Subscription
	expired      bool
	burst        int
	budget       int
	burstReset   Minute
	budgetReset  Minute
	burstRenewed int
	// budgetRenewed is what the budget window holds after a reset.
	budgetRenewed int
	future        int
	pending       []pending
}

func (e *entry) expiresAt() Minute {
	if e.sub.ExpiresAt == nil {
		return never
	}
	return *e.sub.ExpiresAt
}

func (e *entry) outstanding() int {
	total := 0
	for _, p := range e.pending {
		total += p.units
	}
	return total
}

func spendAt(r Request) Minute {
	if r.SpendAt == 0 {
		return r.At
	}
	return r.SpendAt
}

func reserveFor(w Window, r Request) int {
	if r.UseReserved {
		return 0
	}
	return w.Reserve
}

func eligible(e *entry, r Request) bool {
	return !e.sub.Disabled && max(r.At, spendAt(r)) < e.expiresAt() &&
		(r.AllowedIDs == nil || slices.Contains(r.AllowedIDs, e.sub.ID))
}

func fits(e *entry, r Request) bool {
	return eligible(e, r) && e.sub.AvailableAt <= r.At &&
		e.burst-reserveFor(e.sub.Burst, r) >= r.Units &&
		e.budget-reserveFor(e.sub.Budget, r) >= r.Units
}

type state []entry

func (s state) key(index int) string {
	b := strconv.AppendInt(nil, int64(index), 10)
	for _, e := range s {
		b = append(b, '|')
		for _, v := range [...]int64{int64(e.burst), int64(e.budget), int64(e.burstReset), int64(e.budgetReset)} {
			b = strconv.AppendInt(b, v, 10)
			b = append(b, ',')
		}
		for _, p := range e.pending {
			b = strconv.AppendInt(b, int64(p.at), 10)
			b = append(b, ':')
			b = strconv.AppendInt(b, int64(p.units), 10)
			b = append(b, ';')
		}
	}
	return string(b)
}

func (s state) pressure() float64 {
	total := 0.0
	for i := range s {
		if !s[i].expired {
			used := s[i].sub.Burst.Capacity - s[i].burst
			total += float64(used*used) / float64(s[i].sub.Burst.Capacity)
		}
	}
	return total
}

// commit places r on s[i]. Spend due later stays pending so that a reset in
// between does not refund it.
func (s state) commit(i int, r Request) state {
	next := slices.Clone(s)
	e := &next[i]
	if at := spendAt(r); at > r.At {
		e.pending = slices.Clone(e.pending)
		if j := slices.IndexFunc(e.pending, func(p pending) bool { return p.at == at }); j >= 0 {
			e.pending[j].units += r.Units
		} else {
			e.pending = append(e.pending, pending{at, r.Units})
			slices.SortStableFunc(e.pending, func(a, b pending) int { return cmp.Compare(a.at, b.at) })
		}
	}
	e.burst -= r.Units
	e.budget -= r.Units
	return next
}

func exposure(e *entry, from, to Minute) float64 {
	used := e.sub.Burst.Capacity - e.burst
	return float64(used*used) / float64(e.sub.Burst.Capacity) * float64(to-from) / float64(e.sub.Burst.Length)
}

// advance moves every subscription from one minute to another, applying
// resets, expirations and pending spend in event order, and scores the
// interval.
func (s state) advance(from, to, horizon Minute) (state, Score) {
	var score Score
	next := make(state, len(s))
	for i := range s {
		next[i] = s[i]
		e := &next[i]
		if e.expired {
			continue
		}
		e.pending = slices.Clone(e.pending)
		at := from
		expired := false
		for {
			event := min(e.burstReset, e.budgetReset, e.expiresAt())
			if len(e.pending) > 0 {
				event = min(event, e.pending[0].at)
			}
			if event > to {
				break
			}
			score.BurstExposure += exposure(e, at, event)
			if e.budgetReset == event || e.expiresAt() == event {
				wasted := max(0, e.budget+e.future+e.outstanding()+e.sub.Budget.Buffer)
				score.ExpiredBudgetUnits += wasted
				score.EarlyExpiryUnitMinutes += int64(wasted) * int64(horizon-event+1)
			}
			if e.expiresAt() == event {
				e.expired, e.burst, e.budget, e.pending = true, 0, 0, nil
				expired = true
				break
			}
			if e.burstReset == event {
				e.burst = e.burstRenewed - e.outstanding()
				e.burstReset += e.sub.Burst.Length
			}
			if e.budgetReset == event {
				e.budget = e.budgetRenewed - e.outstanding()
				e.budgetReset += e.sub.Budget.Length
			}
			e.pending = slices.DeleteFunc(e.pending, func(p pending) bool { return p.at == event })
			at = event
		}
		if !expired {
			score.BurstExposure += exposure(e, at, to)
		}
	}
	return next, score
}

// retryAt is the earliest minute r fits some subscription, following each
// one through at most four resets or outage ends; -1 when none does.
func retryAt(s state, r Request, now, horizon Minute) Minute {
	earliest := Minute(-1)
	for i := range s {
		if !eligible(&s[i], r) {
			continue
		}
		e, at := s[i], now
		for range 4 {
			probe := r
			probe.At = at
			if fits(&e, probe) {
				if earliest < 0 || at < earliest {
					earliest = at
				}
				break
			}
			nextAt := never
			if e.sub.AvailableAt > at {
				nextAt = e.sub.AvailableAt
			}
			if need := r.Units + reserveFor(e.sub.Burst, r); e.burst < need && e.burstRenewed >= need {
				nextAt = min(nextAt, e.burstReset)
			}
			if need := r.Units + reserveFor(e.sub.Budget, r); e.budget < need && e.budgetRenewed >= need {
				nextAt = min(nextAt, e.budgetReset)
			}
			if nextAt == never || nextAt >= e.expiresAt() {
				break
			}
			advanced, _ := state{e}.advance(at, nextAt, max(horizon, nextAt))
			e, at = advanced[0], nextAt
		}
	}
	return earliest
}

// comparePlans orders plans by their first differing step, with a blocked
// step last, so equal scores break ties deterministically.
func comparePlans(a, b []string) int {
	for i := range a {
		switch {
		case a[i] == b[i]:
			continue
		case a[i] == "":
			return 1
		case b[i] == "":
			return -1
		}
		return cmp.Compare(a[i], b[i])
	}
	return 0
}

type option struct {
	score Score
	plan  []string
}

var errSearchLimit = errors.New("plan: search limit exceeded; shorten the forecast or use the beam planner")

type search struct {
	requests  []Request
	horizon   Minute
	maxStates int
	beamWidth int
	memo      map[string]option
	visited   int
	pruned    bool
}

func (s *search) at(index int) Minute {
	if index == len(s.requests) {
		return s.horizon
	}
	return s.requests[index].At
}

// exact is memoized dynamic programming over the remaining requests.
func (s *search) exact(st state, index int, from Minute) (option, error) {
	key := st.key(index)
	if o, ok := s.memo[key]; ok {
		return o, nil
	}
	if s.visited++; s.visited > s.maxStates {
		return option{}, errSearchLimit
	}
	at := s.at(index)
	advanced, score := st.advance(from, at, s.horizon)
	if index == len(s.requests) {
		return option{score, []string{}}, nil
	}
	r := s.requests[index]
	var best *option
	for i := range advanced {
		if !fits(&advanced[i], r) {
			continue
		}
		next := advanced.commit(i, r)
		suffix, err := s.exact(next, index+1, at)
		if err != nil {
			return option{}, err
		}
		prefix := score
		prefix.AdmissionPressure = next.pressure()
		o := option{prefix.add(suffix.score), append([]string{advanced[i].sub.ID}, suffix.plan...)}
		if best == nil || CompareScores(o.score, best.score) < 0 {
			best = &o
		}
	}
	if best == nil {
		suffix, err := s.exact(advanced, index+1, at)
		if err != nil {
			return option{}, err
		}
		suffix.score.BlockedRequests++
		best = &option{score.add(suffix.score), append([]string{""}, suffix.plan...)}
	}
	s.memo[key] = *best
	return *best, nil
}

type node struct {
	state state
	option
	rank Score
}

// beam keeps the beamWidth best partial plans after each request, ranked by
// their score so far plus the cost of idling to the horizon.
func (s *search) beam(st state, start int, from Minute) (option, error) {
	frontier := []node{{state: st, option: option{plan: []string{}}}}
	for index := start; index < len(s.requests); index++ {
		r := s.requests[index]
		expanded := map[string]int{}
		var ranked []node
		for _, n := range frontier {
			advanced, score := n.state.advance(from, r.At, s.horizon)
			candidates := []int{}
			for i := range advanced {
				if fits(&advanced[i], r) {
					candidates = append(candidates, i)
				}
			}
			if len(candidates) == 0 {
				candidates = append(candidates, -1)
			}
			for _, i := range candidates {
				s.visited++
				next, prefix, id := advanced, score, ""
				if i >= 0 {
					next = advanced.commit(i, r)
					prefix.AdmissionPressure = next.pressure()
					id = advanced[i].sub.ID
				} else {
					prefix.BlockedRequests = 1
				}
				o := node{state: next, option: option{n.score.add(prefix), append(slices.Clone(n.plan), id)}}
				key := next.key(index + 1)
				j, seen := expanded[key]
				if !seen {
					expanded[key] = len(ranked)
					ranked = append(ranked, o)
					continue
				}
				c := CompareScores(o.score, ranked[j].score)
				if c < 0 || c == 0 && comparePlans(o.plan, ranked[j].plan) < 0 {
					ranked[j] = o
				}
			}
		}
		for i := range ranked {
			_, rest := ranked[i].state.advance(r.At, s.horizon, s.horizon)
			ranked[i].rank = ranked[i].score.add(rest)
		}
		slices.SortStableFunc(ranked, func(a, b node) int {
			return cmp.Or(CompareScores(a.rank, b.rank), comparePlans(a.plan, b.plan))
		})
		s.pruned = s.pruned || len(ranked) > s.beamWidth
		frontier = ranked[:min(len(ranked), s.beamWidth)]
		from = r.At
	}
	completed := make([]option, len(frontier))
	for i, n := range frontier {
		_, rest := n.state.advance(from, s.horizon, s.horizon)
		completed[i] = option{n.score.add(rest), n.plan}
	}
	slices.SortStableFunc(completed, func(a, b option) int {
		return cmp.Or(CompareScores(a.score, b.score), comparePlans(a.plan, b.plan))
	})
	return completed[0], nil
}

// Select chooses a subscription for the first request in.Requests, which
// arrives at in.Now, by planning every request in the forecast.
func Select(in Input) (Selection, error) {
	planner := cmp.Or(in.Planner, Exact)
	if planner != Exact && planner != Beam {
		return Selection{}, fmt.Errorf("plan: unknown planner %q", planner)
	}
	beamWidth := cmp.Or(in.BeamWidth, defaultBeamWidth)
	if beamWidth < 1 || beamWidth > maxBeamWidth {
		return Selection{}, fmt.Errorf("plan: beam width must be in 1..%d", maxBeamWidth)
	}
	maxStates := cmp.Or(in.MaxStates, defaultMaxStates)
	horizon := in.Horizon
	if horizon == 0 {
		horizon = in.Now + 1
		for i := range in.Subscriptions {
			end := in.Subscriptions[i].Budget.ResetAt
			if e := in.Subscriptions[i].ExpiresAt; e != nil {
				end = min(end, *e)
			}
			horizon = max(horizon, end)
		}
	}
	if err := validate(in.Now, horizon, in.Subscriptions, in.Requests, maxStates); err != nil {
		return Selection{}, err
	}
	for _, a := range in.Ledger.Agents {
		if !slices.ContainsFunc(in.Subscriptions, func(s Subscription) bool { return s.ID == a.SubscriptionID }) {
			return Selection{}, fmt.Errorf("plan: reservation for unknown subscription %q", a.SubscriptionID)
		}
	}

	subs := slices.Clone(in.Subscriptions)
	slices.SortFunc(subs, func(a, b Subscription) int { return cmp.Compare(a.ID, b.ID) })
	initial := make(state, len(subs))
	for i := range subs {
		sub := &subs[i]
		future, burst, budget := in.Ledger.ProjectedSpend(*sub)
		e := entry{sub: sub, burstReset: sub.Burst.ResetAt, budgetReset: sub.Budget.ResetAt, future: future,
			burstRenewed:  sub.Burst.Capacity - future - sub.Burst.Buffer,
			budgetRenewed: sub.Budget.Capacity - future - sub.Budget.Buffer}
		e.expired = sub.ExpiresAt != nil && *sub.ExpiresAt < in.Now
		if !e.expired {
			e.burst = sub.Burst.Remaining - burst - sub.Burst.Buffer
			e.budget = sub.Budget.Remaining - budget - sub.Budget.Buffer
		}
		initial[i] = e
	}

	s := &search{requests: in.Requests, horizon: horizon, maxStates: maxStates, beamWidth: beamWidth,
		memo: map[string]option{}}
	run := s.exact
	if planner == Beam {
		run = s.beam
	}
	first := in.Requests[0]
	current, resetScore := initial.advance(in.Now, in.Now, horizon)
	out := Selection{RetryAt: -1, Planner: planner, Candidates: []Candidate{}}
	var best *Candidate
	for i := range current {
		if !fits(&current[i], first) {
			continue
		}
		next := current.commit(i, first)
		suffix, err := run(next, 1, in.Now)
		if err != nil {
			return Selection{}, err
		}
		prefix := resetScore
		prefix.AdmissionPressure = next.pressure()
		out.Candidates = append(out.Candidates, Candidate{ID: current[i].sub.ID, Score: prefix.add(suffix.score),
			Plan: append([]string{current[i].sub.ID}, suffix.plan...)})
	}
	for i := range out.Candidates {
		if best == nil || CompareScores(out.Candidates[i].Score, best.Score) < 0 {
			best = &out.Candidates[i]
		}
	}
	if best != nil {
		out.SelectedID, out.Score, out.Plan = best.ID, best.Score, best.Plan
	} else {
		blocked, err := run(initial, 0, in.Now)
		if err != nil {
			return Selection{}, err
		}
		out.Score, out.Plan = blocked.score, blocked.plan
		out.RetryAt = retryAt(current, first, in.Now, horizon)
	}
	out.Projected = make([]Projected, len(current))
	for i := range current {
		e := &current[i]
		out.Projected[i] = Projected{ID: e.sub.ID, BurstRemaining: e.burst - reserveFor(e.sub.Burst, first),
			BudgetRemaining: e.budget - reserveFor(e.sub.Budget, first)}
	}
	out.ExploredStates = s.visited
	out.Optimal = planner == Exact || !s.pruned
	return out, nil
}

// validate rejects a planning problem the model does not cover. NewState and
// ApplySnapshot use it too, so a stored snapshot is always plannable.
func validate(now, horizon Minute, subs []Subscription, requests []Request, maxStates int) error {
	if now < 0 {
		return errors.New("plan: now must be >= 0")
	}
	if horizon <= now {
		return errors.New("plan: horizon must be after now")
	}
	if maxStates < 1 {
		return errors.New("plan: max states must be >= 1")
	}
	// The planner looks at most one budget window ahead.
	span := Minute(-1)
	ids := map[string]bool{}
	for i := range subs {
		s := &subs[i]
		if s.ID == "" || ids[s.ID] {
			return errors.New("plan: subscription ids must be unique and non-empty")
		}
		ids[s.ID] = true
		for _, w := range [...]struct {
			name string
			w    Window
		}{{"burst", s.Burst}, {"budget", s.Budget}} {
			if err := validateWindow(w.name, w.w, now); err != nil {
				return fmt.Errorf("plan: subscription %q: %w", s.ID, err)
			}
		}
		span = max(span, s.Budget.Length)
		end := s.Budget.ResetAt
		if s.ExpiresAt != nil {
			if *s.ExpiresAt < 0 {
				return fmt.Errorf("plan: subscription %q: expiry must be >= 0", s.ID)
			}
			end = min(end, *s.ExpiresAt)
		}
		if end > horizon {
			return fmt.Errorf("plan: horizon must cover subscription %q's next budget reset or expiry", s.ID)
		}
		if s.AvailableAt < 0 || s.AvailableAt > now+s.Budget.Length {
			return fmt.Errorf("plan: subscription %q: outage must end within one budget window", s.ID)
		}
	}
	if span >= 0 && horizon > now+span {
		return errors.New("plan: horizon cannot exceed one budget window")
	}
	if len(requests) == 0 || len(requests) > maxRequests {
		return fmt.Errorf("plan: provide 1..%d requests", maxRequests)
	}
	previous := now
	for _, r := range requests {
		switch {
		case r.At < previous:
			return errors.New("plan: requests must be in time order from now")
		case r.At >= horizon:
			return errors.New("plan: requests must arrive before the horizon")
		case r.Units < 1:
			return errors.New("plan: request units must be >= 1")
		case r.SpendAt != 0 && r.SpendAt < r.At:
			return errors.New("plan: a request cannot spend before it arrives")
		case span >= 0 && spendAt(r) > now+span:
			return errors.New("plan: expected spend is more than one budget window away")
		}
		for _, id := range r.AllowedIDs {
			if !ids[id] {
				return fmt.Errorf("plan: unknown allowed subscription %q", id)
			}
		}
		previous = r.At
	}
	if requests[0].At != now {
		return errors.New("plan: the first request must arrive now")
	}
	return nil
}

func validateWindow(name string, w Window, now Minute) error {
	switch {
	case w.Length < 1:
		return fmt.Errorf("%s length must be >= 1", name)
	case w.Capacity < 1 || w.Capacity > maxCapacity:
		return fmt.Errorf("%s capacity must be in 1..%d", name, maxCapacity)
	case w.Remaining < 0 || w.Remaining > w.Capacity:
		return fmt.Errorf("%s remaining must be in 0..capacity", name)
	case w.ResetAt < now || w.ResetAt > now+w.Length:
		return fmt.Errorf("%s reset must be within one window of now", name)
	case w.Buffer < 0 || w.Buffer >= w.Capacity:
		return fmt.Errorf("%s buffer must be in 0..capacity-1", name)
	case w.Reserve < 0 || w.Reserve > w.Capacity-w.Buffer:
		return fmt.Errorf("%s reserve and buffer exceed capacity", name)
	}
	return nil
}

package place

import "time"

// Keepalive routes a keep-alive ping. A ping only keeps a cache warm where
// letting it cool would not move the session, so it is served, and counted
// like any request, only as M0 on an account M3 would keep: bound, a
// candidate, hot, placeable and in the best placeable tier, and never on a
// Credit window, whose allowance is real spend kept for real turns. When
// nothing is placeable no account is better, so the tier overflow serves
// will do. Otherwise it is declined and the ledger is left as it was: a ping
// never places, moves or extends a binding. It returns the serving
// candidate, or -1 and the reason.
func (p *Placer) Keepalive(now time.Time, req Request, cands []Candidate) (int, Decline) {
	now, view, j, s, reason := p.keepalive(now, req, cands)
	if reason != DeclineNone {
		return -1, reason
	}
	s.cacheTTL = max(s.cacheTTL, p.cacheTTL(req))
	p.minTTL = min(p.minTTL, s.cacheTTL)
	p.touch(s)
	p.serve(&view[j], s, now)
	return view[j].i, DeclineNone
}

// CheckKeepalive answers whether Keepalive would serve a ping now, and why
// not, without sending one: it serves, touches, places and moves nothing, so
// asking first leaves the next real turn routing exactly as before.
func (p *Placer) CheckKeepalive(now time.Time, req Request, cands []Candidate) Decline {
	_, _, _, _, reason := p.keepalive(now, req, cands)
	return reason
}

// keepalive is the decision Keepalive and CheckKeepalive share. Like any
// request it advances the clock, expires idle bindings and refreshes account
// state from the readings; it changes no binding.
func (p *Placer) keepalive(now time.Time, req Request, cands []Candidate) (time.Time, []cand, int, *session, Decline) {
	now, _, best, view, byID := p.prepare(now, req, cands)
	if req.Session == "" {
		return now, view, -1, nil, DeclineUnbound
	}
	s, ok := p.sessions[sessionKey{req.Scope, req.Session}]
	if !ok {
		return now, view, -1, nil, DeclineUnbound
	}
	j, bound := byID[s.account]
	if !bound {
		if a, ok := p.accounts[s.account]; ok && a.credit {
			return now, view, -1, nil, DeclineCredit
		}
		return now, view, -1, nil, DeclineUnavailable
	}
	c := &view[j]
	switch {
	case c.acc.credit:
		return now, view, -1, nil, DeclineCredit
	case c.exhausted:
		// The next real turn moves the session (M1); a ping would only spend
		// a refusal.
		return now, view, -1, nil, DeclineExhausted
	case !p.hot(s, now):
		return now, view, -1, nil, DeclineCold
	case best >= 0 && c.acc.drain:
		return now, view, -1, nil, DeclineDraining
	case best >= 0 && !c.placeable:
		return now, view, -1, nil, DeclineOverTarget
	case best >= 0 && c.c.Tier != best, best < 0 && c.c.Tier != p.overflowTier(view):
		return now, view, -1, nil, DeclineMove
	}
	return now, view, j, s, DeclineNone
}

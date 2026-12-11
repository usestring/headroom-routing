package place

import (
	"container/list"
	"crypto/sha256"
	"encoding/binary"
	"math"
	"slices"
	"time"
)

// sessionKey is a session id within its scope and partition.
type sessionKey struct{ scope, partition, id string }

type session struct {
	key     sessionKey
	account string
	// elem and selem are the session's places in the global and scope LRUs.
	elem, selem *list.Element
	// n is the decayed request count at t, and count the requests since
	// started.
	n       float64
	t       time.Time
	started time.Time
	count   int
	// cacheTTL is the longest prompt-cache lifetime the session asked for, 0
	// for none.
	cacheTTL time.Duration
	// class is the account's class when the session took it, and prevClass
	// prev's: each gives its cache a lifetime (Params.ClassCacheTTL).
	class, prevClass string
	// prev is the account the session was bound to before a move no result
	// has confirmed yet (see Settle), "" when none is pending.
	prev string
	// cacheAt is when the session was last served where its cache is: its
	// account, or prev while a move is unconfirmed. Zero falls back to t.
	cacheAt time.Time
	// bound is when the session took its account.
	bound time.Time
}

// pendingKey finds a session's unconfirmed move from a result, which names
// the session and the account but not the scope or partition (see Settle).
type pendingKey struct{ id, account string }

// hot reports whether s's prompt cache is still alive at now.
func (p *Placer) hot(s *session, now time.Time) bool {
	return now.Sub(s.t) < p.lifetime(s.cacheTTL, s.class)
}

// lifetime is the cache lifetime of a session that asked for ttl on an
// account of class.
func (p *Placer) lifetime(ttl time.Duration, class string) time.Duration {
	if v, ok := p.p.ClassCacheTTL[class]; ok {
		return max(ttl, v)
	}
	return max(ttl, p.p.CacheTTL)
}

// cacheHome is the account s's cache is on (prev while a move is
// unconfirmed) and whether that cache is still warm.
func (p *Placer) cacheHome(s *session, now time.Time) (string, bool) {
	from, class := s.account, s.class
	if s.prev != "" {
		from, class = s.prev, s.prevClass
	}
	at := s.cacheAt
	if at.IsZero() {
		at = s.t
	}
	return from, now.Sub(at) < p.lifetime(s.cacheTTL, class)
}

// insert adds s to the ledger, at the front of its LRUs or the back.
func (p *Placer) insert(s *session, front bool) {
	sl := p.scopes[s.key.scope]
	if sl == nil {
		sl = list.New()
		p.scopes[s.key.scope] = sl
	}
	if front {
		s.elem, s.selem = p.lru.PushFront(s), sl.PushFront(s)
	} else {
		s.elem, s.selem = p.lru.PushBack(s), sl.PushBack(s)
	}
	p.sessions[s.key] = s
}

func (p *Placer) touch(s *session) {
	p.lru.MoveToFront(s.elem)
	p.scopes[s.key.scope].MoveToFront(s.selem)
}

// unbind removes s from its account's committed burn.
func (p *Placer) unbind(s *session, now time.Time) {
	if a, ok := p.accounts[s.account]; ok {
		p.addMass(a, -p.decay(s.n, s.t, now), now)
	}
}

// unpend forgets s's unconfirmed move, if any.
func (p *Placer) unpend(s *session) {
	k := pendingKey{s.key.id, s.account}
	if p.pending[k] == s {
		delete(p.pending, k)
	}
}

// drop removes s from the ledger. A session that sent two or more requests
// teaches its scope's prior rate.
func (p *Placer) drop(s *session, now time.Time) {
	p.unpend(s)
	p.unbind(s, now)
	if s.count >= 2 && !s.started.IsZero() {
		life := math.Max(s.t.Sub(s.started).Hours(), p.p.Tau.Hours())
		p.prior[s.key.scope] = 0.9*p.priorRate(s.key.scope) + 0.1*float64(s.count)/life
	}
	p.lru.Remove(s.elem)
	if sl := p.scopes[s.key.scope]; sl != nil {
		sl.Remove(s.selem)
		if sl.Len() == 0 {
			delete(p.scopes, s.key.scope)
		}
	}
	delete(p.sessions, s.key)
}

// expire drops bindings idle past SessionTTL. One whose cache is still hot
// is kept past it, so expiry never causes a warm migration. The LRU keeps
// the stalest at the back, so this is amortized O(1) per request.
func (p *Placer) expire(now time.Time) {
	for e := p.lru.Back(); e != nil; e = p.lru.Back() {
		s := e.Value.(*session)
		if now.Sub(s.t) < p.p.SessionTTL || p.hot(s, now) {
			return
		}
		p.drop(s, now)
	}
}

// admit makes room for a new session of scope and reports whether it may be
// tracked. Only cold sessions are evicted, so neither a full ledger nor
// another scope's burst of new sessions causes a warm migration.
func (p *Placer) admit(scope string, now time.Time) bool {
	if sl := p.scopes[scope]; sl != nil && sl.Len() >= p.p.ScopeSessions && !p.evictCold(sl, now) {
		return false
	}
	return p.lru.Len() < p.p.Sessions || p.evictCold(p.lru, now)
}

// evictCold drops the stalest cold session in l and reports whether it found
// one. Cache lifetimes differ by class and request, so a cold session can
// sit nearer the front than a hot one. The scan walks from the back, stops
// once sessions are too recent to be cold under any lifetime, and steps over
// at most EvictScan hot ones.
func (p *Placer) evictCold(l *list.List, now time.Time) bool {
	for e, n := l.Back(), 0; e != nil && n <= p.p.EvictScan; e, n = e.Prev(), n+1 {
		s := e.Value.(*session)
		if now.Sub(s.t) < p.minTTL {
			return false
		}
		if !p.hot(s, now) {
			p.drop(s, now)
			return true
		}
	}
	return false
}

// recentSet is a fixed-size approximate set of session hashes seen in the
// last one to two rotation periods: two bitsets, rotated every period. A
// false positive only gives a new session its hashed account instead of a
// paced one, which costs no cache.
type recentSet struct {
	cur, prev *[1024]uint64
	rotateAt  time.Time
}

func (s *recentSet) rotate(now time.Time, period time.Duration) {
	if s.cur == nil {
		s.cur, s.prev, s.rotateAt = new([1024]uint64), new([1024]uint64), now.Add(period)
	}
	if now.Before(s.rotateAt) {
		return
	}
	s.prev, s.cur = s.cur, s.prev
	*s.cur = [1024]uint64{}
	if now.Sub(s.rotateAt) >= period { // idle past two periods: forget all
		*s.prev = [1024]uint64{}
	}
	s.rotateAt = now.Add(period)
}

func (s *recentSet) add(h uint64)      { s.cur[h>>6&1023] |= 1 << (h & 63) }
func (s *recentSet) has(h uint64) bool { return (s.cur[h>>6&1023]|s.prev[h>>6&1023])&(1<<(h&63)) != 0 }

// keyHash hashes a session key, then an account id, under HashSeed: the
// seed, then scope, partition, id and account, each followed by a zero byte.
// An empty partition is left out, so sessions with none hash as before
// partitions existed. It is stable across processes that share the seed.
func (p *Placer) keyHash(key sessionKey, account string) uint64 {
	h := sha256.New()
	h.Write(p.seed)
	for i, part := range [...]string{key.scope, key.partition, key.id, account} {
		if i == 1 && part == "" {
			continue
		}
		h.Write([]byte(part))
		h.Write([]byte{0})
	}
	var sum [sha256.Size]byte
	return binary.BigEndian.Uint64(h.Sum(sum[:0]))
}

// stick picks the account for a session the ledger cannot hold. It hashes the
// session onto the placeable accounts of the best tier (or, when none is
// placeable, the tier overflow serves), so its requests keep one account and
// cache for as long as that set holds. Rendezvous hashing moves only the
// sessions of an account that leaves the set.
func (p *Placer) stick(key sessionKey, view []cand, best int) int {
	tier := best
	if tier < 0 {
		tier = p.overflowTier(view)
	}
	pick, top := 0, uint64(0)
	for j := range view {
		c := &view[j]
		if c.c.Tier != tier || best >= 0 && !c.placeable || c.exhausted {
			continue
		}
		if v := p.keyHash(key, c.c.ID); v >= top {
			pick, top = j, v
		}
	}
	return pick
}

// Settle records the result of a request of session on account. A binding
// moves when the request is routed, before the new account has served, so a
// result settles it: success confirms the move, and failure puts the session
// back on the account it last served on. When every attempt of a request
// fails, the session keeps its old account and cache instead of ending on
// the last account tried.
//
// A result names the session id alone, not its scope or partition, so
// Settle takes the latest unconfirmed move of that id to account. Of two
// sessions sharing an id that move to one account, the earlier stays
// unconfirmed until it moves again.
func (p *Placer) Settle(now time.Time, session, account string, ok bool) {
	if session == "" {
		return
	}
	k := pendingKey{session, account}
	s, found := p.pending[k]
	if !found {
		return
	}
	delete(p.pending, k)
	prev, prevClass := s.prev, s.prevClass
	s.prev, s.prevClass = "", ""
	if ok && s.account == account {
		s.cacheAt = p.tick(now) // the new account served: the cache is there
	}
	if ok || s.account != account {
		return
	}
	a, known := p.accounts[prev]
	if !known {
		return
	}
	now = p.tick(now)
	p.unbind(s, now)
	s.account, s.class, s.bound = prev, prevClass, now
	p.addMass(a, p.decay(s.n, s.t, now), now)
}

// Forget drops an account's state, learned capacity included, and every
// binding to it: the account was removed, a hard reason (M1).
func (p *Placer) Forget(account string, now time.Time) {
	now = p.tick(now)
	for e := p.lru.Front(); e != nil; {
		next := e.Next()
		if s := e.Value.(*session); s.account == account {
			p.drop(s, now)
		} else if s.prev == account {
			s.prev, s.prevClass = "", "" // nothing to go back to
		}
		e = next
	}
	delete(p.accounts, account)
}

// Lookup returns the binding of a session in scope and partition, if the
// ledger holds it. A caller that admits a request only on some accounts refuses it when the
// session is bound to another, rather than moving it off its cache, and
// otherwise routes it among the accounts it allows.
func (p *Placer) Lookup(scope, partition, session string) (Binding, bool) {
	s, ok := p.sessions[sessionKey{scope, partition, session}]
	if !ok {
		return Binding{}, false
	}
	return p.binding(s), true
}

func (p *Placer) binding(s *session) Binding {
	return Binding{Scope: s.key.scope, Partition: s.key.partition, Session: s.key.id, Account: s.account,
		Class: s.class, Requests: s.n, Count: s.count, LastUsed: s.t, Started: s.started, Bound: s.bound,
		CacheAt: s.cacheAt, CacheTTL: s.cacheTTL, Previous: s.prev, PreviousClass: s.prevClass}
}

// Bindings returns every session in the ledger, most recently used first.
func (p *Placer) Bindings() []Binding {
	out := make([]Binding, 0, p.lru.Len())
	for e := p.lru.Front(); e != nil; e = e.Next() {
		out = append(out, p.binding(e.Value.(*session)))
	}
	return out
}

// Restore puts bindings back in the ledger and reports how many it took.
//
// A session the ledger does not hold joins bound to its account, if its
// cache is still hot at now and there is room; the most recent are taken
// first, and its Requests count toward the account's committed burn. A
// binding with a Previous account is restored there: its move was never
// confirmed. A session the ledger holds moves to the binding's account only
// when the binding was bound later, keeping this ledger's request count, so
// a stale copy cannot undo a newer move. Replicas sharing a ledger pass
// Requests as zero for bindings another replica reports the burn of.
func (p *Placer) Restore(bs []Binding, now time.Time) int {
	now = p.tick(now)
	bs = slices.Clone(bs)
	slices.SortStableFunc(bs, func(a, b Binding) int { return b.LastUsed.Compare(a.LastUsed) })
	n := 0
	for _, b := range bs {
		acct, class := b.boundTo()
		if acct == "" || b.Session == "" || !validBinding(b) {
			continue
		}
		key := sessionKey{b.Scope, b.Partition, b.Session}
		ttl := b.CacheTTL
		if s, ok := p.sessions[key]; ok {
			if s.account == acct || !b.Bound.After(s.bound) {
				continue
			}
			p.unpend(s)
			p.unbind(s, now)
			s.prev, s.prevClass = "", ""
			s.account, s.class, s.bound = acct, class, b.Bound
			// The binding's holder served it there; this ledger's last serve
			// was on the account the session has left.
			s.cacheAt = b.LastUsed
			s.cacheTTL = max(s.cacheTTL, ttl)
			p.addMass(p.known(acct), p.decay(s.n, s.t, now), now)
			n++
			continue
		}
		started := b.Started
		if started.IsZero() {
			started = b.LastUsed
		}
		s := &session{key: key, account: acct, class: class, n: b.Requests, t: b.LastUsed, started: started,
			count: b.Count, cacheTTL: ttl, bound: b.Bound, cacheAt: b.CacheAt}
		if b.Previous != "" {
			s.cacheAt = time.Time{}
		}
		if !p.hot(s, now) {
			continue
		}
		if sl := p.scopes[b.Scope]; p.lru.Len() >= p.p.Sessions || sl != nil && sl.Len() >= p.p.ScopeSessions {
			continue
		}
		// The most recent come first, so pushing to the back keeps the LRU's
		// front the most recently used.
		p.insert(s, false)
		p.addMass(p.known(acct), p.decay(s.n, s.t, now), now)
		n++
	}
	return n
}

// Adopt takes b, another replica's binding read for the request at hand,
// into the ledger and reports whether it changed the ledger. Restore is for
// a bulk reload; Adopt is for one binding at a time.
//
// A session the ledger does not hold joins bound to b's account at the front
// of the LRU, as the request about to be routed makes it the most recent, if
// its cache is still hot at now and there is room. It starts with no request
// count, since each replica reports the burn it serves (RemoteLoad) and the
// shared count would be counted twice, and with no cache time of its own, so
// its cache is measured from LastUsed. A session the ledger holds moves to
// b's account only when b was bound later, keeping this ledger's request
// count. An account the Placer has not seen is created under b.Class. A
// binding with a Previous account is taken as bound there, under
// PreviousClass: its move was never confirmed.
func (p *Placer) Adopt(b Binding, now time.Time) bool {
	now = p.tick(now)
	acct, class := b.boundTo()
	if acct == "" || b.Session == "" || !validBinding(b) {
		return false
	}
	ttl := b.CacheTTL
	key := sessionKey{b.Scope, b.Partition, b.Session}
	if s, ok := p.sessions[key]; ok {
		if s.account == acct || !b.Bound.After(s.bound) {
			return false
		}
		p.unpend(s)
		p.unbind(s, now)
		s.prev, s.prevClass = "", ""
		s.account, s.class, s.bound = acct, class, b.Bound
		// The binding's holder served it there; this ledger's last serve was
		// on the account the session has left.
		s.cacheAt = b.LastUsed
		s.cacheTTL = max(s.cacheTTL, ttl)
		a, known := p.accounts[acct]
		if !known {
			a = p.acct(acct, class, now)
		}
		p.addMass(a, p.decay(s.n, s.t, now), now)
		return true
	}
	s := &session{key: key, account: acct, class: class, t: b.LastUsed, started: b.Started, cacheTTL: ttl,
		bound: b.Bound}
	if !p.hot(s, now) {
		return false
	}
	if sl := p.scopes[b.Scope]; p.lru.Len() >= p.p.Sessions || sl != nil && sl.Len() >= p.p.ScopeSessions {
		return false
	}
	p.insert(s, true)
	return true
}

// boundTo is the account, and its class, a binding is restored or adopted
// on: Previous when a move is unconfirmed.
func (b Binding) boundTo() (string, string) {
	if b.Previous != "" {
		return b.Previous, b.PreviousClass
	}
	return b.Account, b.Class
}

// known returns account id, creating it as present from the start.
func (p *Placer) known(id string) *account {
	a, ok := p.accounts[id]
	if !ok {
		a = &account{id: id, learn: map[string]*learner{}}
		p.accounts[id] = a
	}
	return a
}

func validBinding(b Binding) bool {
	return !math.IsNaN(b.Requests) && !math.IsInf(b.Requests, 0) && b.Requests >= 0 && b.Count >= 0 &&
		b.CacheTTL >= 0 && !b.LastUsed.IsZero()
}

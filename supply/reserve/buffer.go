package reserve

import "time"

// An activation runs from the first buffer request on an account. It ends
// when it has run buf.Expiry, which starts a rest of buf.Rest, or when the
// caller's normal capacity returns (End), which starts none. Each class may
// use Requests requests and Tokens tokens of one activation.
//
// An expired activation ends when the state is next settled: by Allow, Serve
// or Active. Its rest runs from then, so the caller settles the state it
// stores, through those methods, rather than copying it.

// settle ends an activation that has run buf.Expiry, starting its rest.
func (b *BufferState) settle(buf Buffer, now time.Time) {
	if !b.Started.IsZero() && now.Sub(b.Started) >= buf.Expiry {
		b.Started, b.RestUntil = time.Time{}, now.Add(buf.Rest)
	}
}

// Allow reports whether the account may serve one more buffer request for
// class c, settling the state first. A nil state is an account that never
// borrowed.
func (b *BufferState) Allow(c BufferClass, buf Buffer, now time.Time) bool {
	if c.Requests <= 0 || c.Tokens <= 0 {
		return false
	}
	if b == nil {
		return true
	}
	b.settle(buf, now)
	if b.Started.IsZero() {
		return !now.Before(b.RestUntil)
	}
	return b.Requests[c.Name] < c.Requests && b.Tokens[c.Name] < c.Tokens
}

// Serve counts one buffer request for class, starting an activation when
// none is running.
func (b *BufferState) Serve(class string, buf Buffer, now time.Time) {
	b.settle(buf, now)
	if b.Started.IsZero() {
		b.Started, b.Requests, b.Tokens = now, map[string]int{}, map[string]int64{}
	}
	b.Requests[class]++
}

// AddTokens adds n tokens to class's use of the running activation, once
// class has served a request in it.
func (b *BufferState) AddTokens(class string, n int64) {
	if b.Started.IsZero() {
		return
	}
	if _, ok := b.Requests[class]; ok {
		b.Tokens[class] += n
	}
}

// End ends the running activation because normal capacity is back. No rest
// follows: the buffer was not used up.
func (b *BufferState) End() {
	b.Started = time.Time{}
}

// Active reports whether an activation is running at now, settling the
// state first.
func (b *BufferState) Active(buf Buffer, now time.Time) bool {
	if b == nil {
		return false
	}
	b.settle(buf, now)
	return !b.Started.IsZero()
}

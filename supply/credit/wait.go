package credit

import "time"

// ExhaustedWait is how long a key refused for running out of credit sits
// out. A refusal that names a wait longer than recheck, such as a date its
// access returns, is believed. Otherwise a key whose allowance refreshes
// later than recheck from now waits for the refresh, since nothing frees it
// sooner. Anything else rechecks after recheck, since its owner may top it up
// at any time.
//
// retryAfter is the wait the refusal named, 0 or less for none; refresh is
// when the key's allowance next refreshes, zero when not known.
func ExhaustedWait(retryAfter time.Duration, refresh time.Time, recheck time.Duration, now time.Time) time.Duration {
	if retryAfter > recheck {
		return retryAfter
	}
	if !refresh.IsZero() && refresh.After(now.Add(recheck)) {
		return refresh.Sub(now)
	}
	return recheck
}

// Package budget caps what each consumer may draw from a pool while the pool
// runs short, and releases quota that would otherwise expire unused to the
// consumers held at their caps.
//
// Use is counted in account-windows: the list-price cost a consumer was
// served divided by the window value of its cost class (forecast.WindowValueFit),
// over sliding spans. Caps apply only while the pool's forecast run-out is
// near or its burst headroom is low. A request that starts a session is
// refused earlier than one that continues a session, so running work finishes
// first.
//
// The expiring spare is the outdating formula for perishable stock issued
// oldest first. With lots i sorted soonest reset first, each holding A_i
// account-windows that reset in h_i,
//
//	S_k = A_1 + ... + A_k
//	E   = max over k of (S_k - D_tau(h_k))+
//
// where D_tau(h) is the pool's demand over h hours at quantile tau. E is what
// expires unused if demand is served soonest reset first. It is shared among
// consumers at a cap by max-min water-filling. Refresh computes both, with
// hysteresis on the release.
//
// A Spare's Mode and Rule say how the release changes the caps. Under
// SpareRaise a consumer at a cap is checked on Raise of its caps, and a
// request only the raise allows is served from Seats, the accounts whose
// quota would reset unused. Under SpareSuspend, Lifts lifts every cap while
// the spare is large enough. WouldEnforce says whether either rule would
// leave the caps binding, for a shadow mode to export.
package budget

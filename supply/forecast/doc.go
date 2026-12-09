// Package forecast predicts how much of a quota window will be used before its
// reset, from the window's hourly history: how much an account's owner will
// use outside the supplier (so the rest can be lent), and when an account or
// a pool runs out.
//
// The unit throughout is the hourly increment of a window's utilization: 0.01
// is 1% of the window used in that hour. A Model fits a Series of increments
// and predicts the next hours. Predict turns a fit into quantiles of
// cumulative use from the model's own past errors, so an interval is as wide
// as that series' forecasts have been wrong.
//
// The package knows nothing about accounts or routing. Callers build the
// series and read the results.
//
// Status: types only. See docs/design/go-consolidation.md.
package forecast

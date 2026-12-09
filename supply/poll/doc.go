// Package poll schedules quota reads. An account in use is read often, an
// idle one less, a dormant one about hourly so the forecast never counts
// capacity it cannot see, and one cooling down after a refusal often enough
// to see quota return early. Failures back off; requested polls are spread so
// a burst across accounts does not fire in step.
//
// Status: types only. See docs/design/go-consolidation.md.
package poll

// Package poll schedules quota reads. An account in use is read often, an
// idle one less, a dormant one about hourly so the forecast never counts
// capacity it cannot see, and one cooling down after a refusal often enough
// to see quota return early. Failures back off; requested polls are spread so
// a burst across accounts does not fire in step.
//
// The caller does the reading and keeps each account's next read time. When
// it dispatches a read it takes the jitter for the read after it with Draw,
// in dispatch order, and when the read ends Next gives the next read time.
// Soon places a read asked for out of schedule, and Due holds the minimum gap
// and the cooling bound when the caller picks the accounts to read. With a
// seeded Rand and reads dispatched in a fixed order, one seed gives one
// schedule however the reads finish.
package poll

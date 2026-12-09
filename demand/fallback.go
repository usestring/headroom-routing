package demand

// CanFallback is whether an attempt that ended in a may move on to stage.
// Only a failure of the credential moves on: a rate limit or a refusal is a
// property of where the work ran, so another destination may serve it, while
// work that failed for its own reasons fails the same everywhere and a retry
// only multiplies its cost. An attempt that started work moves on only to a
// stage that can Resume it, since anything else would repeat that work.
func CanFallback(a Attempt, stage Stage) bool {
	if a.Failure != FailureRateLimited && a.Failure != FailureRefused {
		return false
	}
	return !a.StartedWork || stage.Resume
}

package plan

import "math"

// scoreTolerance absorbs floating-point summation order in the two
// fractional score fields.
const scoreTolerance = 1e-9

// CompareScores orders scores lexicographically by field: -1 when a is
// better (lower), 1 when b is, 0 when they tie.
func CompareScores(a, b Score) int {
	for _, c := range [...]int{
		compareExact(int64(a.BlockedRequests), int64(b.BlockedRequests)),
		compareExact(int64(a.ExpiredBudgetUnits), int64(b.ExpiredBudgetUnits)),
		compareExact(a.EarlyExpiryUnitMinutes, b.EarlyExpiryUnitMinutes),
		compareNear(a.BurstExposure, b.BurstExposure),
		compareNear(a.AdmissionPressure, b.AdmissionPressure),
	} {
		if c != 0 {
			return c
		}
	}
	return 0
}

func compareExact(a, b int64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func compareNear(a, b float64) int {
	if math.Abs(a-b) <= scoreTolerance {
		return 0
	}
	if a < b {
		return -1
	}
	return 1
}

func (s Score) add(o Score) Score {
	return Score{
		BlockedRequests:        s.BlockedRequests + o.BlockedRequests,
		ExpiredBudgetUnits:     s.ExpiredBudgetUnits + o.ExpiredBudgetUnits,
		EarlyExpiryUnitMinutes: s.EarlyExpiryUnitMinutes + o.EarlyExpiryUnitMinutes,
		BurstExposure:          s.BurstExposure + o.BurstExposure,
		AdmissionPressure:      s.AdmissionPressure + o.AdmissionPressure,
	}
}

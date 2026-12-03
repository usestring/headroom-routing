package headroom

import (
	"cmp"
	"slices"
)

// Rank returns the IDs of usable accounts, ordered by descending score.
// Account ID breaks score ties so repeated decisions use the same ordering.
func Rank(standings map[string]Standing) []string {
	ids := make([]string, 0, len(standings))
	for id, standing := range standings {
		if standing.Usable {
			ids = append(ids, id)
		}
	}
	slices.SortFunc(ids, func(a, b string) int {
		return cmp.Or(cmp.Compare(standings[b].Score, standings[a].Score), cmp.Compare(a, b))
	})
	return ids
}

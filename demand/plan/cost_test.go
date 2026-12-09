package plan

import (
	"encoding/json"
	"testing"
)

func TestCostFixtures(t *testing.T) {
	f := readFixture[struct {
		Name    string
		History []int
		Options EstimateOptions
		Want    json.RawMessage
	}](t, "cost.json")
	for _, c := range f.Cases {
		got, err := EstimateUnits(c.History, c.Options)
		if msg, ok := wantError(c.Want); ok {
			if err == nil {
				t.Errorf("%s: accepted what the reference rejects: %s", c.Name, msg)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", c.Name, err)
			continue
		}
		if want := decode[Estimate](t, c.Want); got != want {
			t.Errorf("%s: %+v, want %+v", c.Name, got, want)
		}
	}
}

func TestEstimateUnitsKeepsHistoryOrder(t *testing.T) {
	history := []int{10, 2, 9, 4, 5}
	if _, err := EstimateUnits(history, EstimateOptions{}); err != nil {
		t.Fatal(err)
	}
	if history[0] != 10 || history[1] != 2 {
		t.Fatalf("history reordered: %v", history)
	}
}

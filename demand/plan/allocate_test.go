package plan

import (
	"encoding/json"
	"reflect"
	"testing"
)

type jsState struct {
	Subscriptions               []jsSub
	Ledger                      jsLedger
	ObservedAt, LastAllocatedAt Minute
	Revision                    int64
}

func stateDiff(got State, want jsState, l lengths) string {
	w := State{Subscriptions: subs(want.Subscriptions, l), Ledger: want.Ledger.plan(), ObservedAt: want.ObservedAt,
		LastAllocatedAt: want.LastAllocatedAt, Revision: want.Revision}
	ledgerOK := sameLedger(got.Ledger, w.Ledger)
	got.Ledger, w.Ledger = Ledger{}, Ledger{}
	if !ledgerOK || !reflect.DeepEqual(got, w) {
		return "state differs"
	}
	return ""
}

// allocationOp applies one fixture step to s and returns the new state and,
// for allocate, the result.
func allocationOp(t *testing.T, s State, op string, in json.RawMessage, l lengths) (State, *Result, error) {
	t.Helper()
	switch op {
	case "create":
		c := decode[struct {
			Subscriptions []jsSub
			Ledger        jsLedger
			ObservedAt    Minute
		}](t, in)
		next, err := NewState(subs(c.Subscriptions, l), c.Ledger.plan(), c.ObservedAt)
		return next, nil, err
	case "allocate":
		a := decode[struct {
			Allocation
			UseReservedCapacity bool
			Forecast            []jsRequest
		}](t, in)
		a.Allocation.UseReserved = a.UseReservedCapacity
		for _, r := range a.Forecast {
			a.Allocation.Forecast = append(a.Allocation.Forecast, r.plan())
		}
		r, err := Allocate(s, a.Allocation)
		return r.State, &r, err
	case "snapshot":
		n := decode[struct {
			Subscriptions    []jsSub
			ObservedAt       Minute
			ExpectedRevision int64
			IncludedCharges  struct{ Session, Weekly []string }
		}](t, in)
		next, err := ApplySnapshot(s, Snapshot{Subscriptions: subs(n.Subscriptions, l), ObservedAt: n.ObservedAt,
			ExpectedRevision: n.ExpectedRevision, BurstCharges: n.IncludedCharges.Session,
			BudgetCharges: n.IncludedCharges.Weekly})
		return next, nil, err
	case "recordSpend", "complete":
		// A caller commits its own ledger write through the same
		// compare-and-swap as an allocation.
		ledger, err := ledgerOp(t, s.Ledger, op, in)
		s.Ledger, s.Revision = ledger, s.Revision+1
		return s, nil, err
	}
	t.Fatalf("unknown allocation op %q", op)
	return s, nil, nil
}

func TestAllocationFixtures(t *testing.T) {
	f := readFixture[stepCase](t, "allocation.json")
	for _, c := range f.Cases {
		t.Run(c.Name, func(t *testing.T) {
			var s State
			for i, st := range c.Steps {
				next, result, err := allocationOp(t, s, st.Op, st.Input, f.lengths)
				if msg, ok := wantError(st.Want); ok {
					if err == nil {
						t.Fatalf("step %d %s: accepted what the reference rejects: %s", i, st.Op, msg)
					}
					continue
				}
				if err != nil {
					t.Fatalf("step %d %s: %v", i, st.Op, err)
				}
				want := decode[struct {
					Status     Status
					SelectedID *string
					Decision   *jsSelection
					State      jsState
				}](t, st.Want)
				if d := stateDiff(next, want.State, f.lengths); d != "" {
					t.Fatalf("step %d %s: %s\n got %+v\nwant %+v", i, st.Op, d, next, want.State)
				}
				if result != nil {
					wantID := ""
					if want.SelectedID != nil {
						wantID = *want.SelectedID
					}
					if result.Status != want.Status || result.SelectedID != wantID {
						t.Fatalf("step %d: %s %q, want %s %q", i, result.Status, result.SelectedID, want.Status, wantID)
					}
					if (result.Decision == nil) != (want.Decision == nil) {
						t.Fatalf("step %d: decision %v, want %v", i, result.Decision, want.Decision)
					}
					if want.Decision != nil {
						if d := selectionDiff(*result.Decision, *want.Decision); d != "" {
							t.Fatalf("step %d: decision: %s", i, d)
						}
					}
				}
				s = next
			}
		})
	}
}

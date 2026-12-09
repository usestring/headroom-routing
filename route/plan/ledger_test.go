package plan

import (
	"encoding/json"
	"testing"
)

type step struct {
	Op    string
	Input json.RawMessage
	Want  json.RawMessage
}

type stepCase struct {
	Name  string
	Steps []step
}

// ledgerOp applies one fixture ledger operation. Like the reference, a failed
// step leaves the ledger as it was.
func ledgerOp(t *testing.T, l Ledger, op string, in json.RawMessage) (Ledger, error) {
	t.Helper()
	switch op {
	case "reserve":
		a := decode[Reservation](t, in)
		return l.Reserve(a.ID, a.SubscriptionID, a.EstimatedUnits)
	case "recordSpend":
		c := decode[jsCharge](t, in)
		return l.RecordSpend(Charge{ID: c.ID, AgentID: c.AgentID, SpentUnits: c.SpentUnits,
			BurstResetAt: c.SessionResetAt, BudgetResetAt: c.WeeklyResetAt})
	case "revise":
		r := decode[struct {
			AgentID     string
			FutureUnits int
		}](t, in)
		return l.ReviseFutureSpend(r.AgentID, r.FutureUnits)
	case "complete":
		return l.Complete(decode[struct{ AgentID string }](t, in).AgentID)
	case "acknowledge":
		a := decode[struct{ Session, Weekly []string }](t, in)
		return l.Acknowledge(a.Session, a.Weekly)
	}
	t.Fatalf("unknown ledger op %q", op)
	return l, nil
}

func TestLedgerFixtures(t *testing.T) {
	f := readFixture[stepCase](t, "ledger.json")
	for _, c := range f.Cases {
		t.Run(c.Name, func(t *testing.T) {
			l := EmptyLedger()
			for i, s := range c.Steps {
				if s.Op == "projectedSpend" {
					sub := decode[struct{ Subscription jsSub }](t, s.Input).Subscription.plan(f.lengths)
					future, burst, budget := l.ProjectedSpend(sub)
					want := decode[struct{ FutureUnits, SessionUnits, WeeklyUnits int }](t, s.Want)
					if future != want.FutureUnits || burst != want.SessionUnits || budget != want.WeeklyUnits {
						t.Errorf("step %d: projected %d/%d/%d, want %+v", i, future, burst, budget, want)
					}
					continue
				}
				next, err := ledgerOp(t, l, s.Op, s.Input)
				if msg, ok := wantError(s.Want); ok {
					if err == nil {
						t.Fatalf("step %d %s: accepted what the reference rejects: %s", i, s.Op, msg)
					}
					continue
				}
				if err != nil {
					t.Fatalf("step %d %s: %v", i, s.Op, err)
				}
				if want := decode[struct{ Ledger jsLedger }](t, s.Want).Ledger.plan(); !sameLedger(next, want) {
					t.Fatalf("step %d %s: ledger %+v, want %+v", i, s.Op, next, want)
				}
				l = next
			}
		})
	}
}

func TestLedgerOperationsDoNotMutate(t *testing.T) {
	l, _ := EmptyLedger().Reserve("agent", "a", 20)
	l, _ = l.RecordSpend(Charge{ID: "charge", AgentID: "agent", SpentUnits: 5, BurstResetAt: 300, BudgetResetAt: 10080})
	before := Ledger{Agents: append([]Reservation(nil), l.Agents...), Charges: append([]Charge(nil), l.Charges...)}
	_, _ = l.Acknowledge([]string{"charge"}, []string{"charge"})
	_, _ = l.Complete("agent")
	_, _ = l.ReviseFutureSpend("agent", 1)
	_, _ = l.Reserve("second", "a", 3)
	if !sameLedger(l, before) {
		t.Fatalf("ledger changed in place: %+v, want %+v", l, before)
	}
}

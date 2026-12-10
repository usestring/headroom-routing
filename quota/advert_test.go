package quota

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestPoolReportCreditRoundTrip(t *testing.T) {
	at := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
	in := PoolReport{Provider: "up", Pool: "p", ObservedAt: at, Accounts: 2,
		Windows: []PoolWindow{{Name: "budget", Kind: Budget, Used: 0.4, Headroom: 1.1, NextReset: at.Add(time.Hour), LastReset: at.Add(2 * time.Hour)}},
		Credit: []CreditWindow{
			{Key: "k1", Left: 0.25, Refresh: at.Add(72 * time.Hour), Capacity: 400},
			{Key: "k2", Left: 0, Refresh: at.Add(24 * time.Hour), Capacity: 0},
		}}
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var out PoolReport
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(in, out) {
		t.Fatalf("round trip:\n got %+v\nwant %+v", out, in)
	}
}

func TestPoolReportWithoutCreditEncodesAsBefore(t *testing.T) {
	at := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
	r := PoolReport{Pool: "p", ObservedAt: at, Accounts: 1}
	for _, credit := range [][]CreditWindow{nil, {}} {
		r.Credit = credit
		b, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "Credit") {
			t.Fatalf("a report with no credit keys encodes a Credit field: %s", b)
		}
	}
}

func TestPoolReportDecodesOlderEncoding(t *testing.T) {
	// A report as a supplier encoded it before the credit section existed.
	old := `{"Provider":"up","Pool":"p","ObservedAt":"2026-10-03T12:00:00Z","Accounts":3,` +
		`"Windows":[{"Name":"burst","Kind":1,"Used":0.5,"Headroom":0.7,` +
		`"NextReset":"2026-10-03T13:00:00Z","LastReset":"2026-10-03T14:00:00Z"}],"Forecast":null}`
	var r PoolReport
	if err := json.Unmarshal([]byte(old), &r); err != nil {
		t.Fatal(err)
	}
	if r.Credit != nil || r.Accounts != 3 || len(r.Windows) != 1 || r.Windows[0].Headroom != 0.7 {
		t.Fatalf("decoded %+v", r)
	}
}

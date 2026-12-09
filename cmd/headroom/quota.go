package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"time"

	"github.com/usestring/headroom-routing/demand"
	"github.com/usestring/headroom-routing/quota"
)

// input is the JSON the quota command reads. Shares are in percentage
// points, as quota readings usually report them, and lengths in hours.
type input struct {
	Accounts []account `json:"accounts"`
}

type account struct {
	ID string `json:"id"`
	// Provider and Scope are opaque labels: --select filters and orders by
	// Provider, and both are echoed in the report.
	Provider  string    `json:"provider,omitempty"`
	Scope     string    `json:"scope,omitempty"`
	ExpiresAt time.Time `json:"expiresAt,omitzero"`
	Windows   []window  `json:"windows"`
}

type window struct {
	Name string `json:"name"`
	Kind kind   `json:"kind,omitempty"`
	// UsedPercent is nil when the reading did not say.
	UsedPercent        *float64  `json:"usedPercent"`
	DurationHours      float64   `json:"durationHours,omitempty"`
	ObservedAt         time.Time `json:"observedAt,omitzero"`
	ResetsAt           time.Time `json:"resetsAt,omitzero"`
	BurnPercentPerHour *float64  `json:"burnPercentPerHour,omitempty"`
}

// kind is a quota.Kind named in JSON.
type kind quota.Kind

var kindNames = map[quota.Kind]string{quota.Burst: "burst", quota.Budget: "budget", quota.Credit: "credit"}

func (k kind) MarshalText() ([]byte, error) { return []byte(kindNames[quota.Kind(k)]), nil }

func (k *kind) UnmarshalText(b []byte) error {
	for q, name := range kindNames {
		if string(b) == name {
			*k = kind(q)
			return nil
		}
	}
	if len(b) == 0 || string(b) == "unknown" {
		*k = kind(quota.KindUnknown)
		return nil
	}
	return fmt.Errorf("unknown window kind %q", b)
}

// report is what the quota command prints: each account's quota.Standing
// with its shares in percentage points and its demand.Urgency.
type report struct {
	CalculatedAt time.Time  `json:"calculatedAt"`
	Accounts     []standing `json:"accounts"`
}

type standing struct {
	ID        string       `json:"id"`
	Provider  string       `json:"provider,omitempty"`
	Scope     string       `json:"scope,omitempty"`
	Usable    bool         `json:"usable"`
	Reason    quota.Reason `json:"reason"`
	InReserve bool         `json:"inReserve"`
	// MarginPercent is the least headroom of any window, ExpiringPercent the
	// headroom of the Budget or Credit window that binds and ResetsAt when
	// that quota is lost. Each is null when unknown.
	MarginPercent   *float64         `json:"marginPercent"`
	MarginWindow    string           `json:"marginWindow,omitempty"`
	ExpiringPercent *float64         `json:"expiringPercent"`
	ExpiringWindow  string           `json:"expiringWindow,omitempty"`
	ResetsAt        time.Time        `json:"resetsAt,omitzero"`
	Urgency         float64          `json:"urgency"`
	Windows         []windowStanding `json:"windows"`
	// score orders the account for --select: its Urgency, or inside its
	// reserve its reserveScore.
	score float64
}

type windowStanding struct {
	window
	CeilingPercent         *float64     `json:"ceilingPercent"`
	HeadroomPercent        *float64     `json:"headroomPercent"`
	ProjectedUnusedPercent *float64     `json:"projectedUnusedPercent"`
	Reason                 quota.Reason `json:"reason"`
}

// decode reads one input document. Unknown fields are refused so that a
// field the command does not read, such as a source status, cannot be
// silently ignored.
func decode(raw []byte) (input, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var in input
	if err := dec.Decode(&in); err != nil {
		return input{}, fmt.Errorf("read input: %w", err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return input{}, errors.New("read input: more than one JSON value")
	}
	return in, nil
}

// reading converts an account to the quota package's terms.
func (a account) reading() (quota.Reading, error) {
	r := quota.Reading{Account: a.ID, ExpiresAt: a.ExpiresAt}
	for _, w := range a.Windows {
		bad := func(field string) error {
			return fmt.Errorf("account %q window %q: %s must be a non-negative finite number", a.ID, w.Name, field)
		}
		if w.Name == "" {
			return quota.Reading{}, fmt.Errorf("account %q: every window needs a name", a.ID)
		}
		qw := quota.Window{Name: w.Name, Kind: quota.Kind(w.Kind), Used: math.NaN(), ResetsAt: w.ResetsAt,
			ObservedAt: w.ObservedAt, BurnPerHour: math.NaN()}
		if w.UsedPercent != nil {
			if !finite(*w.UsedPercent) {
				return quota.Reading{}, bad("usedPercent")
			}
			qw.Used = *w.UsedPercent / 100
		}
		if !finite(w.DurationHours) {
			return quota.Reading{}, bad("durationHours")
		}
		qw.Length = time.Duration(w.DurationHours * float64(time.Hour))
		if w.BurnPercentPerHour != nil {
			if !finite(*w.BurnPercentPerHour) {
				return quota.Reading{}, bad("burnPercentPerHour")
			}
			qw.BurnPerHour = *w.BurnPercentPerHour / 100
		}
		r.Windows = append(r.Windows, qw)
	}
	return r, nil
}

func finite(v float64) bool { return v >= 0 && !math.IsInf(v, 0) }

// policy builds the quota.Policy the options ask for.
func (o options) policy() (quota.Policy, error) {
	p := quota.DefaultPolicy()
	p.Required = o.require
	if o.reserve != "" {
		v, err := number(o.reserve, "reserve", 0, 100)
		if err != nil {
			return p, err
		}
		p.Taper = quota.Taper{AfterReset: v / 100, BeforeReset: v / 100}
		p.FallbackReserve = v / 100
	}
	switch o.strictReserve {
	case "", "true":
	case "false":
		p.Strict = false
	default:
		return p, errors.New("--strict-reserve needs true or false")
	}
	if o.maxAge != "" {
		v, err := number(o.maxAge, "max-age-seconds", 0, 1e9)
		if err != nil {
			return p, err
		}
		p.Freshness.MaxAge = time.Duration(v * float64(time.Second))
	}
	return p, nil
}

// assess reports the named accounts, or every account when none is named.
func assess(in input, only []string, p quota.Policy, now time.Time) (report, error) {
	byID := map[string]account{}
	for _, a := range in.Accounts {
		if _, dup := byID[a.ID]; a.ID == "" || dup {
			return report{}, fmt.Errorf("account ids must be unique and non-empty: %q", a.ID)
		}
		byID[a.ID] = a
	}
	chosen := in.Accounts
	if len(only) > 0 {
		chosen = nil
		for i, id := range only {
			a, ok := byID[id]
			if !ok {
				return report{}, fmt.Errorf("unknown account: %s", id)
			}
			if !slices.Contains(only[:i], id) {
				chosen = append(chosen, a)
			}
		}
	}
	rep := report{CalculatedAt: now.UTC(), Accounts: make([]standing, 0, len(chosen))}
	for _, a := range chosen {
		r, err := a.reading()
		if err != nil {
			return report{}, err
		}
		st := quota.Assess(r, now, p)
		out := standing{ID: a.ID, Provider: a.Provider, Scope: a.Scope, Usable: st.Usable, Reason: st.Reason,
			InReserve: st.InReserve, MarginPercent: percent(st.Margin), MarginWindow: st.MarginWindow,
			ExpiringPercent: percent(st.Expiring), ExpiringWindow: st.ExpiringWindow, ResetsAt: st.ResetsAt,
			Urgency: demand.Urgency(st, now), Windows: make([]windowStanding, len(a.Windows))}
		out.score = out.Urgency
		if st.InReserve {
			out.score = reserveScore(st, a.ExpiresAt, now)
		}
		for i, w := range a.Windows {
			out.Windows[i] = windowStanding{window: w, Reason: quota.ReasonUnread}
		}
		// Assess reports no windows for an account it refuses before reading
		// them; those windows keep the account's reason.
		if st.Windows == nil {
			for i := range out.Windows {
				out.Windows[i].Reason = st.Reason
			}
		}
		for i, ws := range st.Windows {
			out.Windows[i].CeilingPercent = percent(ws.Ceiling)
			out.Windows[i].HeadroomPercent = percent(ws.Headroom)
			out.Windows[i].ProjectedUnusedPercent = percent(ws.ProjectedUnused)
			out.Windows[i].Reason = ws.Reason
		}
		rep.Accounts = append(rep.Accounts, out)
	}
	return rep, nil
}

// percent converts a share to percentage points rounded to six decimals, or
// nil when it is unknown.
func percent(share float64) *float64 {
	if math.IsNaN(share) {
		return nil
	}
	v := math.Round(share*1e8) / 1e6
	return &v
}

// reserveScore orders accounts that a non-strict Policy lets work inside
// their reserve. Their headroom is negative, and dividing it by the squared
// hours to reset, as Urgency does, would put the account whose quota is lost
// soonest last. They rank instead on the allowance left before the limit,
// per squared hour until it is lost, the least over their Budget and Credit
// windows; 0 with none.
func reserveScore(st quota.Standing, expires, now time.Time) float64 {
	score := math.Inf(1)
	for _, ws := range st.Windows {
		if (ws.Kind != quota.Budget && ws.Kind != quota.Credit) || math.IsNaN(ws.Headroom) {
			continue
		}
		lost := ws.ResetsAt
		if lost.IsZero() {
			lost = now.Add(ws.Length)
		}
		if !expires.IsZero() && expires.Before(lost) {
			lost = expires
		}
		hours := max(lost.Sub(now), demand.MinHorizon).Hours()
		score = min(score, max(0, 1-ws.Used)/(hours*hours))
	}
	if math.IsInf(score, 1) {
		return 0
	}
	return score
}

// order returns the usable accounts, limited to providers when any are
// given, in the order --select takes them: deprioritized providers last,
// then accounts outside their reserve before those inside it, then by
// urgency as demand.Rank orders them (reserveScore inside the reserve),
// with preferred breaking ties before the account id does.
func order(accounts []standing, providers []string, preferred string, deprioritize []string) []standing {
	usable := slices.DeleteFunc(slices.Clone(accounts), func(s standing) bool {
		return !s.Usable || len(providers) > 0 && !slices.Contains(providers, s.Provider)
	})
	rank := func(b bool) int {
		if b {
			return 1
		}
		return 0
	}
	slices.SortFunc(usable, func(a, b standing) int {
		return cmp.Or(
			cmp.Compare(rank(slices.Contains(deprioritize, a.Provider)), rank(slices.Contains(deprioritize, b.Provider))),
			cmp.Compare(rank(a.InReserve), rank(b.InReserve)),
			cmp.Compare(b.score, a.score),
			cmp.Compare(rank(b.Provider == preferred && preferred != ""), rank(a.Provider == preferred && preferred != "")),
			cmp.Compare(a.ID, b.ID))
	})
	return usable
}

func writeJSON(w io.Writer, v any, indent bool) error {
	enc := json.NewEncoder(w)
	if indent {
		enc.SetIndent("", "  ")
	}
	return enc.Encode(v)
}

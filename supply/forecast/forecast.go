package forecast

import "time"

// Step is the length of one point of a Series.
const Step = time.Hour

// Full is the utilization at which a window counts as spent; an hour after a
// reading at Full carries no demand signal.
const Full = 0.995

// Series is hourly values from Start, oldest first. NaN marks an hour with no
// usable observation.
type Series struct {
	Start  time.Time
	Values []float64
}

// Model is one forecasting method.
type Model interface {
	// Name labels the model in reports.
	Name() string
	// MinLength is the fewest hours of history the model needs.
	MinLength() int
	// Fit fits the model to s, which has at least MinLength hours.
	Fit(s Series) Fitted
}

// Fitted is a model fitted to one series.
type Fitted interface {
	// Path is the point forecast of each of the next h hours.
	Path(h int) []float64
	// Residuals are the one-step in-sample errors at observed hours, oldest
	// first.
	Residuals() []float64
}

// HoltWinters is additive Holt-Winters with a season of Period hours.
type HoltWinters struct{ Period int }

// Profile is an exponentially weighted hour-of-day profile, for series too
// short for a seasonal model.
type Profile struct{ HalfLife float64 }

// Forecast is cumulative use over the next hours, with quantiles calibrated
// on the series' own past errors. It is read through its methods; its
// unexported fields arrive with the port.
type Forecast struct{}

// Reading is one hour's latest reading of a window.
type Reading struct {
	// U is the utilization at the end of the hour; NaN when unread.
	U float64
	// Reset is when the window resets, as that reading said.
	Reset time.Time
}

// Band is the 10th, 50th and 90th percentiles of a simulated quantity.
type Band struct{ P10, P50, P90 float64 }

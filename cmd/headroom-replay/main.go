// Command headroom-replay compares allocation policies on synthetic
// workloads and prints the outcome of each scenario under each policy as
// JSON.
//
//	go install github.com/usestring/headroom-routing/cmd/headroom-replay@latest
//	headroom-replay
//
// The replay keeps each account's real capacity apart from what the
// allocator sees. Agents launch with an estimate built from the costs of
// agents already completed, may sit idle, and spend their actual cost only
// when they finish. Usage readings arrive on a fixed schedule, so spend
// since the last reading is visible to the allocator only through its own
// ledger. Resets refill a window whole. There is no retry queue: an agent
// that finds no subscription waits once and is counted as waiting.
//
// The scenarios are synthetic work-unit workloads, not measurements. The
// output is deterministic. Exit status is 0 on success and 1 on an error.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
)

const usage = `Usage: headroom-replay

Replays each built-in scenario under each allocation policy
(snapshot-earliest, snapshot-headroom, reserved-mean, reserved-quantile) and
prints the outcomes as JSON.

Options:
  -h, --help   Show this help
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// row is one scenario's outcome under one policy.
type row struct {
	Scenario string `json:"scenario"`
	result
}

type output struct {
	Scenarios int      `json:"scenarios"`
	Policies  []policy `json:"policies"`
	Results   []row    `json:"results"`
}

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("headroom-replay", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	err := fs.Parse(args)
	switch {
	case errors.Is(err, flag.ErrHelp):
		io.WriteString(stdout, usage)
		return 0
	case err == nil && fs.NArg() > 0:
		err = fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if err == nil {
		err = replayAll(builtinScenarios(), stdout)
	}
	if err != nil {
		fmt.Fprintf(stderr, "headroom-replay: %v\n", err)
		return 1
	}
	return 0
}

func replayAll(scenarios []scenario, stdout io.Writer) error {
	out := output{Scenarios: len(scenarios), Policies: policies}
	for _, sc := range scenarios {
		for _, pol := range policies {
			res, err := replay(sc, pol)
			if err != nil {
				return fmt.Errorf("scenario %q under %s: %w", sc.Name, pol, err)
			}
			out.Results = append(out.Results, row{Scenario: sc.Name, result: res})
		}
	}
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(out)
}

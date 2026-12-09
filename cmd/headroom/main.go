// Command headroom reports how quota accounts stand for new work and picks
// the account to give the next job.
//
//	go install github.com/usestring/headroom-routing/cmd/headroom@latest
//	headroom quota [options] < input.json
//
// It reads quota readings as JSON, assesses each account with quota.Assess
// and prints a report. With --select it prints only the account to use next,
// ordered as demand.Rank orders them. Run headroom --help for every option
// and the input format.
//
// Exit status is 0 on success, 1 on an error, 2 when no command is given and
// 75 (EX_TEMPFAIL) when --select finds no usable account, so a caller can
// tell "wait" from a failed run.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"time"
)

// Exit statuses.
const (
	exitOK = 0
	// exitError is a failed run: bad input, a bad option, an unknown command.
	exitError = 1
	// exitUsage is a run with no command.
	exitUsage = 2
	// exitNoCapacity is a --select that found no account able to take work.
	exitNoCapacity = 75
)

const usage = `Usage: headroom quota [options] < input.json

Reads quota readings as JSON from --input or stdin and prints how each account
stands for new work.

Input is { "accounts": Account[] }. Each account has an "id", optional
"provider" and "scope" labels, an optional "expiresAt" subscription end, and
"windows". Each window has a "name", a "kind" (burst, budget or credit; a
window without one limits admission but never sets the order), "usedPercent",
"durationHours", "observedAt", "resetsAt" and an optional measured
"burnPercentPerHour". Times are RFC 3339.

Options:
  --input <file|->            Input file (default: stdin)
  --account <id>              Limit to this account; repeat for several
  --require <window>          Treat an account without this window as unread;
                              repeat for several
  --provider <label>          With --select, consider only this provider; repeat
                              for several
  --preferred <label>         With --select, break ties toward this provider
  --deprioritize <label>      With --select, rank this provider after all
                              others; repeat for several
  --reserve <percent>         Keep this fixed reserve of every window instead of
                              the reserve that tapers from 15% to 5%
  --strict-reserve <bool>     true (default): an account inside its reserve is
                              unusable; false: it stays usable but ranks after
                              every account outside it
  --max-age-seconds <n>       Oldest acceptable observation (default 120)
  --now <time>                RFC 3339 calculation time (default: now)
  --select                    Print only the best account as JSON; exit 75 when
                              none is usable
  -h, --help                  Show this help
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr, time.Now()))
}

// run executes one command line and returns its exit status. now is the
// calculation time unless --now overrides it.
func run(args []string, stdin io.Reader, stdout, stderr io.Writer, now time.Time) int {
	code, err := execute(args, stdin, stdout, stderr, now)
	if err != nil {
		fmt.Fprintf(stderr, "headroom: %v\n", err)
		return exitError
	}
	return code
}

// options are the parsed flags of the quota command.
type options struct {
	input         string
	accounts      list
	require       list
	providers     list
	preferred     string
	deprioritize  list
	reserve       string
	strictReserve string
	maxAge        string
	now           string
	selectBest    bool
}

func execute(args []string, stdin io.Reader, stdout, stderr io.Writer, now time.Time) (int, error) {
	var o options
	fs := flag.NewFlagSet("headroom", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&o.input, "input", "-", "")
	fs.Var(&o.accounts, "account", "")
	fs.Var(&o.require, "require", "")
	fs.Var(&o.providers, "provider", "")
	fs.StringVar(&o.preferred, "preferred", "", "")
	fs.Var(&o.deprioritize, "deprioritize", "")
	fs.StringVar(&o.reserve, "reserve", "", "")
	fs.StringVar(&o.strictReserve, "strict-reserve", "", "")
	fs.StringVar(&o.maxAge, "max-age-seconds", "", "")
	fs.StringVar(&o.now, "now", "", "")
	fs.BoolVar(&o.selectBest, "select", false, "")
	positional, err := parse(fs, args)
	if errors.Is(err, flag.ErrHelp) {
		io.WriteString(stdout, usage)
		return exitOK, nil
	}
	if err != nil {
		return 0, err
	}
	switch {
	case len(positional) == 0:
		io.WriteString(stderr, usage)
		return exitUsage, nil
	case len(positional) != 1 || positional[0] != "quota":
		return 0, fmt.Errorf("unknown command: %v", positional)
	}

	if o.now != "" {
		if now, err = time.Parse(time.RFC3339, o.now); err != nil {
			return 0, errors.New("--now needs an RFC 3339 time")
		}
	}
	p, err := o.policy()
	if err != nil {
		return 0, err
	}
	raw, err := read(o.input, stdin)
	if err != nil {
		return 0, err
	}
	in, err := decode(raw)
	if err != nil {
		return 0, err
	}
	rep, err := assess(in, o.accounts, p, now)
	if err != nil {
		return 0, err
	}
	if !o.selectBest {
		return exitOK, writeJSON(stdout, rep, true)
	}
	ranked := order(rep.Accounts, o.providers, o.preferred, o.deprioritize, now)
	if len(ranked) == 0 {
		io.WriteString(stderr, "no account has usable headroom\n")
		return exitNoCapacity, nil
	}
	return exitOK, writeJSON(stdout, ranked[0], false)
}

// parse parses flags wherever they appear, before or after the command, and
// returns the positional arguments in order.
func parse(fs *flag.FlagSet, args []string) ([]string, error) {
	var positional []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		args = fs.Args()
		if len(args) == 0 {
			return positional, nil
		}
		positional, args = append(positional, args[0]), args[1:]
	}
}

func read(path string, stdin io.Reader) ([]byte, error) {
	if path == "-" {
		return io.ReadAll(stdin)
	}
	return os.ReadFile(path)
}

// number parses a flag's value as a finite number in [lo, hi].
func number(value, flag string, lo, hi float64) (float64, error) {
	v, err := strconv.ParseFloat(value, 64)
	if err != nil || v < lo || v > hi {
		return 0, fmt.Errorf("--%s needs a number from %g to %g", flag, lo, hi)
	}
	return v, nil
}

// list is a flag that may be repeated.
type list []string

func (l *list) String() string { return fmt.Sprint(*l) }

func (l *list) Set(v string) error {
	*l = append(*l, v)
	return nil
}

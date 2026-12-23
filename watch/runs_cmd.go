package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"text/tabwriter"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/refinerun"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/run"
)

// runsUsage is the group's usage line.
const runsUsage = "usage: cenci runs ls [--json] | inspect <handle> [--json] | probe <handle> [--json] | stop <handle> [--json]"

// runsVerbs is the closed verb set: how many positional arguments each takes and
// its usage line.
var runsVerbs = map[string]struct {
	args  int
	usage string
}{
	"ls":      {0, "usage: cenci runs ls [--json]"},
	"inspect": {1, "usage: cenci runs inspect <handle> [--json]"},
	"probe":   {1, "usage: cenci runs probe <handle> [--json]"},
	"stop":    {1, "usage: cenci runs stop <handle> [--json]"},
}

// runFields are the keys of one run, in the order every rendering uses; lsColumns
// are the ones `ls` prints as text (reason last, since it holds spaces).
var (
	runFields = []string{"handle", "repository", "subject", "number", "workflow", "state", "reason", "terminal", "address", "attach"}
	lsColumns = []int{0, 1, 2, 3, 4, 5, 7, 6}
)

// runView is one run as `cenci runs` shows it: fixed record fields only (#1801).
// Every key is always present; handle, address and attach are null when absent.
// Nothing from the environment, Core or the store's internals is ever a field.
type runView struct {
	Handle     *string `json:"handle"`
	Repository string  `json:"repository"`
	Subject    string  `json:"subject"`
	Number     int     `json:"number"`
	Workflow   string  `json:"workflow"`
	State      string  `json:"state"`
	Reason     string  `json:"reason"`
	Terminal   string  `json:"terminal"`
	Address    *string `json:"address"`
	Attach     *string `json:"attach"`
}

func nonEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// viewOf renders an entry. A legacy record carries no subject, and its workflow
// is always an issue one; an unreadable record has empty fields. The attach hint
// is only for a Herdr record with an address.
func viewOf(e refinerun.Entry) runView {
	rec := e.Result.Record
	v := runView{Handle: nonEmpty(e.Handle), Repository: rec.Repo, Subject: rec.Subject, Number: rec.Issue,
		Workflow: rec.Workflow, Terminal: rec.Name, Address: nonEmpty(rec.Address)}
	v.State, v.Reason = e.Display()
	if v.Subject == "" && rec.Workflow != "" {
		v.Subject = refinerun.SubjectIssue
	}
	if rec.Backend == refinerun.BackendHerdr && rec.Address != "" {
		v.Attach = nonEmpty(run.HerdrAttachCommand(rec.Address))
	}
	return v
}

// values are the view's fields as text, in runFields order, "-" when absent.
func (v runView) values() []string {
	text := func(s string) string {
		if s == "" {
			return "-"
		}
		return s
	}
	ptr := func(p *string) string {
		if p == nil {
			return "-"
		}
		return *p
	}
	number := "-"
	if v.Number > 0 {
		number = strconv.Itoa(v.Number)
	}
	return []string{ptr(v.Handle), text(v.Repository), text(v.Subject), number, text(v.Workflow), v.State, text(v.Reason), text(v.Terminal), ptr(v.Address), ptr(v.Attach)}
}

func runRuns(args []string) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := runsMain(ctx, args, os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

func runsFail(w io.Writer, code int, msg string) int {
	_, _ = fmt.Fprintln(w, msg)
	return code
}

// runsMain implements `cenci runs ls|inspect <handle>|probe <handle>|stop <handle>
// [--json]` (#1801, #1906) over the host's refine-run store. `ls`, `inspect` and
// `probe` are read-only; `stop` kills one verified Herdr run and never deletes its
// record or touches the capacity ledger. Exit 0 on success (a `stop` that stopped
// the run); 1 for an unknown or ambiguous handle, an unreadable or untrusted
// store, a held lock, any unreadable record (`ls` still prints its rows first), a
// sandbox, a `probe` whose state is unknown and a `stop` that refused or could not
// prove the run stopped; 2 for any usage error, a malformed handle included (it
// is refused before anything is read or signaled). Every stderr line is one fixed
// reason.
func runsMain(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		_, _ = fmt.Fprintln(stdout, runsUsage)
		return 0
	}
	if len(args) == 0 || runsVerbs[args[0]].usage == "" {
		return runsFail(stderr, 2, "cenci runs: "+runsUsage)
	}
	verb := args[0]
	spec := runsVerbs[verb]
	fs := flag.NewFlagSet("runs "+verb, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	jsonOut := fs.Bool("json", false, "print JSON")
	// Flags may follow a positional argument, so parse again after each one.
	var (
		pos []string
		err error
	)
	for rest := args[1:]; ; {
		if err = fs.Parse(rest); err != nil || fs.NArg() == 0 {
			break
		}
		pos, rest = append(pos, fs.Arg(0)), fs.Args()[1:]
	}
	switch {
	case errors.Is(err, flag.ErrHelp):
		_, _ = fmt.Fprintln(stdout, spec.usage)
		return 0
	case err != nil || len(pos) != spec.args || (spec.args == 1 && !refinerun.ValidHandle(pos[0])):
		return runsFail(stderr, 2, "cenci runs "+verb+": "+spec.usage)
	case inSandbox():
		return runsFail(stderr, 1, "cenci runs is host-only, because the refine-run store lives on the host; run it from a host shell")
	}
	store := refinerun.New(refinerun.Dir(), refinerun.Options{})
	switch verb {
	case "ls":
		return runsList(ctx, store, *jsonOut, stdout, stderr)
	case "stop":
		return runsStop(ctx, store, pos[0], *jsonOut, stdout, stderr)
	}
	inspect := store.Inspect
	if verb == "probe" {
		inspect = store.Probe
	}
	entry, err := inspect(ctx, pos[0])
	if err != nil {
		return runsFail(stderr, 1, "cenci runs "+verb+": "+err.Error())
	}
	view := viewOf(entry)
	code := 0
	var werr error
	switch {
	case verb == "inspect" && *jsonOut:
		werr = json.NewEncoder(stdout).Encode(view)
	case verb == "inspect":
		values := view.values()
		for i, key := range runFields {
			if _, werr = fmt.Fprintf(stdout, "%s: %s\n", key, values[i]); werr != nil {
				break
			}
		}
	case *jsonOut:
		werr = json.NewEncoder(stdout).Encode(map[string]string{"handle": pos[0], "state": view.State, "reason": view.Reason})
	default:
		_, werr = fmt.Fprintf(stdout, "%s: %s\n", view.State, view.Reason)
	}
	if verb == "probe" && view.State == "unknown" {
		code = 1
	}
	if werr != nil {
		return runsFail(stderr, 1, "cenci runs "+verb+": the output could not be written")
	}
	return code
}

// runsStop stops the run handle names (#1906) and prints its outcome, `stopped`,
// `refused` or `unknown`, with a fixed reason: only `stopped` exits 0. A handle
// that names no single readable run is one stderr line and prints nothing on
// stdout, like `inspect`; a handle `Stop` itself finds malformed is a usage error.
func runsStop(ctx context.Context, store *refinerun.Store, handle string, jsonOut bool, stdout, stderr io.Writer) int {
	res, err := store.Stop(ctx, handle)
	switch {
	case errors.Is(err, refinerun.ErrInvalid):
		return runsFail(stderr, 2, "cenci runs stop: "+runsVerbs["stop"].usage)
	case err != nil:
		return runsFail(stderr, 1, "cenci runs stop: "+err.Error())
	}
	var werr error
	if jsonOut {
		werr = json.NewEncoder(stdout).Encode(map[string]string{"handle": handle, "outcome": res.Outcome.String(), "reason": res.Reason})
	} else {
		_, werr = fmt.Fprintf(stdout, "%s: %s\n", res.Outcome, res.Reason)
	}
	if werr != nil {
		// Exit 1 either way (the caller got no output), but a run that was stopped
		// must not be reported as if nothing happened.
		if res.Outcome == refinerun.OutcomeStopped {
			return runsFail(stderr, 1, "cenci runs stop: the run was stopped but the output could not be written")
		}
		return runsFail(stderr, 1, "cenci runs stop: the output could not be written")
	}
	if res.Outcome != refinerun.OutcomeStopped {
		return 1
	}
	return 0
}

// runsList prints every record the store holds, then fails when any record or the
// store could not be read. A failure with no rows at all (an unresolvable,
// untrusted or locked store) prints nothing on stdout, so it is never read as an
// empty list.
func runsList(ctx context.Context, store *refinerun.Store, jsonOut bool, stdout, stderr io.Writer) int {
	entries, listErr := store.List(ctx)
	if listErr != nil && len(entries) == 0 {
		return runsFail(stderr, 1, "cenci runs ls: "+listErr.Error())
	}
	views := make([]runView, 0, len(entries))
	for _, e := range entries {
		views = append(views, viewOf(e))
	}
	var werr error
	switch {
	case jsonOut:
		werr = json.NewEncoder(stdout).Encode(views)
	case len(views) > 0:
		tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
		row := func(cells []string) {
			for i, c := range lsColumns {
				_, _ = fmt.Fprintf(tw, "%s\t", cells[c])
				if i == len(lsColumns)-1 {
					_, _ = fmt.Fprintln(tw)
				}
			}
		}
		row(runFields)
		for _, v := range views {
			row(v.values())
		}
		werr = tw.Flush()
	}
	if werr != nil {
		return runsFail(stderr, 1, "cenci runs ls: the output could not be written")
	}
	if listErr != nil {
		return runsFail(stderr, 1, "cenci runs ls: "+listErr.Error())
	}
	if ctx.Err() != nil {
		return runsFail(stderr, 1, "cenci runs ls: interrupted, so some rows are unknown")
	}
	return 0
}

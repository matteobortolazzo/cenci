package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/capacity"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/fleet"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/run"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/setupdefaults"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/ticketstate"
)

const fleetHelp = `Usage:
  cenci fleet machines [--json]
  cenci fleet run <refine|implement> <issue> [--repo owner/name] [--agent claude|codex] [--on machine] [--dry-run] [--json]
  cenci fleet status [--json]
  cenci fleet reconcile [--json]
  cenci fleet release <issue> [--repo owner/name] [--json]

Register connected machines in the controller's ~/.config/cenci/fleet.json.
A dry run reads worker availability without reserving or starting an agent.
Release forgets the checkout pin only after the worker has confirmed exit.`

func fleetError(err error) int {
	fmt.Fprintln(os.Stderr, "cenci fleet:", err)
	return 1
}

func fleetUsage() int {
	fmt.Fprintln(os.Stderr, "cenci fleet: invalid arguments; see cenci fleet --help")
	return 2
}

func runFleet(args []string) int {
	if len(args) == 0 {
		return fleetUsage()
	}
	verb, tail := args[0], args[1:]
	if verb == "--help" || verb == "-h" || len(tail) == 1 && (tail[0] == "--help" || tail[0] == "-h") {
		fmt.Println(fleetHelp)
		return 0
	}
	if inSandbox() {
		return fleetError(errors.New("host only; run this command on the controller or worker host"))
	}
	ctx := context.Background()
	if verb == "worker" {
		if len(tail) != 0 {
			return fleetUsage()
		}
		return serveFleetWorker(ctx)
	}
	fs := flag.NewFlagSet("fleet", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	asJSON := fs.Bool("json", false, "")
	var job fleet.Job
	var on string
	var dry bool
	switch verb {
	case "run", "release":
		if verb == "run" {
			if len(tail) < 2 || tail[0] != "implement" && tail[0] != "refine" {
				return fleetUsage()
			}
			job.Workflow, tail = tail[0], tail[1:]
			fs.StringVar(&job.Agent, "agent", "", "")
			fs.StringVar(&on, "on", "", "")
			fs.BoolVar(&dry, "dry-run", false, "")
		}
		if len(tail) == 0 {
			return fleetUsage()
		}
		n, err := strconv.Atoi(tail[0])
		if err != nil || n <= 0 || strconv.Itoa(n) != tail[0] || int64(n) >= 10_000_000_000_000 {
			return fleetUsage()
		}
		job.Ticket, tail = n, tail[1:]
		fs.StringVar(&job.Repo, "repo", "", "")
	case "machines", "status", "reconcile":
	default:
		return fleetUsage()
	}
	if fs.Parse(tail) != nil || fs.NArg() != 0 {
		return fleetUsage()
	}
	empty := false
	fs.Visit(func(f *flag.Flag) { empty = empty || f.Value.String() == "" })
	job.Repo = strings.ToLower(job.Repo)
	if empty || job.Repo != "" && !fleet.ValidRepo(job.Repo) ||
		verb == "run" && (job.Agent != "" && !setupdefaults.ValidAgent(job.Agent) || on != "" && !fleet.ValidName(on)) {
		return fleetUsage()
	}
	if verb == "run" && job.Agent == "" {
		cfg, err := run.Load("")
		if err != nil || !setupdefaults.ValidAgent(cfg.DefaultAgent) {
			return fleetError(errors.New("check the controller's config.json and defaultAgent"))
		}
		job.Agent = cfg.DefaultAgent
	}
	if job.Ticket != 0 && job.Repo == "" {
		dir, err := os.Getwd()
		if err != nil {
			return fleetError(errors.New("cannot read the current directory; use --repo owner/name"))
		}
		id, github, err := ticketstate.ResolveLaunch(ctx, dir)
		if err != nil || !github {
			return fleetError(errors.New("cannot resolve a GitHub origin; use --repo owner/name"))
		}
		job.Repo = strings.ToLower(id.Repo.Owner + "/" + id.Repo.Name)
	}
	if verb == "machines" {
		machines, err := herdr.Machines(ctx)
		if err != nil {
			return fleetError(err)
		}
		delete(machines, "")
		rows := make([]herdr.Machine, 0, len(machines))
		for _, name := range slices.Sorted(maps.Keys(machines)) {
			rows = append(rows, machines[name])
			if !*asJSON {
				fmt.Printf("%s  %s  %s\n", name, machines[name].ID, machines[name].State)
			}
		}
		if *asJSON {
			return fleetJSON(rows)
		}
		if len(rows) == 0 {
			fmt.Println("No peers configured in this Herdr Core session.")
		}
		return 0
	}

	workers, err := fleet.LoadWorkers(filepath.Dir(run.DefaultConfigPath()))
	if err != nil {
		return fleetError(err)
	}
	state := capacity.Dir()
	if state == "" {
		return fleetError(capacity.ErrUnresolved)
	}
	machines, err := herdr.Machines(ctx)
	if err != nil && verb != "status" {
		return fleetError(err)
	}
	c := fleet.Controller{Workers: workers, Machines: machines, Call: fleet.Exec,
		Ledger: fleet.NewLedger(filepath.Join(filepath.Dir(state), "fleet"))}
	switch verb {
	case "run":
		v, err := c.Run(ctx, job, on, dry)
		if v.Worker != "" {
			if *asJSON {
				if code := fleetJSON(v); code != 0 {
					return code
				}
			} else {
				printFleetTicket(v)
			}
		}
		if err != nil {
			return fleetError(err)
		}
	case "release":
		if err := c.Release(ctx, job.Repo, job.Ticket); err != nil {
			return fleetError(err)
		}
		if *asJSON {
			return fleetJSON(map[string]any{"repo": job.Repo, "ticket": job.Ticket, "state": "released"})
		}
		fmt.Printf("%s#%d released\n", job.Repo, job.Ticket)
	default:
		s, statusErr := c.Status(ctx, verb == "reconcile")
		if statusErr != nil {
			return fleetError(statusErr)
		}
		if *asJSON {
			if code := fleetJSON(s); code != 0 {
				return code
			}
		} else {
			for _, w := range s.Workers {
				fmt.Printf("%s  %s  %d/%d slots  %s\n", w.Name, w.State, w.Used, w.Slots, strings.Join(w.Agents, ", "))
			}
			for _, a := range s.Assignments {
				printFleetTicket(a)
			}
		}
		if err != nil {
			return fleetError(err)
		}
	}
	return 0
}

func serveFleetWorker(ctx context.Context) int {
	const limit = 4096
	var req fleet.Request
	data, err := io.ReadAll(io.LimitReader(os.Stdin, limit+1))
	if err != nil || len(data) > limit || fleet.Decode(data, &req) != nil || !req.Valid() {
		return fleetError(errors.New("invalid worker request"))
	}
	r, err := fleet.Handle(ctx, req, refinePlacement)
	if err != nil || !r.Valid(req) {
		return fleetError(errors.New("worker request could not be verified"))
	}
	return fleetJSON(r)
}

func printFleetTicket(v fleet.TicketView) {
	fmt.Printf("%s#%d  %s  %s  %s  %s\n", v.Repo, v.Ticket, v.Workflow, v.Agent, v.Worker, v.State)
	if v.Terminal != "" {
		fmt.Println("  herdr-core attach", v.Terminal)
	}
}

func fleetJSON(value any) int {
	if err := json.NewEncoder(os.Stdout).Encode(value); err != nil {
		return fleetError(errors.New("could not write JSON"))
	}
	return 0
}

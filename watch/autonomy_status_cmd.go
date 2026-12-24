package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/dispatch"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/herdr"
	"github.com/matteobortolazzo/cenci/watch/v2/internal/readiness"
)

func autonomyReport(path string, id dispatch.RepoIdentity) readiness.Report {
	return readiness.Resolve(path, id)
}

func runAutonomyStatus(args []string, sandbox bool) int {
	fs := flag.NewFlagSet("autonomy status", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	asJSON := fs.Bool("json", false, "print prerequisites as JSON")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Print(autonomyUsage)
			return 0
		}
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "unexpected argument to autonomy status")
		return 2
	}
	if sandbox {
		command := "cenci autonomy status"
		if *asJSON {
			command += " --json"
		}
		return hostOnly(os.Stdout, command, "not checked")
	}
	id, err := autonomyIdentity()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	r := autonomyReport("", id)
	if *asJSON {
		if err := json.NewEncoder(os.Stdout).Encode(r); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	} else {
		fmt.Printf("repo: %s\ncheckout: %s\nmode: %s\nmode source: %s\nlocal mode: %s\nagent: %s\n", r.Repo, r.Dir, r.Mode, r.ModeSource, r.LocalMode, r.Agent)
		fmt.Printf("planning agent: %s\nimplementation agent: %s\n", r.PlanAgent, r.ImplementAgent)
		for _, c := range r.Checks {
			fmt.Printf("%s: %s (%s) [%s]\n", c.Name, c.State, c.Detail, c.Source)
		}
	}
	if r.ProbeError {
		return 1
	}
	return 0
}

// runAutonomyCore prints the shared Core probe's verdict for `cenci doctor`,
// which matches these lines. It needs no checkout and writes nothing.
func runAutonomyCore(args []string, sandbox bool) int {
	fs := flag.NewFlagSet("autonomy core", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Print(autonomyUsage)
			return 0
		}
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "unexpected argument to autonomy core")
		return 2
	}
	// The container's Core is not the host's. Not hostOnly: no checkout is needed.
	if sandbox {
		fmt.Println("On the host, run:\ncenci autonomy core\nresult: not checked (run on the host)")
		return 1
	}
	core := herdr.CheckCore(context.Background())
	holds := "no"
	if !core.Allows {
		holds = "yes"
	}
	if _, err := fmt.Printf("core: %s\nreason: %s\nholds work: %s\nnext: %s\n", core.State, core.Reason, holds, core.Next); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

func printRepoModes(w io.Writer, cfg dispatch.Config) {
	for _, repo := range cfg.Repos {
		r := readiness.Summary(cfg.Path, dispatch.RepoIdentity{Repo: repo.Repo, Dir: repo.Dir})
		_, _ = fmt.Fprintf(w, "%s mode: %s\n", repo.Repo, r.Mode)
		if r.LocalMode == "off" {
			_, _ = fmt.Fprintf(w, "%s babysit held: local mode off\n", repo.Repo)
		}
	}
}

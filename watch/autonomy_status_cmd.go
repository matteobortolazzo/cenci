package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/dispatch"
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

func printRepoModes(w io.Writer, cfg dispatch.Config) {
	for _, repo := range cfg.Repos {
		r := readiness.Summary(cfg.Path, dispatch.RepoIdentity{Repo: repo.Repo, Dir: repo.Dir})
		_, _ = fmt.Fprintf(w, "%s mode: %s\n", repo.Repo, r.Mode)
		if r.LocalMode == "off" {
			_, _ = fmt.Fprintf(w, "%s babysit held: local mode off\n", repo.Repo)
		}
	}
}

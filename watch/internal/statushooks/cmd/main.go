// Command statushooks is a release tool. It never writes to the plugin cache
// or personal settings, both of which may contain third-party registrations.
// With --pilot it prints the manifest without status hooks.
package main

import (
	"fmt"
	"os"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/statushooks"
)

func main() {
	args, generate := os.Args[1:], statushooks.Generate
	if len(args) > 0 && args[0] == "--pilot" {
		args, generate = args[1:], statushooks.GeneratePilot
	}
	if len(args) != 1 || (args[0] != "claude" && args[0] != "codex") {
		fmt.Fprintln(os.Stderr, "usage: go run ./internal/statushooks/cmd [--pilot] claude|codex < hooks.json")
		os.Exit(2)
	}
	if err := generate(args[0], os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

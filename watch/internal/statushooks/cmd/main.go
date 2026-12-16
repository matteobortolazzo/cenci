// Command statushooks is a release tool. It never writes to the plugin cache
// or personal settings, both of which may contain third-party registrations.
package main

import (
	"fmt"
	"os"

	"github.com/matteobortolazzo/cenci/watch/v2/internal/statushooks"
)

func main() {
	if len(os.Args) != 2 || (os.Args[1] != "claude" && os.Args[1] != "codex") {
		fmt.Fprintln(os.Stderr, "usage: go run ./internal/statushooks/cmd claude|codex < hooks.json")
		os.Exit(2)
	}
	if err := statushooks.Generate(os.Args[1], os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

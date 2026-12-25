package main

import (
	"flag"
	"fmt"
	"os"
)

func runLive(args []string) int {
	fs := flag.NewFlagSet("live", flag.ContinueOnError)
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "Usage of live: Phase 2a live execution is not implemented in Phase 1b")
	}
	if err := parseFlagsOnly(fs, args); err != nil {
		return flagExitCode(err)
	}
	_, _ = fmt.Fprintln(os.Stderr, "live: execution is deferred to Phase 2a")
	return 2
}

package main

import (
	"fmt"
	"os"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) == 0 {
		printUsage()
		return 2
	}
	switch args[0] {
	case "collect":
		return runCollect(args[1:])
	case "court":
		return runCourtCLI(args[1:])
	case "forward":
		return runForward(args[1:])
	case "live":
		return runLive(args[1:])
	case "import":
		return runImport(args[1:])
	case "compare":
		return runCompare(args[1:])
	case "-h", "--help", "help":
		printUsage()
		return 0
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n", args[0])
		printUsage()
		return 2
	}
}

func printUsage() {
	fmt.Fprintln(os.Stderr, "usage: parangsae <collect|court|forward|live|import|compare> [flags]")
}

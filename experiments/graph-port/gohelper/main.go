// Command gohelper runs the existing Go review functions for the graph
// orchestration port in experiments/graph-port.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
)

const (
	// providerKeyEnv names the variable that holds the provider credential.
	providerKeyEnv = "AI_PROVIDER_KEY"
	// placeholderKey replaces the credential. Loading the config requires a
	// value, and no provider that could use one is ever built.
	placeholderKey = "gohelper-placeholder-key"

	usage = "usage: gohelper dump [-cases <file>] [-diffs <dir>] <dir>"

	exitOK      = 0
	exitFailure = 1
	exitUsage   = 2
)

// errUsage marks an error of the command line.
var errUsage = errors.New(usage)

func main() {
	// First of all, so that nothing below can read the credential.
	if err := os.Setenv(providerKeyEnv, placeholderKey); err != nil {
		fmt.Fprintln(os.Stderr, "gohelper:", err)
		os.Exit(exitFailure)
	}
	os.Exit(run(context.Background(), os.Args[1:], os.Stderr))
}

// run runs one subcommand and returns the process exit code.
func run(ctx context.Context, args []string, stderr io.Writer) int {
	if len(args) == 0 {
		_, _ = fmt.Fprintln(stderr, usage)
		return exitUsage
	}
	var err error
	switch args[0] {
	case "dump":
		err = runDump(ctx, args[1:], stderr)
	default:
		err = errUsage
	}
	if err == nil {
		return exitOK
	}
	_, _ = fmt.Fprintf(stderr, "gohelper %s: %v\n", args[0], err)
	if errors.Is(err, errUsage) {
		return exitUsage
	}
	return exitFailure
}

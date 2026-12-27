// Command gohelper runs the existing Go review functions for the graph
// orchestration port in experiments/graph-port.
package main

import (
	"context"
	"encoding/json"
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

	usage = `usage: gohelper dump [-cases <file>] [-diffs <dir>] <dir>
       gohelper parse < request.json
       gohelper merge < request.json
       gohelper replay [-cases <file>] [-diffs <dir>] <case> <replies-dir>
       gohelper score [-cases <file>] [-diffs <dir>] <state.jsonl> <report.md>`

	exitOK      = 0
	exitFailure = 1
	exitUsage   = 2
)

var (
	// errUsage marks an error of the command line.
	errUsage = errors.New(usage)
	// errInput marks a stdin that is not in the wanted form.
	errInput = errors.New("invalid input")
)

func main() {
	// First of all, so that nothing below can read the credential.
	if err := os.Setenv(providerKeyEnv, placeholderKey); err != nil {
		fmt.Fprintln(os.Stderr, "gohelper:", err)
		os.Exit(exitFailure)
	}
	os.Exit(run(context.Background(), os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

// run runs one subcommand and returns the process exit code.
func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		_, _ = fmt.Fprintln(stderr, usage)
		return exitUsage
	}
	var err error
	switch args[0] {
	case "dump":
		err = runDump(ctx, args[1:], stderr)
	case "parse":
		err = runParse(args[1:], stdin, stdout)
	case "merge":
		err = runMerge(args[1:], stdin, stdout)
	case "replay":
		err = runReplay(ctx, args[1:], stdout, stderr)
	case "score":
		err = runScore(ctx, args[1:], stderr)
	default:
		err = errUsage
	}
	if err == nil {
		return exitOK
	}
	_, _ = fmt.Fprintf(stderr, "gohelper %s: %v\n", args[0], err)
	if errors.Is(err, errUsage) || errors.Is(err, errInput) {
		return exitUsage
	}
	return exitFailure
}

// readInput decodes stdin, which holds one JSON value, into v.
func readInput(stdin io.Reader, v any) error {
	data, err := io.ReadAll(stdin)
	if err != nil {
		return fmt.Errorf("read stdin: %w", err)
	}
	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("%w: %w", errInput, err)
	}
	return nil
}

// writeOutput writes v to stdout as one line of JSON.
func writeOutput(stdout io.Writer, v any) error {
	if err := json.NewEncoder(stdout).Encode(v); err != nil {
		return fmt.Errorf("write stdout: %w", err)
	}
	return nil
}

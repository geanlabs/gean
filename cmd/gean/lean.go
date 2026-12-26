package main

import (
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/geanlabs/gean/internal/lean/keygen"
)

// runLean runs the subcommands of gean lean, and returns the process exit code.
func runLean(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "keygen" {
		fmt.Fprint(stderr, usage)
		return 2
	}
	o, err := parseKeygen(args[1:], stderr)
	switch {
	case errors.Is(err, flag.ErrHelp):
		return 0
	case err != nil:
		return 2
	}
	if err := keygen.Run(*o, stdout); err != nil {
		fmt.Fprintln(stderr, "gean lean keygen:", err)
		return 1
	}
	return 0
}

func parseKeygen(args []string, stderr io.Writer) (*keygen.Options, error) {
	o := &keygen.Options{}
	flags := flag.NewFlagSet("gean lean keygen", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.StringVar(&o.Dir, "output", "", "new `directory` for the network (required)")
	flags.IntVar(&o.Validators, "validators", 4, "how many validators the network has")
	flags.IntVar(&o.Nodes, "nodes", 1, "how many nodes share the validators")
	flags.IntVar(&o.Port, "port", 9000, "UDP port of the first node on this machine; each next one has the next port")
	flags.Uint64Var(&o.Slots, "slots", 1<<18, "how many slots the keys can sign at. Fewer are made faster")
	flags.Uint64Var(&o.GenesisTime, "genesis-time", 0, "Unix `time` in seconds that the network starts at (default: a minute after its keys are made)")
	if err := flags.Parse(args); err != nil {
		return nil, err
	}
	return o, checkFlags(flags, stderr, "output")
}

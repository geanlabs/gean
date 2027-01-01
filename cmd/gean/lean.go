package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/geanlabs/gean/internal/lean/keygen"
	"github.com/geanlabs/gean/internal/lean/node"
)

// runLean runs gean lean or its subcommand until ctx is done, and returns the process exit code.
func runLean(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	name := "gean lean"
	var run func() error
	var err error
	if len(args) > 0 && args[0] == "keygen" {
		var o *keygen.Options
		o, err = parseKeygen(args[1:], stderr)
		name, run = "gean lean keygen", func() error { return keygen.Run(*o, stdout) }
	} else {
		var cfg *node.Config
		cfg, err = parseLean(args, stderr)
		run = func() error { return node.Run(ctx, *cfg) }
	}
	switch {
	case errors.Is(err, flag.ErrHelp):
		return 0
	case err != nil:
		return 2
	}
	if err := run(); err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", name, err)
		return 1
	}
	return 0
}

// parseLean reads the flags of gean lean. It tells the user of what is wrong with them.
func parseLean(args []string, stderr io.Writer) (*node.Config, error) {
	cfg := &node.Config{}
	flags := flag.NewFlagSet("gean lean", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.StringVar(&cfg.NetworkDir, "network", "", "`directory` with the network's files, as gean lean keygen makes it (required)")
	flags.StringVar(&cfg.DataDir, "data-dir", "", "`directory` for the chain, and for what the validators' keys have signed (required)")
	flags.StringVar(&cfg.Name, "node", "", "`name` of the node in the network's files, which give it its validators. Without it, it has none")
	flags.StringVar(&cfg.NodeKeyFile, "node-key", "", "`file` with the key of the node's identity (default: <node>.key in the network's directory, or one that is made in the data directory)")
	flags.Func("checkpoint-sync-url", "comma-separated `list` of the API URLs of trusted nodes, from one of which an empty data directory starts instead of from genesis", func(value string) error {
		cfg.CheckpointURLs = append(cfg.CheckpointURLs, strings.Split(value, ",")...)
		return nil
	})
	flags.IntVar(&cfg.Port, "port", 9000, "TCP and UDP port for peers")
	flags.IntVar(&cfg.DiscoveryPort, "discovery-port", 0, "UDP port for discovery, which cannot be the one for peers. Without it, the node connects to the bootnodes alone")
	logFlags(flags)
	reachFlags(flags, &cfg.AdvertiseIP, &cfg.Bootnodes)
	serve := serverFlags(flags, "the lean API")
	flags.BoolVar(&cfg.Aggregator, "aggregator", false, "make proofs of votes. At least one node has to for each subnet of votes, or no votes get into blocks")
	flags.Func("aggregate-subnets", "comma-separated `list` of subnets of votes to aggregate, besides those of the node's validators. The first is where this aggregator starts", func(value string) error {
		for _, text := range strings.Split(value, ",") {
			subnet, err := strconv.ParseUint(text, 10, 64)
			if err != nil {
				return errors.New("not a list of numbers")
			}
			cfg.AggregateSubnets = append(cfg.AggregateSubnets, subnet)
		}
		return nil
	})
	flags.BoolVar(&cfg.SpareAggregation, "skip-redundant-aggregation", false, "leave proofs to other aggregators that would make them too. Every subnet of votes has to have an aggregator that starts there")
	flags.Uint64Var(&cfg.Committees, "attestation-committee-count", 0, "how many subnets of votes the network has (default: what its validator-config.yaml says, or 1)")
	flags.IntVar(&cfg.MaxProofs, "max-proofs-per-block", 3, "how many proofs of votes to put in a block at most. There are fewer on a machine that is too slow for them")
	flags.BoolVar(&cfg.Ungated, "disable-duty-sync-gate", false, "have validators vote and propose while the node is behind its peers")
	if err := flags.Parse(args); err != nil {
		return nil, err
	}
	if err := checkFlags(flags, stderr, "network", "data-dir"); err != nil {
		return nil, err
	}
	switch {
	case cfg.Port == cfg.DiscoveryPort && cfg.Port != 0:
		fmt.Fprintf(stderr, "--port and --discovery-port are both %d\n", cfg.Port)
		return nil, errUsage
	case !cfg.Aggregator && (len(cfg.AggregateSubnets) > 0 || cfg.SpareAggregation):
		fmt.Fprintln(stderr, "--aggregate-subnets and --skip-redundant-aggregation are for an --aggregator")
		return nil, errUsage
	case cfg.MaxProofs < 1:
		fmt.Fprintln(stderr, "--max-proofs-per-block has to be 1 or more")
		return nil, errUsage
	}
	cfg.APIAddress, cfg.MetricsAddress = serve()
	return cfg, nil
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

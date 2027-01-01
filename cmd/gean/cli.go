package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"

	"github.com/geanlabs/gean/internal/core/logger"
	"github.com/geanlabs/gean/internal/node"
	"github.com/geanlabs/gean/internal/telemetry"
)

const usage = `Usage: gean <command> [flags]

Commands:
  beacon                      follow a beacon chain
  validator                   propose and attest with keys, through a beacon node
  validator export-history    write what the keys have signed to a file, to move them
  validator import-history    add what the keys have signed from a file
  validator accept-copy       sign on with a history that was put back from a copy
  lean                        follow a lean chain, with the keys of validators if it has some
  lean keygen                 make a lean network: its config, and keys for its validators and nodes

gean <command> --help lists the flags of a command.
`

// errUsage is of a command line that is wrong, once the user has been told.
var errUsage = errors.New("usage")

// runCommand runs the command that args name until ctx is done, and returns the process exit code.
func runCommand(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	switch args[0] {
	case "help", "-h", "-help", "--help":
		fmt.Fprint(stdout, usage)
		return 0
	case "beacon":
		cfg, err := parseBeacon(args[1:], stderr)
		switch {
		case errors.Is(err, flag.ErrHelp):
			return 0
		case err != nil:
			return 2
		}
		if err := node.Run(ctx, *cfg); err != nil {
			fmt.Fprintln(stderr, "gean beacon:", err)
			return 1
		}
		return 0
	case "validator":
		return runValidator(ctx, args[1:], stdout, stderr)
	case "lean":
		return runLean(ctx, args[1:], stdout, stderr)
	}
	fmt.Fprintf(stderr, "unknown command %q\n\n%s", args[0], usage)
	return 2
}

// parseBeacon reads the flags of gean beacon. It tells the user of what is wrong with them.
func parseBeacon(args []string, stderr io.Writer) (*node.Config, error) {
	cfg := &node.Config{}
	flags := flag.NewFlagSet("gean beacon", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.StringVar(&cfg.Network, "network", "", "`name` of a public network, hoodi or mainnet, or directory with the config.yaml, genesis.ssz and, if any, bootstrap_nodes.txt or .yaml of another (required)")
	flags.StringVar(&cfg.DataDir, "data-dir", "", "`directory` for the chain and the node's key (required)")
	flags.StringVar(&cfg.ExecutionURL, "execution-endpoint", "", "`URL` of the execution client's Engine API (required)")
	flags.StringVar(&cfg.JWTSecretFile, "execution-jwt-secret", "", "`file` with the hex secret shared with the execution client (required)")
	flags.StringVar(&cfg.CheckpointURL, "checkpoint-sync-url", "", "`URL` of a trusted Beacon API server, whose finalized block an empty data directory starts from instead of genesis. Public networks need it")
	flags.IntVar(&cfg.Port, "port", 9000, "TCP and UDP port for peers")
	flags.IntVar(&cfg.DiscoveryPort, "discovery-port", 9001, "UDP port for discovery, which cannot be the one for peers")
	logFlags(flags)
	reachFlags(flags, &cfg.AdvertiseIP, &cfg.Bootnodes)
	flags.Uint64Var(&cfg.CustodyGroups, "custody-group-count", 0, "how many groups of data columns to keep, if more than the attached validators call for. A node never goes back to fewer")
	flags.Func("telemetry-events", "comma-separated `list` of the events to send to the OpenTelemetry collector that OTEL_EXPORTER_OTLP_LOGS_ENDPOINT names: "+
		"cl is of when blocks and payloads are published, received and imported, cl-attestation of when attestations are published and received, "+
		"cl-ptc of payload attestations, and orbit of making blocks and verifying their attestations. OTEL_RESOURCE_ATTRIBUTES has to have eth.node.id=<name>", cfg.Telemetry.Select)
	flags.Func("telemetry-attestation-slots", "comma-separated `list` of the slots of an epoch, from 0, whose attestations to measure, if not all",
		func(list string) error { return telemetry.ParseSlots(&cfg.Telemetry.AttestationSlots, list) })
	flags.Func("telemetry-ptc-slots", "comma-separated `list` of the slots of an epoch, from 0, whose payload attestations to measure, if not all",
		func(list string) error { return telemetry.ParseSlots(&cfg.Telemetry.PTCSlots, list) })
	serve := serverFlags(flags, "the Beacon API")
	if err := flags.Parse(args); err != nil {
		return nil, err
	}

	if err := checkFlags(flags, stderr, "network", "data-dir", "execution-endpoint", "execution-jwt-secret"); err != nil {
		return nil, err
	}
	if cfg.Port == cfg.DiscoveryPort && cfg.Port != 0 {
		fmt.Fprintf(stderr, "--port and --discovery-port are both %d\n", cfg.Port)
		return nil, errUsage
	}
	cfg.APIAddress, cfg.MetricsAddress = serve()
	if cfg.MetricsAddress == "" && !cfg.Telemetry.None() {
		fmt.Fprintln(stderr, "--telemetry-events needs a --metrics-port, where records that are lost are counted")
		return nil, errUsage
	}
	return cfg, nil
}

// logFlags adds the flag for how much the log shows.
func logFlags(flags *flag.FlagSet) {
	flags.Func("log-level", "`level` of the log: info, or debug to also show lines of why a peer was refused, dropped or found again", func(value string) error {
		switch value {
		case "info":
			logger.SetLevel(logger.LevelInfo)
		case "debug":
			logger.SetLevel(logger.LevelDebug)
		default:
			return errors.New("not info or debug")
		}
		return nil
	})
}

// reachFlags adds the flags for how a node and its peers find each other.
func reachFlags(flags *flag.FlagSet, advertise *net.IP, bootnodes *[]string) {
	flags.Func("advertise-ip", "`IP` that peers can reach the node at (default: what they see)", func(value string) error {
		if *advertise = net.ParseIP(value); *advertise == nil {
			return errors.New("not an IP")
		}
		return nil
	})
	flags.Func("bootnodes", "comma-separated `list` of ENRs and multiaddrs to add to the network's", func(value string) error {
		*bootnodes = append(*bootnodes, strings.Split(value, ",")...)
		return nil
	})
}

// serverFlags adds the flags for where to serve an API and metrics. The function that it returns has the two
// addresses once the flags are parsed, each empty if it is not to be served.
func serverFlags(flags *flag.FlagSet, api string) func() (api, metrics string) {
	server := func(name, what string, port int) func() string {
		ip := flags.String(name+"-address", "127.0.0.1", "`IP` to serve "+what+" at")
		number := flags.Int(name+"-port", port, "port to serve "+what+" at, or 0 for none")
		return func() string {
			if *number == 0 {
				return ""
			}
			return net.JoinHostPort(*ip, strconv.Itoa(*number))
		}
	}
	apiAddress, metricsAddress := server("http", api, 5052), server("metrics", "metrics and profiles", 5054)
	return func() (string, string) { return apiAddress(), metricsAddress() }
}

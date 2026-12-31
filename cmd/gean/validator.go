package main

import (
	"context"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"

	"github.com/geanlabs/gean/internal/core/version"
	"github.com/geanlabs/gean/internal/crypto/keys"
	"github.com/geanlabs/gean/internal/network"
	"github.com/geanlabs/gean/internal/signer"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/validator"
)

// runValidator runs gean validator and its subcommands, and returns the process exit code.
func runValidator(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	name, run := "gean validator", func() error { return nil }
	var err error
	if len(args) > 0 && (args[0] == "export-history" || args[0] == "import-history") {
		name += " " + args[0]
		var dataDir, file string
		var ofBLS bool
		if dataDir, file, ofBLS, err = parseHistory(name, args[1:], stderr); err == nil {
			run = func() error { return exportHistory(dataDir, file, ofBLS, stdout) }
			if args[0] == "import-history" {
				run = func() error { return importHistory(dataDir, file, stdout) }
			}
		}
	} else if len(args) > 0 && args[0] == "accept-copy" {
		name += " " + args[0]
		run, err = parseAcceptCopy(name, args[1:], stdout, stderr)
	} else {
		var cfg *validator.Config
		if cfg, err = parseValidator(name, args, stderr); err == nil {
			cfg.Version = version.String()
			run = func() error { return validator.Run(ctx, *cfg) }
		}
	}
	switch {
	case errors.Is(err, flag.ErrHelp):
		return 0
	case err != nil:
		return 2
	}
	if err := run(); err != nil && ctx.Err() == nil {
		fmt.Fprintln(stderr, name+":", err)
		return 1
	}
	return 0
}

// parseValidator reads the flags of gean validator. It tells the user of what is wrong with them.
func parseValidator(name string, args []string, stderr io.Writer) (*validator.Config, error) {
	cfg := &validator.Config{Leaves: keys.Range{Last: 1<<20 - 1}, Slots: keys.Range{Last: 1<<20 - 1}}
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.StringVar(&cfg.Network, "network", "", "`name` of a public network, hoodi or mainnet, or directory with the config.yaml of another (required)")
	flags.StringVar(&cfg.DataDir, "data-dir", "", "`directory` for what the keys have signed, which has to stay with them (required)")
	logFlags(flags)
	beaconNodes := flags.String("beacon-nodes", "http://127.0.0.1:5052", "comma-separated `URLs` of the beacon nodes' APIs, the preferred first. The first of the fittest is used, and the next if it fails")
	flags.StringVar(&cfg.KeysDir, "keys-dir", "", "`directory` with a keystore per key that signs from Izar on, at 0x<public key>/voting-keystore.json. Without them nothing is signed from then on")
	flags.StringVar(&cfg.SecretsDir, "secrets-dir", "", "`directory` with the keystores' passwords, in files named 0x<public key>")
	flags.StringVar(&cfg.BLSKeysDir, "bls-keys-dir", "", "`directory` with the keystores of the BLS keys that sign before Izar, laid out as that of --keys-dir. Without them nothing is signed until then")
	flags.StringVar(&cfg.BLSSecretsDir, "bls-secrets-dir", "", "`directory` with the BLS keystores' passwords, laid out as that of --secrets-dir")
	flags.StringVar(&cfg.XMSSCache, "xmss-cache-url", "", "`file or URL` of the network's XMSS tree caches, as eth2-val-tools pq-keys writes them: a record per account of the keystores' paths")
	flags.StringVar(&cfg.VRFCache, "vrf-state-url", "", "`file or URL` of the network's VRF roots and caches, as eth2-val-tools pq-keys writes them: a record per account of the keystores' paths")
	flags.BoolVar(&cfg.NewKeys, "new-keys", false, "start keys that have no signing history here. Only for keys that never signed anywhere, or with --first-unused-leaf: one that did may be slashed, and its signatures forged")
	flags.Func("first-unused-leaf", "`leaf` before which no key signs, for keys that may have signed at leaves that their history here lacks. It counts from the network's first leaf, not from that of --xmss-leaves. "+
		"It does not keep keys from being slashed for what they signed elsewhere", func(value string) (err error) {
		cfg.FirstUnusedLeaf, err = strconv.ParseUint(value, 10, 32)
		if err == nil && cfg.FirstUnusedLeaf == 0 {
			err = errors.New("the first leaf signed the key's registration")
		}
		return err
	})
	flags.BoolVar(&cfg.Doppelganger, "enable-doppelganger-protection", false, "have a validator sign nothing until the node has seen no other client run it for an epoch in which it had to vote, and stop if it sees one. This takes two epochs or more, except in the first epoch of a chain, when validators sign at once")
	flags.Uint64Var(&cfg.GasLimit, "gas-limit", 60_000_000, "gas limit to ask for in payloads")
	flags.Uint64Var(&cfg.Bids.Boost, "builder-boost-factor", 100, "`percentage` of a builder's bid to compare with the value of the node's own payload. With 0, a builder's payload is taken only if the node has none")
	flags.Uint64Var((*uint64)(&cfg.Bids.Min), "builder-min-bid", 0, "least `gwei` that a builder has to pay for its payload to be taken")
	leaves := func(r *keys.Range) func(string) error {
		return func(value string) (err error) {
			*r, err = keys.ParseRange(value)
			return err
		}
	}
	flags.Func("xmss-leaves", "`first:last` leaf of the signing keys, as when they were registered (default 0:1048575)", leaves(&cfg.Leaves))
	flags.Func("vrf-slots", "`first:last` slot of the VRF keys, as when they were registered (default 0:1048575)", leaves(&cfg.Slots))
	flags.Func("graffiti", "`text` of up to 32 bytes to put in blocks", func(value string) error {
		if len(value) > len(cfg.Graffiti) {
			return fmt.Errorf("has %d bytes", len(value))
		}
		copy(cfg.Graffiti[:], value)
		return nil
	})
	flags.Func("telemetry-events", "`list` of the events to send to the OpenTelemetry collector that OTEL_EXPORTER_OTLP_LOGS_ENDPOINT names: "+
		"only orbit, which is of the blocks to propose. OTEL_RESOURCE_ATTRIBUTES has to have eth.node.id=<name>", cfg.Telemetry.Select)
	metricsAddress := flags.String("metrics-address", "127.0.0.1", "`IP` to serve metrics and profiles at")
	metricsPort := flags.Int("metrics-port", 5064, "port to serve metrics and profiles at, or 0 for none")
	var feeRecipient string
	flags.StringVar(&feeRecipient, "fee-recipient", "", "execution `address` for the fees of blocks (required)")
	if err := flags.Parse(args); err != nil {
		return nil, err
	}
	cfg.BeaconNodes = strings.Split(*beaconNodes, ",")
	if err := checkFlags(flags, stderr, "network", "data-dir", "fee-recipient"); err != nil {
		return nil, err
	}
	if (cfg.KeysDir == "") != (cfg.SecretsDir == "") {
		fmt.Fprintln(stderr, "--keys-dir and --secrets-dir need each other")
		return nil, errUsage
	}
	if cfg.KeysDir == "" && cfg.BLSKeysDir == "" {
		fmt.Fprintln(stderr, "there is nothing to sign with: --keys-dir, --bls-keys-dir or both are required")
		return nil, errUsage
	}
	if (cfg.BLSKeysDir == "") != (cfg.BLSSecretsDir == "") {
		fmt.Fprintln(stderr, "--bls-keys-dir and --bls-secrets-dir need each other")
		return nil, errUsage
	}
	address, err := hex.DecodeString(strings.TrimPrefix(feeRecipient, "0x"))
	if err != nil || len(address) != len(cfg.FeeRecipient) {
		fmt.Fprintf(stderr, "--fee-recipient %q is not an address\n", feeRecipient)
		return nil, errUsage
	}
	copy(cfg.FeeRecipient[:], address)
	if *metricsPort == 0 && !cfg.Telemetry.None() {
		fmt.Fprintln(stderr, "--telemetry-events needs a --metrics-port, where records that are lost are counted")
		return nil, errUsage
	}
	if *metricsPort != 0 {
		cfg.MetricsAddress = net.JoinHostPort(*metricsAddress, strconv.Itoa(*metricsPort))
	}
	return cfg, nil
}

// checkFlags tells the user of arguments that are no flags, and of required flags that are missing.
func checkFlags(flags *flag.FlagSet, stderr io.Writer, required ...string) error {
	if flags.NArg() > 0 {
		fmt.Fprintf(stderr, "unexpected argument %q\n", flags.Arg(0))
		return errUsage
	}
	for _, name := range required {
		if flags.Lookup(name).Value.String() == "" {
			fmt.Fprintf(stderr, "--%s is required\n", name)
			return errUsage
		}
	}
	return nil
}

func parseHistory(name string, args []string, stderr io.Writer) (dataDir, file string, ofBLS bool, err error) {
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.StringVar(&dataDir, "data-dir", "", "`directory` of the validator client, which must not be running (required)")
	flags.StringVar(&file, "file", "", "`file` in the interchange format of EIP-8559, or of EIP-3076 for BLS keys (required)")
	if strings.HasSuffix(name, "export-history") {
		flags.BoolVar(&ofBLS, "bls", false, "export the history of the BLS keys, which sign before Izar, and not that of the XMSS keys")
	}
	if err := flags.Parse(args); err != nil {
		return "", "", false, err
	}
	return dataDir, file, ofBLS, checkFlags(flags, stderr, "data-dir", "file")
}

func parseAcceptCopy(name string, args []string, stdout, stderr io.Writer) (run func() error, err error) {
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(stderr)
	networkName := flags.String("network", "", "`name` of a public network, hoodi or mainnet, or directory with the config.yaml of another (required)")
	dataDir := flags.String("data-dir", "", "`directory` of the validator client, which must not be running (required)")
	leaf := flags.String("first-unused-leaf", "", "`leaf` that no XMSS key has signed at here, nor at any after it. If the number is too low, signatures can be forged (required)")
	epoch := flags.String("last-epoch", "", "`epoch` after which no key has signed here. If it is too low, validators may be slashed. If it is too high, they propose nothing until it has passed, and vote only once the chain has justified about that epoch (required)")
	if err := flags.Parse(args); err != nil {
		return nil, err
	}
	if err := checkFlags(flags, stderr, "network", "data-dir", "first-unused-leaf", "last-epoch"); err != nil {
		return nil, err
	}
	firstUnusedLeaf, err := strconv.ParseUint(*leaf, 10, 32)
	if err != nil {
		fmt.Fprintf(stderr, "--first-unused-leaf: %v\n", err)
		return nil, errUsage
	}
	lastEpoch, err := strconv.ParseUint(*epoch, 10, 32)
	if err != nil {
		fmt.Fprintf(stderr, "--last-epoch: %v\n", err)
		return nil, errUsage
	}
	return func() error {
		config, err := network.Config(*networkName)
		if err != nil {
			return err
		}
		n, err := signer.AcceptCopy(config, validator.SigningDir(*dataDir), firstUnusedLeaf, types.Epoch(lastEpoch))
		if err != nil {
			return err
		}
		fmt.Fprintf(stdout, "accepted the signing history of %d keys. Others that signed here since the copy was made are held to the same leaf and epoch when they are added\n", n)
		return nil
	}, nil
}

// exportHistory writes a new file. The keys must not sign here after it, unless they come back with a history.
func exportHistory(dataDir, file string, ofBLS bool, stdout io.Writer) error {
	f, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	exported, err := signer.Export(validator.SigningDir(dataDir), f, ofBLS)
	if err := errors.Join(err, f.Sync(), f.Close()); err != nil {
		return errors.Join(err, os.Remove(file))
	}
	kind, other, how := "XMSS", "BLS", "with --bls"
	if ofBLS {
		kind, other, how = other, kind, "without --bls"
	}
	fmt.Fprintf(stdout, "exported the signing history of %d %s keys\n", exported.Written, kind)
	if exported.Left > 0 {
		fmt.Fprintf(stdout, "NOT exported: that of %d %s keys, which takes another export %s\n", exported.Left, other, how)
	}
	if exported.Accepted {
		fmt.Fprintln(stdout, "NOT exported: the leaf and epoch that accept-copy holds keys to that are not in the history. If there are such keys, run it on the new data directory too, before they are added")
	}
	return nil
}

func importHistory(dataDir, file string, stdout io.Writer) error {
	data, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	n, err := signer.Import(validator.SigningDir(dataDir), data)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "imported the signing history of %d keys\n", n)
	return nil
}

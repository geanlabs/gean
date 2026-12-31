# Security policy

## Reporting a vulnerability

Please report vulnerabilities privately via [GitHub Security Advisories](https://github.com/geanlabs/gean/security/advisories/new). Do not open a public issue for anything security-sensitive.

Include what you can: affected component, reproduction steps or a failing input, and impact as you understand it. We will acknowledge reports as quickly as we can and keep you informed as we triage and fix.

gean is not ready for mainnet, has had no outside audit and has no bug bounty program yet. We still want every report: consensus bugs found now are far cheaper than consensus bugs found on a live network.

## Scope

The areas where bugs are most likely to be consensus- or security-critical:

- State transition and fork choice (`internal/transition/`, `internal/forkchoice/`)
- Signing and slashing protection (`internal/signer/`)
- Keys and signatures (`internal/crypto/`, `internal/core/crypto/`)
- Lean Ethereum, with its own keys and signatures (`internal/lean/`)
- Networking and what comes from peers (`internal/p2p/`, `internal/core/p2p/`)

Divergence from the pinned consensus spec is a bug even when nothing crashes: cross-client consensus splits are the failure mode we care most about.

## Supported versions

Only the latest commit on `main` and the newest release are supported.

## Official sources

The only official distribution channels for gean are:

- Source code and releases: [github.com/geanlabs/gean](https://github.com/geanlabs/gean)
- Images: `ghcr.io/geanlabs/gean`, each with an [attestation](docs/beacon.md#images) of the commit it was built from
- Website: [geanlabs.com](https://geanlabs.com)

We publish no other binaries or installers. Any repository, website, or download claiming to offer them is unofficial and should be treated as malicious.

If you find a site or repository impersonating gean, report it via [GitHub Security Advisories](https://github.com/geanlabs/gean/security/advisories/new) or by opening an issue, and report it to GitHub at [github.com/contact/report-abuse](https://github.com/contact/report-abuse).

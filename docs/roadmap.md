# Roadmap to 1.0.0

InterGuard 0.1.0 works: a hub with one interface per peer, carrier following the tunnel,
one hub per WAN VRF, packages and a BGP/BFD failover bench. 0.2.0 added live changes,
`igctl` and metrics. This document plans the way to a stable **1.0.0**.

## What 1.0.0 means

1.0.0 is a compatibility promise. From 1.0.0 on, within 1.x:

- the config file format (`[Hub]`, `[Peer]` and their keys) only gains keys;
- the command lines of `interguard` and `igctl` only gain commands and options;
- the UAPI extension keys and the `interguard status --json` / `igctl` JSON output only
  gain fields;
- a 1.x package upgrades any earlier 1.x install without manual steps.

So 1.0.0 comes once everything that could still change these interfaces is done. Before
1.0.0, a minor version (0.2.0, 0.3.0...) may still change them; `CHANGELOG.md` says how.

The rules that already hold stay in force: wire protocol and cryptography unchanged,
compatible with any standard WireGuard peer, Linux only (kernel 5.0 or newer).

## 0.2.0: live changes and control (`igctl`): done

**Done** in 0.2.0, see `CHANGELOG.md`. Every item below is in the code, the tests and the
docs, with three differences, marked *(0.2.0: ...)* where they apply; the parts left out
moved to 0.3.0.

Goal: run a hub in production without restarting it to change a site, inspect it and
generate keys without any other tool, and monitor it.

Live reconfiguration:

- `systemctl reload interguard@HUB` (SIGHUP, also `igctl reload HUB`): read the config file
  again, compare it with the running state and apply only the differences. Peers that did
  not change keep their interface, session and carrier, so the BGP sessions of the other
  sites stay up. An invalid file is refused as a whole and the hub keeps running.
- Settings that cannot change live (`PrivateKey`, `ListenPort`, `Prefix`) are reported
  clearly: the reload fails and says a restart is needed.
- UAPI `set=1` extension keys, as specified in `configuration.md`: device key `prefix`,
  peer keys `interface_name`, `mtu`, `address`, `vrf` (`source_filter` is dropped, see
  below). Reload and `igctl` are built on them.

`igctl`, a separate binary in the same package:

- `igctl genkey`, `igctl pubkey`, `igctl genpsk`: same input and output as `wg genkey`,
  `wg pubkey`, `wg genpsk`, so keys are created without wireguard-tools.
- `igctl show [HUB] [--json]`: keys, endpoints, handshakes, transfer, carrier and its
  reason, per interface (replaces `wg show` for hubs).
- `igctl peer add|remove|set HUB ...`: change one peer live. Live changes that are not in
  the config file are lost at the next restart or reload; `igctl` says so.
- `igctl reload HUB`.
- Once `igctl` covers keys and inspection, the packages stop suggesting `wireguard-tools`,
  and the docs (README, `operations.md`, `configuration.md`, `hub.conf.example`) use
  `igctl`. The test scripts may keep using `wg` for the standard WireGuard peers they
  simulate, since those stand for the remote sites.

Configuration and security:

- `OverlayVRF =` in `[Hub]`: default overlay VRF (where BGP runs) for every peer
  interface of the hub, handy on a site that acts as a hub for many others. `VRF` in
  `[Peer]` keeps its 0.1.0 meaning and overrides it for one peer; `VRF = off` in `[Peer]`
  keeps that interface out of any VRF even when the hub sets one (a VRF named `off` is
  therefore not allowed). The name says "overlay" on purpose: the WAN VRF of the hub's UDP
  socket is still chosen with `ip vrf exec` (`WAN_VRF` in `HUB.env`), and
  `interguard check` warns if both name the same VRF. `interguard check` and `igctl show`
  print the VRF each interface ends up in. A reload that changes `OverlayVRF` moves the
  interfaces that inherit it, without a restart. The default is also a device-level UAPI
  key `overlay_vrf`, so `igctl peer add` without a VRF uses it.
- `AllowedIPs` is removed from `[Peer]`. A fixed source filter does not fit routers
  running BGP: it must repeat every prefix the site may announce, and it drops legitimate
  traffic when BGP sends a site's traffic through another site during a failover.
  `interguard check` rejects the key with a message pointing to `operations.md`, which
  gains a per-interface anti-spoofing recipe with nftables (`iifname` + source set) and
  notes on `rp_filter` (strict mode breaks asymmetric multi-WAN paths). The per-peer trie
  (`Peer.SetSourceFilter`) and its tests go away; peers with their own interface accept any
  source, as designed. `design.md` (open question 3), `configuration.md` and
  `tests/hub-netns.sh` are updated.
- `PrivateKeyFile =` in `[Hub]` and `PresharedKeyFile =` in `[Peer]`, to keep keys out of
  the config file. `interguard check` warns when a file holding a key can be read by other
  users.
- Endpoints with a host name: a name that does not resolve no longer stops the hub from
  starting; names are resolved again periodically while the peer has no handshake.

Mesh:

- `docs/mesh.md`: InterGuard on every router of a mesh, InterGuard on both ends of each
  tunnel. Rules and traps: one private key per hub, never shared between the WAN hubs of
  a router (a hub cannot have two peers with the same key); W x W tunnels per pair of
  routers for full multi-WAN coverage, or W when only same-WAN pairs are wanted; interface
  names that encode the remote site and its WAN within 15 characters (`w1-paris-w2`); no
  NAT traversal, at least one end of each tunnel needs a reachable `Endpoint`; BGP
  unnumbered on IPv6 link-local rather than one /31 per tunnel *(0.2.0: tested between two
  hubs and documented as an alternative; the example keeps one /31 per tunnel, and
  unnumbered in the full mesh moves to 0.3.0)*; `PersistentKeepalive` on
  both ends; IP forwarding for transit through a third router; no strict `rp_filter` with
  ECMP over several WANs.
- `examples/mesh/`: a synthetic example of three routers with two WANs each (12 tunnels,
  systematic /31 addressing), hub configs, `HUB.env`, FRR configs, systemd-networkd and
  sysctl files for Debian. The 0.3.0 `mesh` bench scenario loads its FRR files as they
  are, so the example stays tested.
- Generating mesh configs from an inventory is left to a separate project.

Observability:

- `interguard status --json`, with the same fields as `igctl show --json`.
- Prometheus metrics, served outside the hub process: the hub runs inside its WAN VRF
  (`ip vrf exec`), so any TCP socket it opened would be reachable from the WAN side only.
  The hub exposes counters through UAPI `get=1`; `igctl metrics [HUB...]` prints them in
  the Prometheus text format (for the node_exporter textfile collector), and
  `igctl exporter --listen ADDR` serves them over HTTP for all hubs, run as its own
  systemd unit (`interguard-exporter.service`) in the management VRF *(0.2.0: `MGMT_VRF`
  starts it with `ip vrf exec`; that path is not tested yet, since `ip vrf exec` needs real
  root: 0.3.0, with the root tests in CI)*. Metrics: per peer
  bytes, last handshake, carrier state and number of carrier changes, handshake failures;
  per hub, invalid packets dropped, handshakes refused by the rate limiter, time spent in
  "under load" (cookie) mode, so attacks on the UDP port are alerted on rather than banned.
- Logs with levels and `key=value` fields (`interface=w1-paris reason="..."`), still
  readable in the journal.

Housekeeping:

- `.gitattributes` (`* text=auto eol=lf`) so checkouts on Windows do not turn every file
  into CRLF.

## 0.3.0: robustness

Goal: the hub survives whatever happens around it, and we know it from tests.

- React to outside changes through netlink events: a peer interface deleted by hand, an
  address removed, an overlay VRF deleted and created again. The hub restores what the
  config says and logs it. **Done** (`hub/restore.go`; an interface set down by hand is
  respected, see `operations.md`, "What the hub restores").
- A missing overlay VRF no longer stops the hub from starting (open question 2 of
  `design.md`): the interface stays out of the VRF and down, with a clear log, until the
  VRF exists. **Done.**
- Soak test: 72 hours with rekeys, peers flapping and reloads, checking memory, goroutines
  and file descriptors do not grow.
- Scale test: one hub with about 200 peers; start, reload and stop times.
- Merge the latest upstream wireguard-go and move to a current Go release.
- **Done:** "Protecting the UDP port" in `operations.md`: nftables recipes for an allowlist of known
  peer endpoints (sites with fixed addresses) and a per-source rate limit on handshake
  initiations only (WireGuard message type 1; data packets pass freely), so floods are
  dropped by the kernel before reaching the daemon. Written for hubs in a WAN VRF and
  checked in the bench. It also states why there is no fail2ban (or CrowdSec) profile:
  invalid packets are dropped silently, without a log line to act on, and UDP sources can
  be spoofed, so banning by address would let an attacker get a real site banned.
- **Done:** flood test in the bench: a flood of handshake initiations from random sources must not
  bring down the carrier of established peers (`flood` scenario; it found that spoofed
  sources of the WAN subnet need a short neighbour queue, see `operations.md`).
- `mesh` scenario in the BGP bench (`tests/bgp/`): three InterGuard routers with two WANs
  each, BGP and BFD on every tunnel; checks the failover when one WAN of a router goes
  down, and the transit through the third router when a direct tunnel goes down. It loads
  `examples/mesh/` as it is (hubs renamed `paris-wan1` and so on, since the six hubs of the
  bench share one socket and lock directory). **Done.**
- From 0.2.0: BGP unnumbered in the full mesh (peer-groups on interfaces), as a variant of
  the `mesh` scenario, then in `examples/mesh/` if it holds (**done**: `mesh-unnumbered`,
  and the `*-unnumbered.conf` files of the example); `examples/mesh/` compared with the
  real three-router mesh; the exporter started with `MGMT_VRF` (`ip vrf exec`) in the
  root tests (**done**: step d of the `multiwan` scenario).
- Root tests (`tests/hub-netns.sh`, integration tag, BGP bench) run automatically in CI,
  not only by hand.

Automated security checks, in GitHub Actions, without root:

- `govulncheck` on every push and every night: known vulnerabilities in the Go release and
  in the modules, reported only when the vulnerable code is actually called.
- Dependabot for Go modules and GitHub Actions, the CI checking each update.
- Continuous fuzzing (`go test -fuzz`) of the config parser, the UAPI `set=1` parser and the
  key decoding (`igctl pubkey`, base64 keys): a short run on each pull request, a long one
  every night, the corpus kept in `testdata/fuzz`.
- `gosec`, blocking on our own code (`config/`, `hub/`, `device/peer_*`, `igctl`, the root
  package) and report-only on code inherited from wireguard-go, which uses `unsafe` on
  purpose (`conn/`, `tun/`), as already done for staticcheck.
- CodeQL code scanning, results in the repository's Security tab.
- Security regression tests in `go test`: an unknown peer or a removed key never brings an
  interface's carrier up; a packet received from one peer only ever comes out of that
  peer's interface; the nftables anti-spoofing recipe of `operations.md` works; the UAPI
  socket and `/run/interguard` have the expected permissions; `interguard check` warns about
  a key file other users can read.
- `systemd-analyze security interguard@.service` in the root test run, failing above an
  agreed exposure score.
- **Done:** AppArmor profile `contrib/apparmor/usr.bin.interguard`, shipped in the .deb in complain
  mode (denials logged, nothing blocked). It limits reads to `/etc/interguard/**`,
  `/dev/net/tun`, `/run/interguard/**`, `/var/run/wireguard/**` and the `/proc` files
  `interguard status` needs, and forbids running any program but `interguard` itself (its
  re-exec when going to the background), so a compromised hub can neither read other keys
  or configs nor start a shell. It does not restrict netlink operations allowed by
  `CAP_NET_ADMIN`. Keys given with `PrivateKeyFile` / `PresharedKeyFile` must therefore
  live under `/etc/interguard/`; `interguard check` warns otherwise. The root test run
  loads the profile in enforce mode and fails on any denial; `operations.md` explains how
  to read denials in the journal.

## 0.4.0: performance

Goal: known and documented numbers.

- Throughput and latency bench, with 1, 10 and 100 peers:
  - InterGuard against upstream wireguard-go on the same machine: the cost of our changes
    (one TUN and one reader per peer, carrier handling);
  - InterGuard with its UDP socket in a WAN VRF (`ip vrf exec`) against the default VRF:
    the cost of the underlay VRF, our main use case.
  The kernel module is not a target: it cannot bind its socket to a VRF, so it cannot run
  our setup. Its number in the default VRF may be given as an indication only.
- Memory and goroutines per peer; documented limits and tuning (`operations.md`).
- Fix what the bench finds, without changing the wire protocol.

## 0.9.x: release candidates and freeze

Goal: nothing left that would break the 1.0.0 promise.

- Config format, command lines, UAPI keys and JSON output frozen and documented as stable;
  `configuration.md` is no longer a draft.
- Man pages: `interguard(8)`, `interguard.conf(5)`, `igctl(8)`.
- `SECURITY.md`: how to report a vulnerability, threat model, systemd hardening review.
- AppArmor profile in enforce mode by default, after the validation period on real sites.
- Distributions without AppArmor (RHEL, Fedora and others using SELinux, or none): the
  profile does not apply there and they only get the systemd hardening. `operations.md`
  and `SECURITY.md` say so plainly; the .rpm ships no profile. An SELinux policy is out of
  scope for 1.0.0. Debian is the reference platform.
- Release supply chain: an SBOM (SPDX or CycloneDX) generated by GoReleaser for each
  release, and GitHub artifact attestations (provenance) or cosign signatures on binaries
  and packages, with how to verify them in `operations.md`.
- OpenSSF Scorecard on the repository, with its findings fixed: branch protection, actions
  pinned by commit SHA, least-privilege workflow permissions.
- Upgrade test of the packages from 0.x to 0.9 and from 0.9 to 1.0.
- A validation period on real sites with no blocking bug before tagging 1.0.0.

## 1.0.0

Same code as the last release candidate, with the changelog and docs updated.

## Out of scope for 1.0.0

- Platforms other than Linux.
- Several hubs in one process (per-socket VRF binding), see open question 4 of `design.md`.
- Creating VRFs: they stay managed by the administrator.

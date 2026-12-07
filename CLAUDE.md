# CLAUDE.md

Guidance for Claude Code (and humans) working in this repository.

## What InterGuard is

InterGuard is a fork of [wireguard-go](https://git.zx2c4.com/wireguard-go) that gives
**each peer its own network interface** (TUN) while sharing **one UDP port and one
private key** across all peers. One such instance is called a **hub**.

- No AllowedIPs cryptokey routing on the interface side: everything written to a peer's
  interface goes to that peer, everything received from that peer comes out of its
  interface.
- Each peer interface is a plain point-to-point link with its own name, addresses, MTU and
  optional VRF, so dynamic routing (BGP, OSPF, BFD) runs on it like on any other link.
- Interface carrier is down until a valid handshake exists, and goes down again when the
  session expires, so routing daemons react quickly.
- The wire protocol is unchanged: the remote side can be any standard WireGuard
  implementation (kernel or userspace) with `AllowedIPs = 0.0.0.0/0, ::/0` for our key on a
  dedicated interface.

Main use case: **multi-WAN routers**. Each Internet uplink lives in its own VRF; one
hub runs per WAN, started inside that WAN's VRF with `ip vrf exec`, and a
per-hub `Prefix` keeps peer interface names apart (`w1-paris`, `w2-paris`). The
overlay interfaces go into the VRF where BGP runs, which then sees one session per remote
site per uplink.

Target platform is **Linux** (kernel >= 5.0 for `TUNSETCARRIER`). Other platforms supported
by upstream wireguard-go are out of scope unless stated otherwise.

The full design is in [`docs/design.md`](docs/design.md). Read it before changing the
device, send or receive paths.

## Repository status

0.2.0 (live reload, `igctl`, metrics, mesh guide); next is 0.3.0, robustness (see
`docs/roadmap.md`). Upstream wireguard-go has been imported with its full history (remote
`upstream`, https://git.zx2c4.com/wireguard-go, merged at `b3bc704`, still upstream's `master` on 2026-12-05), the Go module renamed
to `github.com/gilles67/interguard` and the binary to `interguard`. The plan is in
`docs/roadmap.md` (`docs/design.md`, "Implementation plan", for the first steps). Keep this
file up to date as packages land.

Landed so far:

- `config/`: parser and validator for the `[Hub]` / `[Peer]` file
  (`docs/configuration.md`). `OverlayVRF` in `[Hub]` is resolved there: `Peer.VRF` is the
  effective VRF and `Peer.VRFInherited` says whether it follows `OverlayVRF`, so `hub/` knows
  nothing of inheritance. `PrivateKeyFile` / `PresharedKeyFile` are read at load time,
  relative to the config file's directory. `config/env.go` reads `WAN_VRF` from `HUB.env`.
- `interguard check <file>` (`check.go`): validates a config file and prints the interfaces
  it would create, with their effective VRF and the hub's WAN VRF. Warns (exit status still
  0) on overlay VRF = WAN VRF, on config and key file modes and owners, and on key files
  outside `/etc/interguard/`. Example file: `examples/wan1.conf`; every hub config of
  `examples/` must load (`examples_test.go`).
- `device/peer_tun.go`: one TUN per peer (`Peer.AttachTUN`), accepting any source address,
  hooked into `send.go` / `receive.go` / `removePeerLocked` with a few lines each. A
  device may have no device-level TUN (`NewDevice(nil, ...)`).
- `hub/`: starts a hub from a `config.Config` by sending it as one UAPI `set=1`, interfaces
  included; `hub/netlink_linux.go` is the device's `InterfaceManager` (TUN creation,
  netlink for MTU, VRF, addresses, link up).
- UAPI `set=1` extension keys (`device/uapi_interguard.go`, hooked into the `default:`
  cases of `device/uapi.go`): `prefix`, `overlay_vrf`, and per peer `interface_name`, `mtu`,
  `replace_addresses`, `address`, `vrf`, `dead_timeout`, applied live without recreating
  the interface. `device/` keeps the wanted state and calls the manager
  (`Device.SetInterfaceManager`); without one the keys are `EINVAL`. `get=1` reports them.
  Lock order: `device.state` before `device.ipcMutex`; under the IPC lock use
  `attachTUNLocked`, not `AttachTUN`.
- `main.go`: `interguard [-f] HUB-NAME` runs the hub from `/etc/interguard/HUB-NAME.conf`.

- `device/peer_carrier.go`: carrier of each peer TUN (`TUNSETCARRIER`, `tun/carrier_linux.go`)
  follows the session and `DeadTimeout`; changes are logged as `INFO: carrier up|down` lines. UAPI get adds
  `interface_name`, `carrier`, `carrier_reason`. The carrier goroutine compares with a
  sample taken at attach time (`startCarrier`), never when it first runs: on a loaded
  machine it may start after the first handshake (`TestCarrierLateRoutine`).
- `interguard status [--json] [HUB-NAME...]` (`status.go`): per-peer state from the UAPI
  socket (`hubstate`), and each hub's WAN VRF (`hubstate/vrf.go`, from the hub process's
  cgroup).
- Multi-WAN: one process per hub, run with `ip vrf exec` by
  `contrib/systemd/interguard@.service` (`WAN_VRF` in `/etc/interguard/HUB.env`); a lock per
  hub (`hubctl/lock.go`, `/run/interguard/HUB.lock`); a hub refuses taken interface names
  (`hub/netlink_linux.go`). Example: `examples/multi-wan/`. wireguard-go's sockets keep the
  VRF binding of `ip vrf exec` unchanged (`conn/vrf_linux_integration_test.go`).
- `conn/bindtodevice_bench.go`, build tag `interguard_bench` only: stands in for `ip vrf exec`
  in the BGP bench without real root. Never in production builds.

- Release tooling (0.1.0): `version.go` (Version, Commit, Date set by `-ldflags`;
  `interguard version`), the `Makefile` (build, test, lint, dist, package, install),
  `.goreleaser.yaml` (static linux/amd64+arm64, .deb/.rpm with `contrib/packaging/`
  scripts and examples, SHA256SUMS), `NOTICE`, `CHANGELOG.md` (Keep a Changelog), GitHub
  Actions in `.github/workflows/` (`ci.yml`, `release.yml` with draft releases, manual
  `tests.yml` for root tests), `tests/package/install-deb.sh`.

- Live reload (`hub/reload.go`, `reload.go`): SIGHUP reloads the config file;
  `planReload` (pure: old config, new config, running state from `get=1`) gives ordered
  actions (removals, hub settings, changes, additions), each applied as one `set=1`.
  Endpoints are compared file to file, everything else running state to file, so live
  UAPI changes are reverted. `interguard reload HUB` (`hubctl.Reload`) signals the PID of the lock file and
  waits for `/run/interguard/HUB.reload`; the unit's `ExecReload` runs it.

- `hub/resolver.go`: endpoints given by host name are resolved in the background (one
  goroutine per hub; backoff 5 s to 2 min, then a check every 30 s while the last handshake
  is older than 135 s); a state machine ticked with an injectable clock and resolver.
  `writePeer` and `planReload` only write literal endpoints. DNS goes through the WAN VRF.

- `hubstate/`: reads a hub's state from its UAPI socket (`get=1`) into Go structs, dropping
  private and preshared keys while parsing; `hubstate.JSON` is the documented JSON
  (`schema: 1`, golden test in `hubstate/testdata/`). `interguard status [--json]` uses it;
  `igctl show` and the metrics use it too. WAN VRF and PID of a hub: `hubstate/vrf.go`.
- `iglog/`: InterGuard's own log lines, `LEVEL: message key=value` with stable keys (`hub`,
  `interface`, `peer` = 8 base64 characters, `reason`, `error`, `from`, `to`). Use it for
  every new message outside `device/`; never log key material
  (`TestLogsHoldNoKeys`). Lines of the inherited wireguard-go code keep their format.

- `igctl` (`cmd/igctl/`): second binary. `genkey`/`pubkey`/`genpsk`, `show [--json]`
  (`hubstate`), `peer add|set|remove` (checked with `config.ParsePeer`, the rules of a
  `[Peer]` section, then one `set=1` through `hubstate.Set`; `add` writes the peer like
  the hub does at start, `hub.PeerUAPI`), `reload` (`hubctl.Reload`). Shared with
  `interguard`: `hubctl/` (hub names, lock and PID, reload client, config path),
  `buildinfo/` (version output). Exit status 0, 1 error, 2 usage.
- Metrics: atomic counters in `device/counters.go` (one-line hooks in `receive.go`,
  `send.go`, `timers.go`, `device.go`), reported by `get=1`, parsed by `hubstate`;
  `igctl metrics` / `igctl exporter` (`cmd/igctl/metrics.go`, `exporter.go`) write the
  Prometheus text format themselves (no dependency; golden test). The hub serves no HTTP
  (it runs in its WAN VRF). `contrib/systemd/interguard-exporter.service` runs the
  exporter with no capability (`setpriv` after `ip vrf exec`). Port 10064.
- Restores after outside changes (0.3.0): `hub/restore.go` (pure: `planRepair`, the fight
  guard, logs) and `hub/restore_linux.go` (netlink subscriptions, one goroutine per hub,
  repairs under the reload lock). The wanted state stays the device's (what `get=1`
  reports); each repair runs under the UAPI lock through `device.Peer.RepairInterface`
  (`device/peer_restore.go`: `Configure`, `Recreate` swaps in a new TUN and keeps the
  session). A missing VRF is `*device.VRFMissingError` from `ConfigureLink`: the interface
  is kept down without addresses, carrier down; `LinkStatus` (`AdminDown`, `VRFMissing`)
  is reported by `get=1` (`admin_down`) and the carrier reason. Interfaces set down by
  hand are left down until `interface_name` again (`igctl peer set --up`), a reload or a
  restart.
- Security checks (0.3.0): govulncheck, gosec (`tests/security/gosec.sh`) and 30 s of
  fuzzing in `ci.yml`; nightly govulncheck and 30 min per fuzz target in `security.yml`;
  CodeQL in `codeql.yml`; Dependabot (gvisor ignored, updated by hand). Fuzz targets:
  `config` (`FuzzParse`, `FuzzParseKey`), `device` (`FuzzIpcSet`), `cmd/igctl`
  (`FuzzPubkey`); failing inputs go in the package's `testdata/fuzz/`.
- Security regression tests (0.3.0), listed in `docs/testing.md`: `TestSecurity...` in
  `device/security_test.go` (unknown and removed peers, isolation, no keys in UAPI
  errors), the root package, `cmd/igctl`, `hub` (logs, integration tag), and the
  `security:` checks of `tests/hub-netns.sh` (modes, non-root socket access, anti-spoofing
  recipe from the doc). `unknown_peer_handshakes` counter: one-line hook in
  `device/noise-protocol.go`.
- Root tests in CI (0.3.0): `tests.yml` on push, pull requests (path filters) and nightly;
  BGP bench as a matrix of scenarios (keep `options:` in sync with `tests/bgp/run.sh`);
  `IG_TEST_LOGS` keeps logs for artifacts. Units hardened (system call filter, device
  allow list, `UMask=0077`...), exposure checked against `tests/package/exposure-max` by
  `tests/package/install-deb.sh`, which runs two hubs under their units
  (`IG_PKG_PRIVILEGED=1` adds `ip vrf exec` under the unit, rootful only). Every directive
  left out has a comment in the unit saying why.
- BGP bench `mesh` and `mesh-unnumbered` (0.3.0): `tests/bgp/setup-mesh.sh` builds
  `examples/mesh/` as it is (only the hub names change, scripted); checks in `run_mesh`
  of `tests/bgp/run.sh`. `gen.sh` also writes the unnumbered variant (`*-unnumbered.conf`),
  checked by `mesh_example_test.go`. Exporter with `MGMT_VRF`: step d of `multiwan`;
  `cmd/igctl/bindtodevice_bench.go` (build tag `interguard_bench`) stands in for
  `ip vrf exec` without real root, like `conn/bindtodevice_bench.go` for the hubs.
- AppArmor (0.3.0): `contrib/apparmor/usr.bin.interguard`, complain mode in the .deb
  (`postinstall.sh` loads it when AppArmor is enabled, `postremove.sh` unloads it; local
  include for site rules). Every rule commented with what needs it; a new file or
  capability the hub needs must be added there. Root tests load it in enforce mode
  (`tests/apparmor/enforce.sh`, test paths in the local include only; it refuses a
  dynamically linked binary) and fail on any denial: `hub-netns.sh`, the BGP bench, and
  hubs under the real unit on the runner (`tests/apparmor/systemd.sh`, job `systemd`).
  Binaries the tests run are built with `make build [TAGS=interguard_bench] [OUT=]`
  (static). Other processes' `environ` is read only by bench builds, of interguard
  processes only (`hubstate/vrf_bench.go`).
- Scale and soak tests (0.3.0): `tests/scale.sh`, `tests/soak.sh`, both on
  `tests/longrun/lib.sh` (own mount namespace, results directory, `summary.txt` per
  criterion, tarball, INCOMPLETE on SIGINT/SIGTERM, `--check-only`); peers are
  `tests/scalepeers` (build tag `interguard_bench`: N wireguard-go devices in one process).
  Long runs: `tests/LONGRUN.md`. The hub reports goroutines, heap, fds and RSS through
  `get=1` (`device/process.go`). Known: RSS grows towards the heap in use (8 MiB per peer
  of reserved packet buffers) as interfaces are recreated (`docs/testing.md`, "Results").
- Flood test (0.3.0): `tests/flood/` (build tag `interguard_bench`, never shipped; `make
  lint` vets that tag too), scenario `flood` of the BGP bench (`run_flood`), which loads the
  nftables recipes and the neighbour queue sysctl of `docs/operations.md`, "Protecting the
  UDP port", from the doc. Hub `wan1` pinned to 2 CPUs there, or it never goes under load.

Next steps up to 1.0.0 are in
[`docs/roadmap.md`](docs/roadmap.md).

To pull upstream fixes: `git fetch upstream && git merge upstream/master`, then rewrite any
new `golang.zx2c4.com/wireguard` imports to the InterGuard module path.

## Licensing and naming (important)

- Upstream wireguard-go is MIT licensed, Copyright (C) WireGuard LLC. When
  importing upstream code, **keep the upstream copyright headers in every file** and keep
  WireGuard LLC's copyright notice in `LICENSE` alongside the InterGuard one. Never strip
  or rewrite upstream SPDX/copyright headers.
- "WireGuard" is a registered trademark of Jason A. Donenfeld. Do not present InterGuard as
  an official WireGuard project, do not use the WireGuard logo, and do not name binaries,
  packages or modules `wireguard*`. Describing it as "a fork of wireguard-go" or
  "compatible with WireGuard" is fine.
- Our names: project `interguard`, daemon `interguard`, control tool `igctl`, config section
  `[Hub]` (never `[Interface]`), hubs named after their WAN (e.g. `wan1`,
  config `/etc/interguard/wan1.conf`), Go module `github.com/gilles67/interguard`.

## Architecture in one page

Inherited from wireguard-go and unchanged:

- `Device` owns the private key, the UDP bind (one v4 + one v6 socket), the peer map keyed
  by public key, and the index table.
- Incoming transport packets are matched to a peer by **receiver index**
  (`device.indexTable.Lookup`), handshakes by the decrypted static public key
  (`device.LookupPeer`). No IP lookup is involved, so UDP demultiplexing needs no change.
- Encryption is parallel, per-peer outbound/inbound queues keep ordering, GSO/GRO on Linux
  TUN is kept.

What InterGuard changes:

1. **TUN per peer**: `Peer` gets its own `tun.Device` and MTU, created when the peer is added
   and closed in `removePeerLocked`. Its name is `Prefix` + `Interface` (max 15 chars). The
   device-level TUN becomes optional.
2. **Send path**: `RoutineReadFromTUN` becomes per peer. No `allowedips.Lookup(dst)`: every
   packet read from a peer's TUN is for that peer.
3. **Receive path**: `RoutineSequentialReceiver` writes to `peer.tun`. The
   `allowedips.Lookup(src) == peer` check is removed for peers with their own TUN (needed for
   BGP prefixes and IPv6 link-local / BGP unnumbered). No per-peer source filter: `AllowedIPs`
   in `[Peer]` was removed in 0.2.0; anti-spoofing is nftables on each interface
   (`docs/operations.md`, "Anti-spoofing").
4. **Carrier**: `TUNSETCARRIER` follows handshake / session state.
5. **Config**: a wg-quick-like file where `[Interface]` is renamed `[Hub]`
   (`PrivateKey` or `PrivateKeyFile`, `ListenPort`, `Prefix`, `FwMark`, `OverlayVRF`), and
   `igctl`. UAPI gains device keys `prefix=`, `overlay_vrf=` and per-peer keys
   `interface_name=`, `mtu=`, `replace_addresses=`, `address=`, `vrf=`, `dead_timeout=`.
   `get=1` output stays compatible so `wg show` keeps working for keys, endpoints and
   handshakes.
6. **VRFs**: underlay, no config key: the hub is launched in its WAN VRF with
   `ip vrf exec <vrf> interguard ...`, so its UDP socket lives there; overlay, each peer interface is enslaved to its `VRF` (or the hub's `OverlayVRF`) via netlink, with addresses, MTU and link up
   done by the daemon. VRFs themselves are managed by the administrator.

## Working conventions

- Language: Go. The `go` line of `go.mod` is the newer of upstream wireguard-go's `go` line
  and the oldest Go minor release the Go team still supports (the two latest minors are
  supported; never a release candidate), as `1.N.0` so that any patch of it builds (or the
  later patch a dependency requires: 1.26.3 for gvisor). The
  `toolchain` line names the latest patch of that minor: CI and releases build with it
  (`setup-go` reads it). Move both on when a Go minor release drops out of support (each
  February and August) or after an upstream merge raises upstream's line: `go mod edit
  -go=1.N.0 -toolchain=go1.N.P`, then fix new `go vet` / staticcheck findings. Code,
  comments, commit messages and docs are in **English**.
- Dependencies: `go get -u` the direct ones, `go mod tidy`, `govulncheck ./...`. gvisor
  (`tun/netstack`, upstream code we don't use) has no releases and its default branch
  does not build with the go tool: take a commit of its `go` branch, the newest whose
  `go` line fits ours (now `3b87f090d`, 2026-10-08; the branch needs Go 1.27 since).
- Keep the diff against upstream small and localized (`device/`, `tun/`, `ipc/`, new
  packages). Prefer new files over rewriting upstream ones, so upstream fixes can be merged.
- Do not change the wire protocol or the cryptography. Anything that would make us
  incompatible with a standard WireGuard peer is a bug.
- Format with `gofmt`, vet with `go vet ./...`, test with `go test ./...`.
- Unit tests use the in-memory `tun/tuntest` device; extend `device/device_test.go` style
  tests for per-peer TUNs rather than requiring root.
- Integration tests (network namespaces, VRFs, FRR/BGP) need root and a Linux host; keep
  them behind a build tag (e.g. `//go:build integration`) so `go test ./...` stays
  unprivileged.

## Commands

```sh
make                 # build ./interguard and ./igctl (static, version from git describe)
go test ./...        # unit tests
make lint            # gofmt, go vet, staticcheck
make package         # .deb/.rpm/tarballs in dist/ (goreleaser snapshot)
./interguard check examples/wan1.conf
./igctl show                                   # running hubs (root)
```

Tests that need root (real interfaces). As a normal user they run in a user namespace, so
nothing on the host changes:

```sh
unshare -Urn go test -tags integration ./hub ./tun ./conn   # netlink, TUNSETCARRIER, VRF sockets
tests/hub-netns.sh                             # hub + 2 wireguard-go peers in netns
tests/bgp/run.sh                               # BGP/BFD failover bench with FRR, incl. multi-WAN
go test -race ./...                            # needs gcc (cgo)
```

Security checks (no root; `make security-tools` installs the pinned govulncheck and gosec):

```sh
make vulncheck       # govulncheck ./...
make gosec           # blocking on our packages, SARIF report on inherited ones
make fuzz            # every fuzz target, FUZZTIME=30s each (FUZZ_TARGETS in the Makefile)
```

gosec: `// #nosec G304 -- reason` on the line, rule ID and reason required (`make lint`).
A new package goes into `OWN` or `INHERITED` in `tests/security/gosec.sh`. GitHub Actions:
`permissions: {}` at the top, per-job permissions, actions pinned by commit SHA with the
version in a comment.

See [`docs/testing.md`](docs/testing.md) for prerequisites and how to read the results.

`make lint` must stay clean: CI runs it. Checks that only fire on inherited upstream code
are turned off per directory (`device/staticcheck.conf`, `conn/staticcheck.conf`).

Releases: add the changes to `CHANGELOG.md` under `[Unreleased]` as they land. Never push
`--tags` (upstream wireguard-go tags are in the local repo); push only `v*` tags. See
`docs/testing.md`, "Making a release".

Note: on the dev machine `app0`, Go is installed in `~/.local/go` (PATH set in
`~/.profile`).

## Docs map

- [`README.md`](README.md): what it is, quick start for users.
- [`docs/design.md`](docs/design.md): design, rationale and implementation plan.
- [`docs/roadmap.md`](docs/roadmap.md): versions from 0.2.0 to 1.0.0 and what 1.0.0 promises.
- [`docs/configuration.md`](docs/configuration.md): config file and UAPI keys (draft).
- [`docs/testing.md`](docs/testing.md): test levels, the FRR BGP bench (`tests/bgp/`).
- [`docs/multi-wan.md`](docs/multi-wan.md): one hub per WAN VRF, systemd, WAN preference.
- [`docs/mesh.md`](docs/mesh.md): InterGuard on every router of a full mesh, rules and traps,
  BGP unnumbered (tested); example in `examples/mesh/`, generated by its `gen.sh` and
  checked by `mesh_example_test.go`.
- [`docs/operations.md`](docs/operations.md): install, first config, systemd, logs, status,
  upgrade, uninstall, troubleshooting.
- [`CHANGELOG.md`](CHANGELOG.md), [`NOTICE`](NOTICE).

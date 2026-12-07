# Changelog

All notable changes to InterGuard are listed here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and versions follow
[Semantic Versioning](https://semver.org/spec/v2.0.0.html). Before 1.0.0, a minor version
(0.2.0) may change the config file or the command line; the changelog says how.

## [Unreleased]

### Security

- **A flood of handshake initiations from spoofed addresses of a hub's WAN subnet could
  stall all of its tunnels.** Found by the new flood test. Under load, the hub answers each
  initiation with a cookie reply; replies to addresses that nobody uses on the WAN subnet
  wait for an ARP answer in the kernel, and those waiting packets fill the send buffer of
  the hub's UDP socket, so that nothing else is sent: in the bench, both BGP sessions of
  the flooded hub dropped 5 times in 15 s. It needs an attacker who knows the hub's public
  key (it is not secret) and can send packets with spoofed source addresses of the WAN
  subnet at about 20,000 per second; point-to-point WANs (PPPoE) and spoofed addresses
  outside the subnet are not affected. It is not specific to InterGuard: wireguard-go
  behaves the same. **Fix: set a short neighbour queue on the WAN interfaces**
  (`unres_qlen_bytes = 4096`, `docs/operations.md`, "Spoofed floods and the neighbour
  queue"), or use one of the nftables recipes of the same section. The mesh example's
  sysctl file sets it.

### Added

- **AppArmor profile** for `/usr/bin/interguard` (`/etc/apparmor.d/usr.bin.interguard`),
  installed by the .deb in complain mode (logged, not blocked) and loaded when AppArmor is
  enabled; site additions in `/etc/apparmor.d/local/usr.bin.interguard`. It allows
  reading `/etc/interguard/`, `/dev/net/tun`, `/run/interguard/`, the UAPI sockets, the
  hubs' cgroups and what the Go runtime needs, `CAP_NET_ADMIN` and `CAP_NET_BIND_SERVICE`,
  and no program but `interguard` itself: key files must therefore be under
  `/etc/interguard/`. It never loads a kernel module and loads no shared library (the
  released binaries are static). Lifecycle signals (stop, reload, `CONT` after `TERM`) are
  accepted from any sender (a container's systemd carries its runtime's label). Sockets created in another mount
  namespace (systemd's sandbox, `ip netns exec`) are reached (`attach_disconnected`). The
  root tests run the hub confined in enforce mode, by the BGP bench, the namespace test
  and hubs under the real systemd unit (`tests/apparmor/systemd.sh`), and fail on any
  denial. See `docs/operations.md`, "AppArmor". `interguard status` no longer reads other
  processes' environment (only the bench's test build does, and only of interguard
  processes).
- `make build TAGS=... OUT=...`: the bench build, static like releases.

- **The hub restores its interfaces after outside changes** (netlink events): an
  interface deleted by hand is created again (the WireGuard session is kept), removed or
  added addresses, a changed MTU, an interface moved out of its VRF are put back, each
  restore logged (`INFO: interface restored ... restored=address found="..."`) and
  counted (`interguard_interface_restores_total`, `interface_restores` in `get=1`). An
  interface set down by hand is left down, shown as `admin down` by `interguard status`
  and `igctl show` (`admin_down` in `get=1` and the JSON, metric
  `interguard_interface_admin_down`), until `igctl peer set HUB --interface NAME --up`
  (new), a reload or a restart. If something keeps changing an interface (more than 5
  restores in 60 s), the hub stops restoring it for 5 minutes and logs an error: see
  "Keep network managers away from InterGuard interfaces" in `docs/operations.md` for
  systemd-networkd and NetworkManager.

- Counter of handshake initiations from a key that is not a peer of the hub:
  `unknown_peer_handshakes` in `get=1`, `interguard_hub_unknown_peer_handshakes_total` in
  `igctl metrics`. It shows a site configured with a wrong key, or a peer removed from the
  hub but not from the site.
- Security regression tests (`TestSecurity...`, and the `security:` checks of
  `tests/hub-netns.sh`): unknown and removed peers, isolation between peer interfaces in
  both directions, `interguard check` warnings, no key material in any output, modes of
  the UAPI socket and of `/run/interguard`, a non-root user refused by the socket, the
  nftables anti-spoofing recipe loaded from `docs/operations.md` (IPv6 now checked too).
  `docs/operations.md` lists the expected modes ("Files and permissions").
- BGP bench: `mesh` scenario, `examples/mesh/` as it is (three routers, two WANs each, 24
  BGP sessions with BFD): preferred paths, WAN failover, transit through the third router,
  reload without flap, each with its measured time; `mesh-unnumbered`, the same with BGP
  unnumbered, which passes every check: the example now has the unnumbered variant
  (`ROUTER/wan1-unnumbered.conf`, `wan2-unnumbered.conf`, `frr-unnumbered.conf`, made by
  `gen.sh`). The `multiwan` scenario also runs the exporter the way its unit does with
  `MGMT_VRF`, and checks it serves both hubs in the management VRF only.
- `docs/operations.md`, "Protecting the UDP port": nftables recipes for an allowlist of the
  sites' addresses and a per-source rate limit on handshake initiations only (data passes
  freely), written for hubs in a WAN VRF (match the WAN interface in `prerouting`: there a
  packet for a VRF socket is seen twice, with the WAN interface and with the VRF device),
  the neighbour queue setting, why there is no fail2ban or CrowdSec profile, and what to
  alert on. Both recipes are tested as written.
- BGP bench: `flood` scenario. A test-only flood program (`tests/flood`) sends handshake
  initiations with an invalid or a valid `mac1` (answering cookie replies like a real
  attacker), or from spoofed sources; established tunnels keep their carrier, BGP and BFD
  sessions, and the hub's counters move as expected. The rate of the valid floods is
  calibrated on the machine (the hub must stay under load), and the checks count only
  what the hub received, so that they hold on CI runners as on a workstation. The flood
  stops at its deadline even on a starved machine, and the check of recipe 2 uses the
  flood's measured duration and each source's count. The bench
  logs belong to the user who ran `sudo`, and no private key may be in them.
- Root tests in GitHub Actions on every push to `main`, on pull requests that touch the
  code, and every night: integration tests, `tests/hub-netns.sh`, the BGP bench (one job
  per scenario), the package install test; logs kept as artifacts when one fails.
- Automated security checks in GitHub Actions: govulncheck on every push and every
  night, gosec (blocking on InterGuard's own code), fuzzing of the config parser, the key
  decoding, UAPI `set=1` and `igctl pubkey` (30 s per target on every push, 30 minutes
  every night), CodeQL, and Dependabot for Go modules and actions. `make vulncheck`,
  `make gosec`, `make fuzz` run them locally (docs/testing.md, "Security checks").

- **The hub reports its own resource use**: `get=1` keys `process_goroutines`,
  `process_heap_bytes`, `process_open_fds` and `process_resident_bytes`, exported by
  `igctl metrics` and the exporter as `interguard_process_goroutines`,
  `interguard_process_heap_bytes`, `interguard_process_open_fds` and
  `interguard_process_resident_memory_bytes`. The heap in use counts the packet buffers
  each peer interface reserves, mostly never touched: watch the resident memory.
- **Scale and soak tests**: `tests/scale.sh` (one hub, 200 peers by default: start,
  reloads, stop, resources, latency) and `tests/soak.sh` (10 peers for 72 h by default,
  with rekeys, flaps, reloads, interfaces deleted by hand and temporary peers), each with
  a `summary.txt` of PASS/FAIL per criterion, a tarball of everything needed to judge the
  run, `--check-only`, and `tests/LONGRUN.md` to run them for days. CI runs the scale test
  with 50 peers on every push, and the soak test for 15 minutes every night.

### Fixed

- **With many peers, some of them stopped sending** after the hub started (seen with 200
  peers): every peer interface listens to the link events of the namespace, and the burst
  of a start overflowed their netlink sockets; the overflow was taken as a read error of
  the interface, which stopped the peer's sender for good. The overflow is now ignored
  (only events were lost).

### Changed

- **Keys must be in canonical base64**, as `wg` and `igctl` print them: 44 characters.
  Found by fuzzing: a key with a carriage return or a line feed inside, or with non-zero
  unused bits in its last character, was accepted as another spelling of a valid key.
  Keys made by `wg genkey`, `wg pubkey` or `igctl` are not affected.
- `igctl metrics` never writes a label without its value, and `interguard status --json`
  and `igctl show --json` fail (exit status 1) when the output cannot be written.
- GitHub Actions: every action pinned by commit SHA, and token permissions set per job.
- **Hardened systemd units.** `interguard@.service` gets a system call filter, a device
  allow list (`/dev/net/tun`), `MemoryDenyWriteExecute`, `RestrictNamespaces`,
  `ProtectClock`, `ProtectKernelLogs`, `ProtectHostname`, `ProtectProc=invisible`,
  `UMask=0077` and more: its `systemd-analyze security` exposure goes from 5.9 to 2.7.
  The exporter's goes from 4.2 to 2.7. `/run/interguard` is now mode 700 and its lock
  files 600. A drop-in that needs more must loosen these explicitly
  (`docs/operations.md`, "Hardening of the units").
- **A missing overlay VRF no longer stops the hub.** The interface is kept down, without
  addresses and out of any VRF (so nothing leaks into the main table), with carrier down
  (`VRF vrf-core missing`), and comes up in the VRF as soon as it exists; the same when
  the VRF is deleted later. Before, the hub refused to start. `igctl peer set --vrf` to a
  VRF that does not exist is now accepted the same way; a reload still refuses it. A name
  taken by a link that is not a VRF is still an error.

- **Building needs Go 1.26.3 or newer** (was 1.23.1, the version of upstream
  wireguard-go). The module follows the oldest Go release still supported by the Go team
  (1.26; its patch 3 is the minimum gvisor needs); CI and release binaries are built with
  Go 1.26.11 (`toolchain` line of `go.mod`).
- Dependencies updated: golang.org/x/crypto 0.60.0, x/net 0.63.0, x/sys 0.50.0, gvisor
  (used only by `tun/netstack`) to its newest `go` branch commit that builds with Go 1.26. The upstream base is
  unchanged: wireguard-go `b3bc704`, still the head of its `master` branch.

## [0.2.1] - 2026-12-05

### Fixed

- **Carrier stuck down after the first handshake on a loaded machine.** The carrier of a
  peer interface is driven by a goroutine started when the interface is created; it took
  its starting point (bytes received, last handshake) when it first ran, not when the
  interface was created. When it first ran after the first handshake, as can happen on a
  busy router, that handshake counted as old: with a `DeadTimeout` the carrier stayed down
  until the peer sent something more, and without one it came up with the reason
  `receiving on the current session` instead of `handshake completed`. The starting point
  is now taken when the interface is created, and a new session key also counts as a new
  handshake. Seen as an intermittent failure of `TestCarrierDeadTimeout` in CI.

## [0.2.0] - 2026-12-05

Live changes and control: config changes apply with `systemctl reload`, `igctl` replaces
wireguard-tools on a hub, Prometheus metrics, a mesh guide. Before 1.0, this minor version
changes the config file: read "Upgrading from 0.1.0" first.

### Upgrading from 0.1.0

In this order, on each router:

1. **Remove `AllowedIPs` from every `[Peer]`** of `/etc/interguard/*.conf`, before
   upgrading: 0.2.0 refuses a config that still has it, so the hub would not start again
   (0.1.0 runs fine without it). If you relied on it as a source filter, use the nftables
   recipe of `docs/operations.md`, "Anti-spoofing". After the upgrade, `interguard check`
   names any line left.
2. **Install the new package.** It runs `systemctl daemon-reload`, so that systemd sees the
   unit's new `ExecReload`; after installing from the tarball, copy the new
   `interguard@.service` and run `systemctl daemon-reload` yourself. Running hubs keep the
   old binary and are not restarted: the package lists them.
3. **Restart each hub** when convenient (`systemctl restart interguard@wan1`): this cuts
   its tunnels for a moment. From then on, a change of the config file is applied with
   `systemctl reload interguard@wan1`, without a restart.
4. **Update what reads the logs**: InterGuard's own lines changed format (carrier, start,
   reload, endpoint resolution; see "Changed"). Scripts or alerts that matched
   `w1-paris: carrier down (...)` must match
   `INFO: carrier down hub=wan1 interface=w1-paris reason="..."`. Scripts that parse
   `interguard status` should use `interguard status --json` instead.
5. **wireguard-tools is no longer suggested** by the packages: `igctl genkey`, `pubkey`,
   `genpsk` and `show` replace `wg` on a hub. An existing wireguard-tools install stays and
   keeps working; install it yourself where scripts still need `wg`.
6. A `[Peer]` with `VRF = off` now means "no VRF": a VRF actually named `off` cannot be
   used any more (rename it).

Optional: keep keys out of the config files with `PrivateKeyFile` / `PresharedKeyFile`,
set the overlay VRF once per hub with `OverlayVRF`, and enable the Prometheus exporter
(`interguard-exporter.service`, see `docs/operations.md`, "Metrics").

### Added

- **Live reload**: `systemctl reload interguard@HUB` (or `interguard reload HUB`, or SIGHUP)
  reads the config file again and applies only the differences: peers added, removed or
  changed (endpoint, keys, keepalive, dead timeout, MTU, addresses, VRF), `OverlayVRF`,
  `FwMark`. Peers that did not change keep their interface, session and carrier, so the
  BGP sessions of the other sites stay up. An invalid file, or a change of `PrivateKey`,
  `ListenPort` or `Prefix` (which need a restart), fails the reload and changes nothing.
  Settings changed live through UAPI are brought back to the file. Each reload logs its
  changes and a summary, and writes its result to `/run/interguard/HUB.reload`. The
  systemd unit gains `ExecReload`.
- **`igctl`**, a second binary in the same packages, so that a hub needs no
  wireguard-tools: `igctl genkey`, `pubkey`, `genpsk` (same input and output as `wg`);
  `igctl show [--json] [HUB...]` (keys, endpoints, handshakes, transfer, and per peer its
  interface, carrier and reason, VRF, MTU and addresses; `--json` is the
  `interguard status --json` document); `igctl peer add|set|remove HUB ...` to change one
  peer live, checked with the config file's rules (the change is lost at the next reload
  or restart unless the file is changed too, and `igctl` says so); `igctl reload HUB`.
  See `docs/operations.md`, "igctl".
- **UAPI `set=1` extension keys**, applied live without recreating the interface, so the
  peer keeps its session, carrier and BGP session: device keys `prefix` and `overlay_vrf`
  (moves every interface that inherits it), peer keys `interface_name` (creates the
  interface of a new peer), `mtu`, `replace_addresses`, `address`, `vrf` (`off`, a name, or
  empty to inherit) and `dead_timeout`. `get=1` reports them after the standard keys, so
  `wg show` and `wg showconf` keep working. The hub now starts by sending its whole config
  file through the same path. See `docs/configuration.md`, "UAPI extensions".
- **`OverlayVRF`** in `[Hub]`: default overlay VRF (where BGP runs) of every peer interface
  of the hub. `VRF` in `[Peer]` overrides it, and `VRF = off` keeps one interface out of
  any VRF; a VRF named `off` is therefore not allowed. `interguard check` prints the VRF
  each interface ends up in, with `(from OverlayVRF)` when inherited, and the hub's WAN
  VRF from `HUB.env`; it warns when the overlay VRF and the WAN VRF are the same.
- **`PrivateKeyFile`** in `[Hub]` and **`PresharedKeyFile`** in `[Peer]`: read the key from a
  file (as written by `wg genkey` / `wg genpsk`), relative to the config file's directory,
  instead of writing it in the config. `interguard check` warns when the config file or a
  key file can be read or written by group or others, is not owned by root (when checked as
  root), or when a key file is outside `/etc/interguard/`. Warnings never make `check`
  fail. The examples and `hub.conf.example` now use `PrivateKeyFile` and `OverlayVRF`.
- **`interguard status --json`**: the state of every running hub (or the ones named) as one
  JSON document, an API from 1.0.0 on (`"schema": 1`, snake_case, RFC 3339 UTC times,
  `null` for absent values, no key material). Documented in `docs/operations.md`, "Status".
- **Prometheus metrics**, served outside the hubs (which run in their WAN VRF):
  `igctl metrics [--output FILE] [HUB...]` for the node_exporter textfile collector, and
  `igctl exporter` (HTTP `/metrics`, `127.0.0.1:10064` by default), run by the new
  `interguard-exporter.service` with `/etc/interguard/exporter.env` (`LISTEN`, `MGMT_VRF`
  for `ip vrf exec`, `HUBS`), shipped but not enabled. Per hub: `interguard_hub_up`,
  invalid `mac1` packets, rate-limited handshakes, cookie replies, time under load; per
  peer: bytes, last handshake, carrier state and changes, handshakes without answer. See
  `docs/operations.md`, "Metrics", with example alert rules.
- **Counters in UAPI `get=1`** (ignored by `wg`): device keys `invalid_mac1_packets`,
  `rate_limited_handshakes`, `cookie_replies_sent`, `under_load_seconds`, `under_load`;
  peer keys `handshake_timeouts`, `carrier_up_changes`, `carrier_down_changes`
  (`docs/configuration.md`).
- **Mesh guide and example**: `docs/mesh.md` (when to use a mesh, one private key per hub,
  W x W tunnels per pair and the count table, interface names, NAT, keepalives,
  forwarding, `rp_filter`, anti-spoofing, `OverlayVRF`, systemd-networkd with FRR; BGP
  unnumbered over IPv6 link-local, tested between two hubs) and `examples/mesh/`: three
  routers with two WANs each, 12 tunnels, hub configs and example keys, FRR (eBGP and BFD
  in `vrf-core`, wan1-wan1 preferred, transit through the third router last),
  systemd-networkd and sysctl files, generated by `examples/mesh/gen.sh` and checked by a
  test.

### Changed

- **The packages no longer suggest `wireguard-tools`**: `igctl` generates keys and shows
  hubs. `wg` still works on a hub for keys, endpoints and handshakes. The docs and
  examples use `igctl`.
- `interguard status` (and `igctl show`) report a stopped hub as
  `hub wan1 is not running (no socket /var/run/wireguard/wan1.sock)`.
- **Log format** of InterGuard's own lines (carrier, start, reload, endpoint resolution):
  `LEVEL: message key=value ...` with stable keys (`hub`, `interface`, `peer`, `reason`,
  `error`, `from`, `to`), for example
  `INFO: carrier up hub=wan1 interface=w1-paris reason="handshake completed"`, instead of
  `INFO: (wan1) DATE w1-paris: carrier up (handshake completed)`. Filter with
  `journalctl -g 'interface=w1-paris'`. Lines from the code inherited from wireguard-go are
  unchanged. Scripts that matched the old carrier lines must be updated. `LOG_LEVEL` keeps
  its values and meaning (documented in `docs/operations.md`, "Logs").
- **An `Endpoint` host name that does not resolve no longer stops the hub** (at startup or
  on reload): the peer is created without endpoint, and the name is retried in the
  background (5 s, doubling, up to 2 min). Resolved names are checked again every 30 s
  while the peer has no recent handshake, and the endpoint follows a changed address, as
  wireguard-tools' `reresolve-dns.sh` does. The hub says once when no DNS server answers
  from its WAN VRF (for example systemd-resolved's `127.0.0.53`); see
  `docs/multi-wan.md`, "DNS and the WAN VRF".
- A change of the config file no longer needs a restart: use `systemctl reload` (see
  `docs/operations.md`, "Changing the configuration"). The packages run
  `systemctl daemon-reload` so that systemd sees the unit's new `ExecReload`; after
  installing from the tarball, run it yourself.

### Removed

- **`AllowedIPs` in `[Peer]`** (the optional source filter). It does not fit routers running
  BGP: it had to list every prefix a site may announce, and it dropped legitimate traffic
  when BGP sent a site's traffic through another site during a failover. Peers with their
  own interface now always accept any source address; `interguard check` and the hub
  refuse a config that still has the key. `interguard check` no longer prints a
  `source filter` line.
  Migration: delete the `AllowedIPs` lines from `[Peer]`; use the nftables recipe in
  `docs/operations.md`, "Anti-spoofing", if you relied on them.

### Known limitations

- A missing overlay VRF still stops a hub from starting, and the hub does not react when
  one of its interfaces is deleted or changed by hand; both are planned for 0.3.0
  (netlink events).
- Linux only (kernel 5.0 or newer).

## [0.1.0] - 2026-12-01

First release. InterGuard is a fork of wireguard-go, based on upstream commit `b3bc704`.

### Added

- **One network interface per peer** on one UDP port and one private key (a *hub*). Packets
  written to a peer's interface go to that peer; packets from that peer come out of it. No
  AllowedIPs routing, so BGP, BFD and OSPF run on each interface like on any link.
- **Config file** `/etc/interguard/HUB.conf` with `[Hub]` (`PrivateKey`, `ListenPort`,
  `Prefix`, `FwMark`) and `[Peer]` sections (`Interface`, `Address`, `MTU`, `VRF`,
  `Endpoint`, `PersistentKeepalive`, `DeadTimeout`, optional `AllowedIPs` source filter).
- **Interface setup by the daemon**: addresses, MTU, overlay VRF and link up through
  netlink; interfaces are removed when the hub stops.
- **Carrier** follows the tunnel: down until a handshake, down again when the session ends
  or when nothing is received for `DeadTimeout`. Each change is logged with its reason.
- **Multi-WAN**: one hub per WAN uplink, started in that WAN's VRF with `ip vrf exec`; several
  hubs may share a port across VRFs. A lock per hub and a check of interface names stop two
  hubs from colliding.
- **Commands**: `interguard HUB` (daemon), `interguard check FILE`,
  `interguard status [HUB...]` (per-interface carrier, handshake, traffic and WAN VRF),
  `interguard version`.
- **systemd** template unit `interguard@.service`, with `WAN_VRF` read from
  `/etc/interguard/HUB.env`.
- **Packages**: static binaries for linux/amd64 and linux/arm64, `.deb` and `.rpm`
  packages, SHA256 checksums.
- **Tests**: kernel integration tests, a network-namespace test against standard
  wireguard-go peers, and a BGP/BFD failover bench with FRR, including multi-WAN.
- **Docs**: design, configuration, multi-WAN, testing and operations guides; commented
  example config and the `examples/multi-wan/` setup.

### Known limitations

- The UAPI extension keys and the `igctl` control tool are not implemented yet: the
  config file is the only way to set up interfaces, and a change needs a restart of the hub.
- Linux only (kernel 5.0 or newer).

[Unreleased]: https://github.com/gilles67/interguard/compare/v0.2.1...HEAD
[0.2.1]: https://github.com/gilles67/interguard/compare/v0.2.0...v0.2.1
[0.2.0]: https://github.com/gilles67/interguard/compare/v0.1.0...v0.2.0
[0.1.0]: https://github.com/gilles67/interguard/releases/tag/v0.1.0

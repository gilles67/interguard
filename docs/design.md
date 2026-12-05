# InterGuard design

Status: draft, 2026-11-30. Based on a reading of wireguard-go at commit `b3bc704`.

## Summary

An InterGuard **hub** is one wireguard-go daemon with one private key, one
listening UDP port, and **one TUN interface per peer**. Cryptokey routing by AllowedIPs is
removed on the interface side: whatever leaves a peer's interface goes to that peer,
whatever arrives from a peer leaves through its interface. Each interface is an ordinary
point-to-point link that can be placed in a Linux VRF and run BGP (or OSPF, BFD) like any
other link.

The UDP side barely changes. Incoming packets are already demultiplexed without looking at
IP addresses: transport packets are bound to a peer by receiver index
(`device.indexTable.Lookup(receiver)` in `receive.go`) and handshakes by the decrypted static
public key (`device.LookupPeer`). AllowedIPs are only used in two places, both on the TUN
side, so the change is localized.

## Multi-WAN use case

A router often has several Internet uplinks, each kept in its own VRF (`vrf-wan1`,
`vrf-wan2`...). InterGuard runs **one hub per WAN**, started inside
that WAN's VRF with `ip vrf exec vrf-wan1 interguard wan1`. Each hub creates one interface per remote site, named with a
per-hub prefix (`w1-paris`, `w2-paris`...), and these overlay interfaces are placed
in the VRF where BGP runs. BGP then sees, for every remote site, one session per uplink, and
picks or balances paths with its usual tools; carrier and BFD take a session down when its
uplink fails.

```
             vrf-wan1                         vrf-wan2
   uplink 1 --- hub wan1     uplink 2 --- hub wan2
                 |- w1-paris  \                     |- w2-paris  \
                 '- w1-lyon    \                    '- w2-lyon    \
                                +------ vrf-core (BGP) -----------+
```

## Current wireguard-go architecture

- `Device` holds the private key, the UDP bind (`net.bind`, one v4 + one v6 socket), the peer
  table keyed by public key, **one global AllowedIPs trie**, the index table, and **a single
  TUN** (`device.tun.device`).
- Send (`send.go`, `RoutineReadFromTUN`): one goroutine reads the TUN in batches, looks up
  each packet's destination with `allowedips.Lookup(dst)` to find the peer, then queues it
  for that peer's encryption.
- Receive (`receive.go`): `RoutineReceiveIncoming` reads UDP, finds the keypair by receiver
  index and decrypts; then `RoutineSequentialReceiver` (one per peer) checks
  `allowedips.Lookup(src) == peer` and writes to the single TUN.
- Configuration: text UAPI over a unix socket (`/var/run/wireguard/<name>.sock`), used by `wg`.

## Changes

### 1. One TUN per peer

- Add `tun tun.Device` (and `mtu`) to `Peer`. The TUN is created when the peer is added and
  destroyed when it is removed (`removePeerLocked`).
- The interface name is the hub `Prefix` followed by the peer's `Interface` name
  (`w1-` + `paris` = `w1-paris`), within the 15-character Linux limit.
- The device-level TUN becomes optional: the daemon no longer needs a `wg0` interface and is
  identified by its UAPI socket name (e.g. `wan1`).
- `BatchSize()` and MTU / up / down event handling (`tun.go`) move to the peer level.

### 2. Send: one reader goroutine per TUN

- `RoutineReadFromTUN` becomes a peer method. No route lookup: every packet read from the
  peer's TUN is for that peer. The rest of the pipeline (staging, parallel encryption queue,
  sequential outbound queue, send through the shared bind) is unchanged.
- Cost: one extra goroutine per peer, negligible up to several hundred peers.

### 3. Receive: write to the peer's TUN

- `RoutineSequentialReceiver` writes to `peer.tun` instead of `device.tun.device`.
- The AllowedIPs source address check is removed by default (equivalent to
  `0.0.0.0/0, ::/0` on every interface). This is required for BGP, which announces arbitrary
  prefixes, and for IPv6 link-local addresses (BGP unnumbered).
- No per-peer source filter. One existed in 0.1.0 (`AllowedIPs` in `[Peer]`, a small trie
  per peer) and was removed in 0.2.0: a fixed list must repeat every prefix a site may
  announce, and it drops legitimate traffic when BGP sends a site's traffic through another
  site during a failover. Anti-spoofing belongs to the firewall, per interface: see the
  nftables recipe in [operations.md](operations.md#anti-spoofing).

### 4. Shared UDP and demultiplexing

- Unchanged within a hub: one bind, one port, one private key. The peer is
  identified by its public key at handshake time, then by receiver index. Endpoint roaming
  works as today.
- Underlay VRF: no code needed. The hub is launched with `ip vrf exec <wan-vrf>`,
  so its UDP socket is created inside that VRF (fwmark stays available as in WireGuard).
  One hub per WAN VRF, and several hubs may use the same port number since
  their sockets live in different VRFs.
- Later variant: several private keys / ports in the same daemon. Not needed for v1.

### 5. Link state (for BGP)

- Set the TUN carrier (`TUNSETCARRIER` ioctl, kernel 5.0+) down until a valid handshake is
  established, and down again when the session expires (no handshake within
  `RejectAfterTime`, or missed keepalives). The kernel then reports `NO-CARRIER`, connected
  routes are withdrawn and BGP/BFD react quickly. Key for multi-WAN failover.

### 6. Configuration

- The wg-quick `[Interface]` section is renamed `[Hub]`, since it no longer
  describes an interface but the shared UDP side. It gains `Prefix`, and in 0.2.0
  `OverlayVRF` (default overlay VRF of the peer interfaces) and `PrivateKeyFile`.
- UAPI extended with device keys `prefix=`, `overlay_vrf=` and per-peer keys
  `interface_name=`, `mtu=`, `replace_addresses=`, `address=`, `vrf=`, `dead_timeout=`,
  applied live (done in 0.2.0). `device/` parses them and keeps the wanted state; an
  `InterfaceManager` set by `hub/` does the TUN and netlink work, so `device/` stays free of
  netlink. The hub starts by sending its whole config as one `set=1`, so creating an
  interface at startup and live is the same code. See [configuration.md](configuration.md).
- `wg setconf` / `wg set` do not know these keys. Hence a small `igctl` tool and/or a config
  file read by the daemon. `wg show` stays usable for keys, endpoints and handshakes because
  `get=1` output stays compatible.

### 7. VRF placement

- Underlay: chosen at launch with `ip vrf exec` (see 4); the daemon does nothing special.
- Overlay: the daemon creates each peer's TUN, then if `VRF` is set does the equivalent of
  `ip link set w1-paris master vrf-core` via netlink, adds addresses and brings the link up.
  VRFs themselves are managed by the administrator; a missing one keeps the interface down
  until it exists (open question 2).
- Alternative without netlink in the daemon: per-peer `PostUp` hooks calling `ip`. Simpler
  but less robust.

## Implementation plan

1. Fork wireguard-go (MIT), new Go module. **Done.**
2. TUN per peer and removal of the AllowedIPs lookup on send and receive; adapt unit tests
   (`device_test.go` uses `tuntest`). **Done** (`device/peer_tun.go`, `Peer.AttachTUN`;
   peers without their own TUN keep the upstream behaviour).
3. Per-peer UAPI keys, `prefix`, and a daemon without a global TUN. **Done** (`hub/`,
   `main.go`, `device/uapi_interguard.go`, 0.2.0).
4. Carrier handling tied to handshake state. **Done** (`device/peer_carrier.go`,
   `tun/carrier_linux.go`, `DeadTimeout`, `interguard status`).
5. Netlink: addresses, MTU, overlay VRF. **Done** (`hub/netlink_linux.go`).
6. `igctl` / config file with `[Hub]`. **Done** (`config/`, `cmd/igctl/`).
7. Linux integration test: namespaces, two hubs in two WAN VRFs, two remote peers,
   FRR running BGP on each interface, failover when one WAN goes down. **Done**:
   `tests/hub-netns.sh` (one hub, two wireguard-go peers, ping, VRF, any source accepted
   and the nftables anti-spoofing recipe, peer removal) and `tests/bgp/` (one hub, two FRR sites, eBGP + BFD, failover when a site
   goes down, also with the peer interfaces in a VRF), and the `multiwan` scenario: two hubs
   in two WAN VRFs, two sites over both WANs, failover from WAN 1 to WAN 2 and back; see
   [testing.md](testing.md) and [multi-wan.md](multi-wan.md). A `mesh` scenario follows in
   0.3.0.
8. Packaging and first release (0.1.0): static binaries, .deb/.rpm, systemd unit, CI and
   draft releases on GitHub. **Done** ([operations.md](operations.md)).

The plan from 0.1.0 to a stable 1.0.0 is in [roadmap.md](roadmap.md): 0.2.0 (live reload,
`igctl`, metrics, mesh guide) is done; robustness, performance and the 1.0 freeze follow.

## Caveats

- Compatibility: the remote side can stay a standard WireGuard (kernel or wireguard-go). It
  only needs `AllowedIPs = 0.0.0.0/0, ::/0` for the hub key on a dedicated
  interface. The wire protocol is unchanged. Both sides can also run InterGuard
  ([mesh.md](mesh.md)).
- Performance: parallel encryption and Linux TUN GSO/GRO are kept, so no regression is
  expected; wireguard-go is still slower than the kernel module.
- Within one hub, each peer needs a unique public key. With one hub per
  WAN, a remote router reached over two WANs has one interface per hub on its side
  (for example two WireGuard interfaces on two ports).

## Open questions

1. Config: daemon-read config file + `igctl`, or raw UAPI only with `ip` hooks?
   Decided: the daemon reads the config file and does the netlink setup itself.
2. Should the daemon create missing VRFs, or only attach interfaces to them?
   Decided (0.3.0): only attach. A missing VRF is not an error: the interface is kept
   down, out of any VRF and without addresses (so nothing leaks into the main table), with
   carrier down, until the VRF exists; the hub watches netlink and enslaves it then
   (`hub/restore.go`, [operations.md](operations.md#what-the-hub-restores)). Creating
   VRFs would mean choosing their routing tables, which belongs to the network
   configuration.
3. Per-peer optional source filter in v1? Decided: no. Implemented in 0.1.0 (`AllowedIPs` in
   `[Peer]`, kept in a per-peer trie), removed in 0.2.0 because it does not fit BGP
   routers (see change 3); anti-spoofing is done with nftables on each interface.
4. One process per hub is assumed (one systemd unit per WAN, each wrapped in
   `ip vrf exec`). Several hubs in one process would need per-socket VRF binding
   and is out of scope for v1. Implemented that way: `interguard@.service`, one lock per
   hub, see [multi-wan.md](multi-wan.md).

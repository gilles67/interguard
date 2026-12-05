# Configuration (draft)

Status: draft. The config file and `interguard check` are implemented, and the daemon
reads the file. The UAPI extension keys below are not implemented yet. Key names may still
change.

## Concepts

- A **hub** is one InterGuard instance: one private key, one UDP listening port,
  usually started inside the VRF of one WAN uplink with `ip vrf exec`.
- Each **peer** of a hub gets its own network interface, named
  `<Prefix><Interface>`, with its own addresses, MTU and optional overlay VRF.
- A router with several Internet uplinks runs **one hub per WAN**, each started in
  that WAN's VRF. Every tunnel then leaves through a known uplink, and the routing daemon
  (BGP, BFD...) sees one interface per tunnel per WAN.

## Config file

A wg-quick-like file read by the daemon, one file per hub. The `[Hub]`
section describes the shared UDP side; each `[Peer]` section describes one peer **and its
own network interface**.

Example: a router with two uplinks, each in its own VRF (`vrf-wan1`, `vrf-wan2`), reaching
the same two sites (Paris, Lyon) over both uplinks. Overlay interfaces go into `vrf-core`,
where BGP runs.

`/etc/interguard/wan1.conf`:

```ini
[Hub]
PrivateKey = ...
ListenPort = 51820
Prefix = w1-

[Peer]
# Interface name: w1-paris
PublicKey = ...
Endpoint = 203.0.113.10:51820
Interface = paris
Address = 169.254.10.1/30, fe80::1/64
VRF = vrf-core
MTU = 1420

[Peer]
# Interface name: w1-lyon
PublicKey = ...
Endpoint = 198.51.100.20:51820
Interface = lyon
Address = 169.254.11.1/30, fe80::1/64
VRF = vrf-core
```

`/etc/interguard/wan2.conf`:

```ini
[Hub]
PrivateKey = ...
ListenPort = 51820
Prefix = w2-

[Peer]
# Interface name: w2-paris
PublicKey = ...
Endpoint = 203.0.113.10:51821
Interface = paris
Address = 169.254.20.1/30, fe80::1/64
VRF = vrf-core

[Peer]
# Interface name: w2-lyon
PublicKey = ...
Endpoint = 198.51.100.20:51821
Interface = lyon
Address = 169.254.21.1/30, fe80::1/64
VRF = vrf-core
```

Start each hub in its WAN VRF:

```sh
ip vrf exec vrf-wan1 interguard wan1
ip vrf exec vrf-wan2 interguard wan2
```

The UDP socket then lives in that VRF, so both hubs can use the same `ListenPort`.
The underlay VRF is not a config key: it is chosen at launch time.

`interguard HUB-NAME` reads `/etc/interguard/HUB-NAME.conf` (set `INTERGUARD_CONFIG_DIR`
to use another directory), creates one interface per peer, sets its MTU, VRF and addresses,
and brings it up. The UAPI socket is named `HUB-NAME`, so `wg show wan1` lists the hub's
peers, endpoints and handshakes. Stopping the daemon (SIGTERM) deletes its interfaces; so
does removing a peer with `wg set wan1 peer KEY remove`. Use `-f` to stay in the foreground.

Each hub holds `/run/interguard/HUB-NAME.lock` while it runs (`INTERGUARD_RUN_DIR` changes
the directory): starting the same hub twice fails with a clear message. A hub also refuses
to start if one of its interface names already exists. To run hubs with systemd,
`contrib/systemd/interguard@.service` starts `interguard@wan1` with `ip vrf exec` when
`/etc/interguard/wan1.env` sets `WAN_VRF`; see [multi-wan.md](multi-wan.md).

Linux also gives each interface a random IPv6 link-local address of its own, next to the
`Address` ones.

A complete example is in [`examples/wan1.conf`](../examples/wan1.conf).

### Syntax

- One `Key = Value` per line. `#` starts a comment, also at the end of a line.
- Section and key names are case-insensitive, as with `wg`.
- Unknown sections and keys are errors (`[Interface]` is rejected: use `[Hub]`).
- A key may appear only once per section, except `Address`, whose lines add up.
- Empty values (`Key =`) are errors: leave the line out to use the default.

### `[Hub]`

Exactly one per file.

| Key | Meaning |
| --- | --- |
| `PrivateKey` | Required. Private key shared by all peers of this hub (`wg genkey`). |
| `ListenPort` | UDP listening port shared by all peers of this hub, 0 to 65535. Default: random. |
| `Prefix` | Optional prefix prepended to every peer interface name (e.g. `w1-`). Default: empty. |
| `FwMark` | fwmark on outgoing UDP packets (as in WireGuard): `off`, decimal or `0x` hex. Default: off. |

### `[Peer]`

At least one per file.

| Key | Meaning |
| --- | --- |
| `PublicKey` | Required. Remote public key. Must be unique within a hub, and differ from the hub's own key. |
| `PresharedKey` | Optional, as in WireGuard (`wg genpsk`). |
| `Endpoint` | Optional remote `host:port` (`[addr]:port` for IPv6). Roaming works as in WireGuard. |
| `PersistentKeepalive` | Optional, in seconds, or `off` (default). Recommended for fast carrier detection, see below. |
| `DeadTimeout` | Optional, in seconds, or `off`. How long the peer may stay silent before its interface loses carrier. Must be longer than `PersistentKeepalive`. Default: `PersistentKeepalive` × 3 + 5 s, or `off` without `PersistentKeepalive`. |
| `Interface` | Required. Interface name, appended to the hub `Prefix` (`w1-` + `paris` = `w1-paris`). |
| `Address` | Addresses assigned to that interface, with prefix length (`169.254.10.1/30`), comma separated. |
| `MTU` | Interface MTU, 68 to 65535, at least 1280 if the interface has IPv6 addresses. Default: 1420. |
| `VRF` | Optional overlay VRF to enslave the interface to (where BGP runs). The VRF must exist. |

There is no `AllowedIPs` in `[Peer]`: packets from a peer are accepted whatever their source
address, since BGP may send any prefix over any tunnel. Up to 0.1.0 it was an optional
source filter; since 0.2.0 it is an error. To drop spoofed sources, filter on the peer
interface with nftables: see [operations.md, "Anti-spoofing"](operations.md#anti-spoofing).

### Carrier and liveness

Each peer interface has carrier only while its tunnel works, so the kernel reports
`NO-CARRIER`, connected routes are withdrawn and routing daemons (BGP, OSPF, BFD) react:

- carrier is **down** when the interface is created;
- it goes **up** as soon as a handshake with the peer completes, or when packets arrive again
  on a still valid session;
- it goes **down** when no valid session is left (keys older than 180 s, as in WireGuard),
  when nothing was received from the peer for `DeadTimeout`, or when the hub stops.

Every change is logged with the interface name and the reason, for example
`w1-paris: carrier down (nothing received for 1m20s)`. The state is checked every second.

Only packets *from* the peer prove that it is alive: WireGuard keepalives get no answer.
So the **remote** side must send keepalives: set `PersistentKeepalive` on both sides, to the
same value. The default `DeadTimeout` assumes the remote uses the hub's
`PersistentKeepalive`. Without `PersistentKeepalive`, `interguard check` warns: a dead peer
is then only noticed when its session expires, up to 3 minutes later.

Carrier needs Linux 5.0 or later (`TUNSETCARRIER`).

### Validation

`interguard check <file>` validates a file without starting anything, prints every
problem as `file:line: message`, and on success prints the interfaces that would be
created. It exits with 0 if the file is valid, 1 if not, 2 on wrong usage.

Rules besides those in the tables above:

- Keys are base64 encodings of 32 bytes, as printed by `wg genkey` / `wg pubkey`.
- The full interface name (`Prefix` + `Interface`) must fit the Linux limit of 15
  characters and be unique within the hub. `Prefix`, `Interface` and `VRF` may not contain
  `/`, `:`, spaces or control characters, and `.` / `..` are reserved (Linux rules).
- `DeadTimeout` must be longer than `PersistentKeepalive`. A missing `PersistentKeepalive`
  is a warning, not an error: `check` prints it and exits with 0.
- An address may appear only once per interface. The same address on different interfaces
  is fine (e.g. `fe80::1/64` on every peer interface).

## UAPI extensions

The standard wireguard-go UAPI (`set=1` / `get=1`) is kept, with new keys.

Device level (before any `public_key=` line):

| Key | Value |
| --- | --- |
| `prefix` | Prefix for peer interface names. |

Peer level (after a `public_key=` line):

| Key | Value |
| --- | --- |
| `interface_name` | Interface name, without the prefix. |
| `mtu` | Interface MTU. |
| `address` | One address with prefix length; repeatable. |
| `vrf` | Overlay VRF name, empty to detach. |

The standard `allowed_ip` key is still accepted and shown by `get=1`, but a peer with its
own interface ignores it: it accepts any source address and sends everything written to
its interface.

`get=1` output stays compatible with `wg show`; the new keys are appended.

Implemented so far: `get=1` adds, after the standard keys of each peer that has its own
interface (`wg` ignores them):

| Key | Value |
| --- | --- |
| `interface_name` | Full interface name, e.g. `w1-paris`. |
| `carrier` | `up` or `down`. |
| `carrier_reason` | Why, e.g. `handshake completed`, `nothing received for 1m20s`. |

The `set=1` keys above are not implemented yet.

## Status

`interguard status [HUB-NAME...]` shows each peer of a running hub (all hubs without
arguments), read from the UAPI socket:

```
hub wan1: public key nBqa9pQZoo82OOXB8+0ZayeIEdcrgbJ1StyINQrVNT8=, port 51820
  INTERFACE  STATE                              LAST HANDSHAKE  RECEIVED  SENT     ENDPOINT             PEER
  w1-lyon    down (nothing received for 1m20s)  never           0 B       0 B      198.51.100.20:51820  vpLXa2CL…
  w1-paris   up                                 12s ago         1.2 MiB   3.5 KiB  203.0.113.10:51820   q/fHJtlD…
```

## Remote side

The remote peer runs standard WireGuard. Give each InterGuard hub key a dedicated
interface and:

```ini
[Peer]
PublicKey = <InterGuard hub public key>
AllowedIPs = 0.0.0.0/0, ::/0
```

and set `Table = off` (wg-quick) so routes come from your routing daemon instead.

# Configuration (draft)

Status: draft. The config file, `interguard check` and the UAPI extension keys are
implemented. Key names may still change before 1.0.0.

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
PrivateKeyFile = wan1.key     # /etc/interguard/wan1.key
ListenPort = 51820
Prefix = w1-
OverlayVRF = vrf-core         # every interface of this hub, unless its [Peer] says otherwise

[Peer]
# Interface name: w1-paris
PublicKey = ...
Endpoint = 203.0.113.10:51820
Interface = paris
Address = 169.254.10.1/30, fe80::1/64
MTU = 1420

[Peer]
# Interface name: w1-lyon
PublicKey = ...
Endpoint = 198.51.100.20:51820
Interface = lyon
Address = 169.254.11.1/30, fe80::1/64
```

`/etc/interguard/wan2.conf`:

```ini
[Hub]
PrivateKeyFile = wan2.key
ListenPort = 51820
Prefix = w2-
OverlayVRF = vrf-core

[Peer]
# Interface name: w2-paris
PublicKey = ...
Endpoint = 203.0.113.10:51821
Interface = paris
Address = 169.254.20.1/30, fe80::1/64

[Peer]
# Interface name: w2-lyon
PublicKey = ...
Endpoint = 198.51.100.20:51821
Interface = lyon
Address = 169.254.21.1/30, fe80::1/64
```

Start each hub in its WAN VRF:

```sh
ip vrf exec vrf-wan1 interguard wan1
ip vrf exec vrf-wan2 interguard wan2
```

The UDP socket then lives in that VRF, so both hubs can use the same `ListenPort`.
Two VRFs are involved, and they must differ:

- the **WAN VRF** (underlay), where the hub's UDP socket lives. It is not a config key: it
  is chosen at launch time, with `ip vrf exec`, from `WAN_VRF` in
  `/etc/interguard/HUB.env` when systemd starts the hub;
- the **overlay VRF**, where the peer interfaces go and BGP runs: `OverlayVRF` in `[Hub]`,
  or `VRF` in `[Peer]`.

`interguard HUB-NAME` reads `/etc/interguard/HUB-NAME.conf` (set `INTERGUARD_CONFIG_DIR`
to use another directory), creates one interface per peer, sets its MTU, VRF and addresses,
and brings it up. The UAPI socket is named `HUB-NAME`, so `igctl show wan1` lists the hub's
peers, interfaces, endpoints and handshakes (`wg show wan1` works too). Stopping the daemon
(SIGTERM) deletes its interfaces; so does removing a peer live with
`igctl peer remove wan1 --interface paris`. Use `-f` to stay in the foreground.

SIGHUP makes the daemon read its file again and apply only the differences, live:
`interguard reload HUB-NAME` sends it and waits for the result, which the daemon also
writes to `/run/interguard/HUB-NAME.reload`; `systemctl reload interguard@HUB-NAME` runs
that command. `PrivateKey` (or the content of `PrivateKeyFile`), `ListenPort` and `Prefix`
cannot change this way: the reload fails, changes nothing and asks for a restart. What a
reload does for each kind of change is in
[operations.md, "Changing the configuration"](operations.md#changing-the-configuration).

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
| `PrivateKey` | Private key shared by all peers of this hub (`igctl genkey`). Exactly one of `PrivateKey` and `PrivateKeyFile` is required. |
| `PrivateKeyFile` | Path of a file holding the private key, instead of `PrivateKey`: see [Key files](#key-files). |
| `ListenPort` | UDP listening port shared by all peers of this hub, 0 to 65535. Default: random. |
| `Prefix` | Optional prefix prepended to every peer interface name (e.g. `w1-`). Default: empty. |
| `FwMark` | fwmark on outgoing UDP packets (as in WireGuard): `off`, decimal or `0x` hex. Default: off. |
| `OverlayVRF` | Optional default overlay VRF (where BGP runs) of every peer interface of this hub. The VRF must exist. `VRF` in `[Peer]` overrides it: see [Overlay VRF](#overlay-vrf). Default: none. |

### `[Peer]`

At least one per file.

| Key | Meaning |
| --- | --- |
| `PublicKey` | Required. Remote public key. Must be unique within a hub, and differ from the hub's own key. |
| `PresharedKey` | Optional, as in WireGuard (`igctl genpsk`). |
| `PresharedKeyFile` | Path of a file holding the preshared key, instead of `PresharedKey`: see [Key files](#key-files). |
| `Endpoint` | Optional remote `host:port` (`[addr]:port` for IPv6). Roaming works as in WireGuard. A host name is resolved by the hub, in the background: one that does not resolve never stops the hub (see below). |
| `PersistentKeepalive` | Optional, in seconds, or `off` (default). Recommended for fast carrier detection, see below. |
| `DeadTimeout` | Optional, in seconds, or `off`. How long the peer may stay silent before its interface loses carrier. Must be longer than `PersistentKeepalive`. Default: `PersistentKeepalive` × 3 + 5 s, or `off` without `PersistentKeepalive`. |
| `Interface` | Required. Interface name, appended to the hub `Prefix` (`w1-` + `paris` = `w1-paris`). |
| `Address` | Addresses assigned to that interface, with prefix length (`169.254.10.1/30`), comma separated. |
| `MTU` | Interface MTU, 68 to 65535, at least 1280 if the interface has IPv6 addresses. Default: 1420. |
| `VRF` | Overlay VRF to enslave the interface to (where BGP runs), or `off` for none. The VRF must exist. Default: the hub's `OverlayVRF`, if any. |

There is no `AllowedIPs` in `[Peer]`: packets from a peer are accepted whatever their source
address, since BGP may send any prefix over any tunnel. Up to 0.1.0 it was an optional
source filter; since 0.2.0 it is an error. To drop spoofed sources, filter on the peer
interface with nftables: see [operations.md, "Anti-spoofing"](operations.md#anti-spoofing).

### Overlay VRF

Each peer interface ends up in one overlay VRF, or none:

| `OverlayVRF` in `[Hub]` | `VRF` in `[Peer]` | Interface goes into |
| --- | --- | --- |
| not set | not set | no VRF |
| `vrf-core` | not set | `vrf-core` (inherited) |
| any | `vrf-other` | `vrf-other` |
| any | `off` | no VRF |

`off` is a keyword, in any case (`off`, `Off`, `OFF`), so a VRF cannot be named `off`.
`OverlayVRF = off` is an error: leave the key out instead. `interguard check` prints the
VRF of each interface, with `(from OverlayVRF)` when it is inherited.

This is handy on a site that acts as a hub for many others: every interface goes into the
VRF where BGP runs, and only the exceptions say so.

```ini
[Hub]
PrivateKeyFile = wan1.key
ListenPort = 51820
Prefix = w1-
OverlayVRF = vrf-core

[Peer]
# w1-lyon, in vrf-core (inherited), like every other branch site.
PublicKey = ...
Interface = lyon
Address = 10.255.1.0/31
PersistentKeepalive = 25

[Peer]
# w1-partner, a partner network kept apart in its own VRF.
PublicKey = ...
Interface = partner
Address = 10.255.9.0/31
PersistentKeepalive = 25
VRF = vrf-partner

[Peer]
# w1-lab, in no VRF at all: routed by the main table.
PublicKey = ...
Interface = lab
Address = 10.255.8.0/31
PersistentKeepalive = 25
VRF = off
```

VRFs are not created by InterGuard. A VRF that does not exist (yet) does not stop the hub:
the interface is kept down, without addresses, with carrier down (`VRF vrf-core missing`),
until the VRF appears; then the hub puts it in the VRF and brings it up (see
`docs/operations.md`, "What the hub restores").

`interguard check` warns when `OverlayVRF` or a peer's `VRF` names the hub's WAN VRF
(`WAN_VRF` in the `HUB.env` file next to `HUB.conf`): the tunnels would then be routed into
the VRF that carries them.

### Key files

`PrivateKeyFile` and `PresharedKeyFile` keep keys out of the config file, so it can be
shown or shared without them:

```sh
cd /etc/interguard
(umask 077; igctl genkey > wan1.key)
```

- The file holds the base64 key, as written by `igctl genkey` or `igctl genpsk` (or `wg`). Spaces around
  it and the trailing newline are ignored; anything else is an error naming the file.
- A relative path is relative to the config file's directory: `PrivateKeyFile = wan1.key`
  in `/etc/interguard/wan1.conf` reads `/etc/interguard/wan1.key`.
- The files are read when the config is loaded, so `interguard check` (run by systemd
  before the hub starts) reports a missing or invalid key file.
- `PrivateKey` and `PrivateKeyFile` may not both be set, nor `PresharedKey` and
  `PresharedKeyFile`.

Keep key files in `/etc/interguard/`, mode `600`, owned by root. `interguard check` warns
otherwise (see [Validation](#validation)). Error messages and `check` output never show
key material.

### Endpoints given by host name

An `Endpoint` such as `vpn.paris.example.com:51820` is resolved by the hub, like
wireguard-tools' `reresolve-dns.sh` would:

- At startup and on reload, the peer is created at once; a name that does not resolve is
  logged as a warning, and the peer has no endpoint until it does (it still answers when
  the remote side starts the handshake). The name is retried after 5 s, then after twice
  as long each time, up to every 2 minutes.
- Once resolved, the name is checked every 30 seconds while the peer has had no handshake
  for 135 seconds (or never): when it points to a new address, the endpoint is updated and
  the change logged. A peer with a recent handshake is left alone, so a peer that roamed
  keeps its endpoint.
- An address (`203.0.113.10:51820`) is set once and never touched. A reload that changes
  the `Endpoint` line starts over with the new value.
- `interguard check` does not resolve names: it may run before the network is up.

The hub runs in its WAN VRF (`ip vrf exec`), so **its DNS queries go through the WAN VRF**.
The binary is static: it reads `/etc/resolv.conf` and `/etc/hosts` itself, without
glibc or systemd-resolved. A server it cannot reach from the WAN VRF, such as
systemd-resolved's `127.0.0.53`, never answers; the hub then logs `DNS servers in
/etc/resolv.conf unreachable from VRF vrf-wan1` once. Use a resolver reachable in each WAN
VRF, or addresses; see [multi-wan.md](multi-wan.md#dns-and-the-wan-vrf).

### Carrier and liveness

Each peer interface has carrier only while its tunnel works, so the kernel reports
`NO-CARRIER`, connected routes are withdrawn and routing daemons (BGP, OSPF, BFD) react:

- carrier is **down** when the interface is created;
- it goes **up** as soon as a handshake with the peer completes, or when packets arrive again
  on a still valid session;
- it goes **down** when no valid session is left (keys older than 180 s, as in WireGuard),
  when nothing was received from the peer for `DeadTimeout`, or when the hub stops.

Every change is logged with the interface name and the reason, for example
`INFO: carrier down hub=wan1 interface=w1-paris reason="nothing received for 1m20s"`. The state is checked every second.

Only packets *from* the peer prove that it is alive: WireGuard keepalives get no answer.
So the **remote** side must send keepalives: set `PersistentKeepalive` on both sides, to the
same value. The default `DeadTimeout` assumes the remote uses the hub's
`PersistentKeepalive`. Without `PersistentKeepalive`, `interguard check` warns: a dead peer
is then only noticed when its session expires, up to 3 minutes later.

Carrier needs Linux 5.0 or later (`TUNSETCARRIER`).

### Validation

`interguard check <file>` validates a file without starting anything, prints every
problem as `file:line: message`, and on success prints the interfaces that would be
created. It exits with 0 if the file is valid, 1 if not, 2 on wrong usage. Warnings go to
stderr as `file:line: warning: message` (or `file: warning: message`) and never change the
exit status.

Rules besides those in the tables above:

- Keys are base64 encodings of 32 bytes, as printed by `igctl genkey` / `igctl pubkey` (or `wg`).
- The full interface name (`Prefix` + `Interface`) must fit the Linux limit of 15
  characters and be unique within the hub. `Prefix`, `Interface` and `VRF` may not contain
  `/`, `:`, spaces or control characters, and `.` / `..` are reserved (Linux rules).
- `DeadTimeout` must be longer than `PersistentKeepalive`. A missing `PersistentKeepalive`
  is a warning, not an error: `check` prints it and exits with 0.
- An address may appear only once per interface. The same address on different interfaces
  is fine (e.g. `fe80::1/64` on every peer interface).

`check` also warns when:

- `OverlayVRF` or a peer's `VRF` is the hub's WAN VRF (`WAN_VRF` in `HUB.env` next to the
  config file; `HUB.conf` must be named that way for `check` to find it);
- the config file or a key file can be read or written by group or others (fix:
  `chmod 600`), or, when `check` runs as root, is not owned by root;
- a key file is outside `/etc/interguard/`: the hub's AppArmor profile
  (`usr.bin.interguard`) only lets it read key files there.

## UAPI extensions

The standard wireguard-go UAPI (`set=1` / `get=1` on `/run/wireguard/HUB.sock`) is kept,
with new keys. Everything the config file sets can also be set through them, live: the hub
itself starts this way, by sending its whole config file as one `set=1` transaction.

### `set=1`

Device level (before the first `public_key=` line):

| Key | Value and behaviour |
| --- | --- |
| `prefix` | Interface name prefix. Accepted while no peer has an interface, or when equal to the current value; otherwise an error (changing it needs a restart). |
| `overlay_vrf` | Default overlay VRF of the peer interfaces, empty for none (`off` is refused). Changing it moves every interface whose VRF is inherited, at once. |

Peer level (after a `public_key=` line):

| Key | Value and behaviour |
| --- | --- |
| `interface_name` | Name without the prefix (`paris` for `w1-paris`). On a peer without an interface: creates it, with the `mtu`, `address` and `vrf` given so far, attaches it (carrier down) and brings it up. The same name again: brings it up if it was set down by hand (`igctl peer set --up`), nothing else. Another name: an error; to rename, remove the peer and add it again. |
| `mtu` | Interface MTU, 68 to 65535. Default 1420. Changed live. |
| `replace_addresses` | `true`: drop the addresses set so far, like `replace_allowed_ips`. |
| `address` | Adds one address with prefix length (`169.254.10.1/30`, `fe80::1/64`); repeatable. |
| `vrf` | Overlay VRF. `off`: no VRF. Empty value: inherit `overlay_vrf` again. Absent: unchanged. |
| `dead_timeout` | Seconds without receiving from the peer before its carrier goes down; `0` for off. |

`remove=true` deletes the peer's interface with the peer, as before.

Keys given before `interface_name` are recorded and used when it creates the interface.
After it, each key is applied to the running interface right away, without recreating it:
the peer keeps its session and its carrier, so the BGP session over it stays up. Moving an
interface into or out of a VRF keeps its addresses (the hub adds back the IPv6 addresses
the kernel drops when the link moves).

A transaction is applied line by line, as in wireguard-go: an error stops it, and the lines
before it stay applied. The reply is `errno=-22` (`EINVAL`, as for any invalid key), and
the hub logs the error with the peer, the key and the value:

```
ERROR: (wan1) ... IPC error -22: peer(q/fH…Bgvs): interface_name=other: the interface is w1-paris: renaming is not supported (remove the peer and add it again)
```

A VRF that does not exist is not an error: the interface is kept down, without addresses,
until the VRF appears (`carrier_reason=VRF vrf-core missing`). A change that fails while it
is applied (an address the kernel refuses, a VRF name taken by another kind of link) is
still recorded, and the interface may be partly changed: send the key again, once fixed,
to apply it. The interface is never left half created: if `interface_name` fails, nothing
is created.

In the code, these keys go to an interface manager that the hub sets on its device
(`device.SetInterfaceManager`); a device without one, as in plain wireguard-go, answers
`errno=-22` to all of them but `dead_timeout`.

Example: move `w1-paris` out of the overlay VRF and give it a new address, live. With
`igctl`, which checks the values with the config file's rules first:

```sh
igctl peer set wan1 --interface paris --vrf off --replace-addresses --address 10.255.9.0/31
```

The same transaction by hand:

```sh
printf 'set=1\npublic_key=%s\nvrf=off\nreplace_addresses=true\naddress=10.255.9.0/31\n\n' \
    "$(echo q/fHJtlDQ446VMIOXW1kulWKkJ3Q4ulH05MhdL1Bgvs= | base64 -d | od -An -tx1 | tr -d ' \n')" \
  | socat - UNIX-CONNECT:/run/wireguard/wan1.sock
```

Live changes are not written to the config file: a restart or a reload goes back to the
file (see `docs/operations.md`, "Changing a peer live").

### `get=1`

`get=1` output stays compatible with `wg show` and `wg showconf`: the new keys come after
the standard ones, and `wg` ignores them.

Device level, after `fwmark`, counters since the hub started (on any device), then the
interface keys (on a hub):

| Key | Value |
| --- | --- |
| `invalid_mac1_packets` | Handshake messages dropped for an invalid `mac1`: not made with our public key (scans, garbage, a peer with a wrong key for the hub). |
| `rate_limited_handshakes` | Handshake messages refused by the per-address rate limiter, which only runs under load. |
| `cookie_replies_sent` | Cookie replies sent: under load, a handshake message without a valid `mac2` is answered with a cookie instead of being processed. |
| `process_goroutines` | Goroutines of the hub's process (one process per hub). |
| `process_heap_bytes` | Go heap in use, in bytes. It includes the packet buffers each peer interface reserves (up to 8 MiB per peer, mostly never touched), so it is far above the resident memory. |
| `process_open_fds` | Open file descriptors of the process (left out without `/proc`). |
| `process_resident_bytes` | Resident memory (RSS) of the process, in bytes (left out without `/proc`). |
| `unknown_peer_handshakes` | Handshake initiations made for the hub's key (valid `mac1`) by a key that is not a peer of the hub: a site with a wrong key, a removed peer, or a probe. The key is not authenticated at that point. |
| `under_load_seconds` | Total time spent under load, in seconds with 3 decimals. The hub is under load while its handshake queue is filling, and for 1 s after. |
| `under_load` | `true` while under load now, else `false`. |
| `prefix` | Interface name prefix, possibly empty. |
| `overlay_vrf` | Default overlay VRF, empty for none. |

Per peer, after the standard keys; the carrier counters only for a peer with its own
interface:

| Key | Value |
| --- | --- |
| `handshake_timeouts` | Handshake initiations sent to this peer that got no answer in time (5 s): each one is retried, up to 90 s, then the hub waits for traffic. |
| `carrier_up_changes` | Times the interface's carrier went up. |
| `carrier_down_changes` | Times it went down (not counting the initial down when the interface is created). |
| `interface_restores` | Times the hub restored the interface after an outside change (deleted, address, MTU or VRF changed); only for an interface created through `interface_name`. |

Then, per peer with its own interface:

| Key | Value |
| --- | --- |
| `interface_name` | Full interface name, e.g. `w1-paris` (unlike `set=1`, with the prefix). |
| `carrier` | `up` or `down`. |
| `carrier_reason` | Why, e.g. `handshake completed`, `nothing received for 1m20s`, `VRF vrf-core missing`, `interface recreated`. |
| `mtu` | Interface MTU. |
| `address` | One line per address. |
| `vrf` | The VRF the interface is in, inherited or not; empty for none. |
| `vrf_inherited` | `true` when the VRF follows `overlay_vrf`, `false` when set for this peer (`vrf=` with a name or `off`). |
| `admin_down` | `true` when the interface was set down by hand and the hub leaves it down; `interface_name` with the same name brings it up. |
| `dead_timeout` | In seconds, `0` for off. |

Counters start at 0 when the hub starts, or when a peer is added (a reload that recreates
a peer's interface starts its counters again); they are never reset otherwise. `igctl
metrics` turns them into Prometheus metrics (`docs/operations.md`, "Metrics").

The standard `allowed_ip` key is still accepted and shown by `get=1`, but a peer with its
own interface ignores it: it accepts any source address and sends everything written to
its interface.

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

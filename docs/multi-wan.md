# Multi-WAN routers

This guide sets up a router with two Internet uplinks that reaches the same remote sites over
both, with BGP choosing the path and failing over when an uplink dies. The files of the
example are in [`examples/multi-wan/`](../examples/multi-wan/); the BGP bench runs that exact
setup (`tests/bgp/run.sh --scenario multiwan`, see [testing.md](testing.md)).

Here the remote sites run standard WireGuard. When every router runs InterGuard, with one
hub per WAN and tunnels between every pair of routers, see [mesh.md](mesh.md).

## Principle

```
                 Internet via WAN 1                     Internet via WAN 2
                        |                                      |
        +---------------|--------------------------------------|---------------+
        |  hub router   | eth-w1                               | eth-w2        |
        |   vrf-wan1 ---+                         vrf-wan2 ----+               |
        |      |  interguard@wan1                     |  interguard@wan2       |
        |      |  UDP 51820 in vrf-wan1               |  UDP 51820 in vrf-wan2 |
        |      |                                      |                        |
        |   vrf-core:  w1-paris  w1-lyon        w2-paris  w2-lyon    LAN       |
        |              \__________ BGP (FRR), BFD, one session each __/         |
        +-----------------------------------------------------------------------+
                     |                 |                |                |
                 paris-w1          lyon-w1          paris-w2          lyon-w2
                 (Paris)           (Lyon)           (Paris)           (Lyon)
```

- **One hub per WAN.** Each hub is one `interguard` process with its own config file,
  `/etc/interguard/<hub>.conf`, its own private key and UDP port, and its own interface
  prefix (`w1-`, `w2-`) so that interface names never collide.
- **Two VRFs per hub, with different jobs.** The **WAN VRF** (underlay) is where the hub's
  UDP socket lives; the **overlay VRF** is where its peer interfaces go and BGP runs. They
  must differ: `interguard check` warns when they are the same.
- **The WAN VRF is chosen at launch, not in the config.** Each hub is started with
  `ip vrf exec <wan-vrf> interguard <hub>`, so its UDP socket sends and receives through
  that WAN only. Both hubs can then use the same port. systemd takes the name from
  `WAN_VRF` in `/etc/interguard/<hub>.env`; there is no `UnderlayVRF` key.
- **The overlay lives in `vrf-core`.** Every hub puts its peer interfaces there
  (`OverlayVRF = vrf-core` in `[Hub]`), next to the LAN, and FRR runs BGP in that VRF: one
  session per remote site and per WAN.
- **Failover is plain routing.** BFD (under a second) and InterGuard carrier
  (`DeadTimeout`) take a dead WAN's sessions down; BGP moves traffic to the other WAN; when
  the WAN returns, sessions come back and the preferred path is used again.

### Why the UDP socket follows the VRF

`ip vrf exec` moves the process into a cgroup (`.../vrf/<name>`) and attaches a small cgroup
BPF program to it. That program runs when the process creates a socket and sets the
socket's bound device (`sk_bound_dev_if`) to the VRF: the same effect as
`setsockopt(SO_BINDTODEVICE, "<vrf>")`, without changing the program. Every route lookup of
the socket then uses the VRF's table.

wireguard-go keeps that binding: it opens its UDP sockets with the wildcard address
(`:51820`) and never sets `SO_BINDTODEVICE` itself, so nothing needed fixing. This is checked
by `conn/vrf_linux_integration_test.go` (two VRF pairs with the same addresses, two binds on
the same port, sticky sources naming a VRF slave) and by the multiwan bench. Two upstream
behaviours are worth knowing, neither of which breaks VRFs:

- the route listener (`device/sticky_linux.go`) looks routes up without the VRF, so a route
  change may make the hub forget the source address it remembered for a peer; the kernel
  then picks one in the VRF;
- with UDP GRO (Linux 5.12+), upstream does not learn those source addresses from received
  packets at all; the kernel always picks them, which works the same in a VRF.

At startup each hub logs where its port is:

```
INFO: hub started hub=wan1 interfaces=2 port=51820 wan_vrf=vrf-wan1
```

and `interguard status` shows it: `hub wan1 (WAN VRF vrf-wan1): ...`.

## 1. Create the VRFs

Three VRFs: one per WAN and one for the overlay and the LAN. Table numbers are arbitrary but
unique. By hand, to try:

```sh
ip link add vrf-wan1 type vrf table 101 && ip link set vrf-wan1 up
ip link add vrf-wan2 type vrf table 102 && ip link set vrf-wan2 up
ip link add vrf-core type vrf table 100  && ip link set vrf-core up

ip link set eth-w1 master vrf-wan1     # uplink 1
ip link set eth-w2 master vrf-wan2     # uplink 2
ip link set eth-lan master vrf-core    # LAN

# Each WAN VRF gets the default route of its ISP.
ip route add default via 198.51.100.1 vrf vrf-wan1
ip route add default via 192.0.2.1 vrf vrf-wan2

sysctl -w net.ipv4.ip_forward=1
```

Persistent, with systemd-networkd (`/etc/systemd/network/`):

```ini
# 10-vrf-wan1.netdev                     # 20-eth-w1.network
[NetDev]                                 [Match]
Name=vrf-wan1                            Name=eth-w1
Kind=vrf                                 [Network]
[VRF]                                    VRF=vrf-wan1
Table=101                                Address=198.51.100.2/30
                                         Gateway=198.51.100.1
                                         # or DHCP=yes
```

and the same for `vrf-wan2` and `vrf-core` (with the LAN interface). With ifupdown2:

```
auto vrf-wan1
iface vrf-wan1
    vrf-table 101

auto eth-w1
iface eth-w1
    address 198.51.100.2/30
    gateway 198.51.100.1
    vrf vrf-wan1
```

InterGuard never creates VRFs: a missing `vrf-core` is a startup error, a missing WAN VRF
makes `ip vrf exec` fail.

## 2. Configure the hubs

`/etc/interguard/wan1.conf` and `wan2.conf` (see the example files): same `ListenPort`,
different `Prefix`, a different private key (`PrivateKeyFile = wan1.key`, `wan2.key`),
`OverlayVRF = vrf-core`, and one `[Peer]` per site with that site's interface for this
WAN. Generate the keys with `(umask 077; igctl genkey > /etc/interguard/wan1.key)`, and the
same for `wan2.key`.

Tell each hub its WAN VRF, in `/etc/interguard/<hub>.env`:

```sh
echo WAN_VRF=vrf-wan1 > /etc/interguard/wan1.env
echo WAN_VRF=vrf-wan2 > /etc/interguard/wan2.env
```

Check them. `check` reads `wan1.env` next to `wan1.conf`, prints both VRFs (`wan vrf`,
`overlay vrf`, and the VRF of each interface), and warns if they are the same:

```sh
interguard check /etc/interguard/wan1.conf
interguard check /etc/interguard/wan2.conf
```

Remote sites need **one WireGuard interface per hub** (`paris-w1.conf`, `paris-w2.conf`):
a hub knows a peer by its public key, and a standard WireGuard interface cannot send
`AllowedIPs = 0.0.0.0/0` to two peers. Give each its own key and port, `AllowedIPs =
0.0.0.0/0, ::/0`, `Table = off` (routes come from BGP) and `PersistentKeepalive`, which
InterGuard's dead-peer detection relies on.

## 3. Run them with systemd

`contrib/systemd/interguard@.service` is a template: `interguard@wan1` runs hub `wan1`.

```sh
make install install-systemd          # /usr/bin/interguard, /usr/lib/systemd/system/interguard@.service
systemctl daemon-reload
systemctl enable --now interguard@wan1 interguard@wan2
```

What the unit does:

- reads `/etc/interguard/%i.env`; with `WAN_VRF` set it runs
  `ip vrf exec $WAN_VRF interguard --foreground %i`, otherwise `interguard --foreground %i`;
- runs `interguard check` first, so config mistakes show up in the journal with their line;
- starts after `network-online.target`, restarts on failure after 2 s;
- keeps only `CAP_NET_ADMIN`, `CAP_NET_BIND_SERVICE` and `CAP_BPF` (the last one for the BPF
  program of `ip vrf exec`; kernels older than 5.8 need `CAP_SYS_ADMIN` instead);
- on stop, sends SIGTERM: the hub closes and deletes its interfaces. If the process dies
  anyway, the kernel deletes them too, as they are not persistent TUNs.

Day to day:

```sh
systemctl status interguard@wan1
journalctl -u interguard@wan1 -f      # carrier changes are INFO lines (-g 'interface=w1-paris' for one)
interguard status                     # every hub, its WAN VRF and its peers
igctl show wan1                       # keys, endpoints, handshakes, carrier, VRFs
```

### Safeguards between hubs

- **One process per hub.** Each hub holds `/run/interguard/<hub>.lock` (`flock`, with its pid
  inside). Starting the same hub twice fails with
  `hub wan1 is already running (pid 1234); lock /run/interguard/wan1.lock`. The kernel
  releases the lock when the process exits, so a leftover file never blocks a restart.
- **No shared interface names.** A hub refuses to start if one of its `Prefix` +
  `Interface` names already exists, before creating anything:
  `interface w1-paris (tun) already exists: another hub may use the same Prefix, or it is left
  over (ip link del w1-paris)`. Use a different `Prefix` per hub.
- The UAPI socket of each hub is `/var/run/wireguard/<hub>.sock`, where `igctl` (and `wg`)
  look for it.

## 4. Route in vrf-core

FRR runs BGP in `vrf-core` (`frr-hub.conf`): `router bgp 65000 vrf vrf-core`, one neighbor
per site and WAN, grouped in peer-groups `WAN1` and `WAN2`, all with BFD profile `fast`
(300 ms x 3).

### Choosing a preferred WAN

WAN 1 is preferred in both directions, entirely from the hub:

| Direction | Tool | In `frr-hub.conf` |
| --- | --- | --- |
| hub -> sites | **local-preference**: higher wins, for routes learned over WAN 1 | `route-map FROM-WAN1` sets `local-preference 200` (default 100) |
| sites -> hub | **AS-path prepend**: the sites prefer the shorter AS path, so the hub makes WAN 2 look longer | `route-map TO-WAN2` sets `as-path prepend 65000 65000` |

Remove both to balance (with `bgp bestpath as-path multipath-relax` and `maximum-paths`, as
in FRR's `datacenter` defaults, traffic is then spread over both WANs). Check the choice:

```sh
vtysh -c 'show bgp vrf vrf-core ipv4 unicast 192.168.2.0/24'    # best path and why
ip route get 192.168.2.1 vrf vrf-core                           # dev w1-lyon
```

### Failover, step by step

When WAN 1 fails upstream (the hub's link stays up):

1. BFD misses 3 packets of 300 ms: the WAN 1 sessions go down in about a second, and BGP
   withdraws their routes. Traffic moves to WAN 2.
2. After `DeadTimeout` without packets from a peer, its `w1-` interface loses carrier
   (`NO-CARRIER`), which also removes the tunnel's connected route and protects routing
   protocols running without BFD.
3. When WAN 1 returns, the next keepalive restores carrier, BFD and BGP come back, and the
   preferred path is used again.

The bench measures it (`tests/bgp/run.sh --scenario multiwan`): about 1 s to move to WAN 2,
4 s for carrier with `DeadTimeout = 3`, and about 2 s to return to WAN 1.

## DNS and the WAN VRF

A hub runs inside its WAN VRF, so everything it sends, DNS queries included, goes through
that WAN. This matters when an `Endpoint` is a host name: the hub resolves it itself
(statically linked, it reads `/etc/resolv.conf` directly) and resolves it again when the
site stops answering, to follow a site whose address changed.

A DNS server that is only reachable from another VRF does not answer the hub:

- `127.0.0.53` (systemd-resolved) listens on the loopback of the default VRF;
- a resolver on the LAN or in `vrf-core` is not routed from `vrf-wan1`.

The hub then logs, once:

```
WARNING: DNS servers in /etc/resolv.conf unreachable from VRF vrf-wan1 hub=wan1 error="..." hint="..."
```

and keeps retrying; peers whose name never resolved have no endpoint and only come up
when the site starts the handshake. Fixes, in order of preference:

1. **Addresses instead of names** in `Endpoint`, when the sites have fixed addresses. Nothing
   to resolve, nothing to break.
2. **A resolver reachable in each WAN VRF**: in `/etc/resolv.conf`, public or ISP resolvers
   (`nameserver 9.9.9.9`, `nameserver 1.1.1.1`), which each hub reaches through its own
   WAN's default route. With systemd-resolved, point `/etc/resolv.conf` at
   `/run/systemd/resolve/resolv.conf` (the upstream servers) instead of the stub
   (`127.0.0.53`), and make sure those servers are routed in each WAN VRF.
3. Check from the WAN VRF, as the hub does, with the servers of `/etc/resolv.conf`
   (`dig` reads it like the hub; `getent` or `ping` may go through systemd-resolved
   instead and prove nothing):

   ```sh
   ip vrf exec vrf-wan1 dig vpn.paris.example.com
   ip vrf exec vrf-wan1 dig @9.9.9.9 vpn.paris.example.com     # one given server
   ```

## Troubleshooting

| Symptom | Check |
| --- | --- |
| `interguard status` shows no WAN VRF, or the log says `in the default VRF` | `WAN_VRF` in `/etc/interguard/<hub>.env`; `systemctl cat interguard@<hub>`; `ip vrf identify $(systemctl show -p MainPID --value interguard@<hub>)` |
| `Failed to setup vrf cgroup2 directory` or `Failed to load BPF prog` in the journal | `ip vrf exec` needs cgroup2 (mounted on `/sys/fs/cgroup` by systemd) and root with `CAP_BPF` (or `CAP_SYS_ADMIN` before Linux 5.8); check `CapabilityBoundingSet` if you changed the unit |
| `Invalid VRF name` | the WAN VRF does not exist yet: create it in the network configuration, which runs before `network-online.target` |
| `hub wan1 is already running (pid N)` | `systemctl status interguard@wan1`; another process (a manual run?) has the lock |
| `interface w1-paris (...) already exists` | two hubs with the same `Prefix`, or a leftover interface: `ip -d link show w1-paris`, then `ip link del w1-paris` |
| No handshake on one WAN | `ss -uanp \| grep 51820` must show `0.0.0.0%vrf-wanN:51820` for each hub; `ip route show vrf vrf-wanN` needs a default route; `ip route get <site address> vrf vrf-wanN` must leave through that WAN; firewall rules on that WAN |
| Interfaces stay `NO-CARRIER` | `interguard status` gives the reason; no handshake yet means the endpoint or the remote's keys; `nothing received` means the remote sends no keepalives (`PersistentKeepalive` on the remote side) |
| Sessions up but traffic on the wrong WAN | `show bgp vrf vrf-core ipv4 unicast PREFIX` on the hub and on the site: local-preference and AS path of each path |
| `DNS servers in /etc/resolv.conf unreachable from VRF vrf-wanN`, or a peer `does not resolve` | the hub's DNS goes through its WAN VRF: see [DNS and the WAN VRF](#dns-and-the-wan-vrf) |
| BGP in vrf-core never establishes | `vtysh -c 'show bgp vrf vrf-core summary'`; the peer interfaces must be in `vrf-core` (`ip -d link show w1-paris` shows `vrf_slave`); `ping -I vrf-core <site tunnel address>` |

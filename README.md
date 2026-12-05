# InterGuard

[![CI](https://github.com/gilles67/interguard/actions/workflows/ci.yml/badge.svg)](https://github.com/gilles67/interguard/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/gilles67/interguard?include_prereleases&sort=semver)](https://github.com/gilles67/interguard/releases)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

A fork of [wireguard-go](https://git.zx2c4.com/wireguard-go) with **one network interface
per peer on a single UDP port**. No AllowedIPs filtering, VRF-ready, built for BGP and
dynamic routing.

> Status: 0.2.0. A hub with one interface per peer runs under systemd, with carrier
> following the tunnel state, one hub per WAN uplink, and is tested against standard
> WireGuard peers with FRR (BGP, BFD). Config changes apply live (`systemctl reload`),
> `igctl` generates keys, shows and changes running hubs, and Prometheus metrics are
> served outside the hubs. Before 1.0, a minor version may change the config file: see the
> [CHANGELOG](CHANGELOG.md), "Upgrading".

## Why

Standard WireGuard puts all peers of a device behind one interface and picks the peer for
each packet with AllowedIPs. That does not fit dynamic routing: BGP announces prefixes that
change over time, BGP unnumbered uses IPv6 link-local addresses, and each neighbor is
expected to sit on its own link.

An InterGuard **hub** keeps one private key and one listening port, but creates a
separate interface for each peer:

- each peer is a point-to-point link with its own name, addresses and MTU;
- interfaces can be placed in Linux VRFs;
- no AllowedIPs filtering: the kernel routing table (fed by BGP, OSPF, static routes...)
  decides which interface, and therefore which peer, a packet goes to;
- carrier is down until the peer has a valid handshake, so BGP/BFD react to tunnel loss.

The wire protocol is unchanged: remote peers run standard WireGuard, or InterGuard when
every router of a mesh runs it.

## Multi-WAN routers

On a router with several Internet uplinks, each in its own VRF, run one hub per
WAN, started inside that WAN's VRF (`ip vrf exec vrf-wan1 interguard wan1`). A per-hub `Prefix` keeps interface
names apart (`w1-paris`, `w2-paris`), and BGP sees one session per site per uplink. See
[docs/multi-wan.md](docs/multi-wan.md) and [examples/multi-wan](examples/multi-wan/), and run the hubs
with the systemd template `contrib/systemd/interguard@.service`.

When every router runs InterGuard and has a tunnel to every other one (a mesh, for
example three sites with two WANs each), see [docs/mesh.md](docs/mesh.md) and
[examples/mesh](examples/mesh/).

## Quick start

On Debian or Ubuntu (amd64 or arm64), from the
[releases page](https://github.com/gilles67/interguard/releases):

```sh
apt install ./interguard_0.2.0_amd64.deb      # also installs iproute2 (and igctl)
interguard version
```

Create the hub's key, readable by root only, and give its public key to the site:

```sh
cd /etc/interguard
(umask 077; igctl genkey > wan1.key)
igctl pubkey < wan1.key
```

Write `/etc/interguard/wan1.conf`, a hub with one remote site:

```ini
[Hub]
PrivateKeyFile = wan1.key  # /etc/interguard/wan1.key
ListenPort = 51820
Prefix = w1-

[Peer]
PublicKey = <public key of the paris site>
Endpoint = 203.0.113.10:51820
PersistentKeepalive = 25
Interface = paris          # creates interface w1-paris
Address = 10.255.1.0/31
```

Check it, start it, watch it:

```sh
interguard check /etc/interguard/wan1.conf
systemctl enable --now interguard@wan1
interguard status wan1
igctl show wan1             # details per peer: carrier, VRF, addresses, handshakes
journalctl -u interguard@wan1 -f
```

Add or change a site later: edit `wan1.conf`, then `systemctl reload interguard@wan1`. Only
what changed is applied; the other sites keep their tunnel and BGP session.

The site runs a standard WireGuard interface with the hub as its only peer and
`AllowedIPs = 0.0.0.0/0, ::/0`. Installation from the .rpm or the tarball, logs, upgrades
and troubleshooting are in [docs/operations.md](docs/operations.md).

## Documentation

| Document | For |
| --- | --- |
| [docs/operations.md](docs/operations.md) | installing, running, upgrading, troubleshooting |
| [docs/configuration.md](docs/configuration.md) | every config key, carrier and `DeadTimeout` |
| [docs/multi-wan.md](docs/multi-wan.md) | one hub per WAN uplink, VRFs, WAN preference in BGP |
| [docs/mesh.md](docs/mesh.md) | InterGuard on every router of a full mesh: keys, tunnel count, names, traps |
| [docs/design.md](docs/design.md) | how it works inside, what changed from wireguard-go |
| [docs/testing.md](docs/testing.md) | tests, the FRR BGP bench, CI |
| [examples/](examples/) | a commented hub, a complete two-WAN router with FRR, and a three-router mesh |
| [CHANGELOG.md](CHANGELOG.md) | what changed in each version |

## Platform

Linux, kernel 5.0 or newer.

## License and trademark

MIT, see [LICENSE](LICENSE) and [NOTICE](NOTICE). InterGuard is derived from wireguard-go,
Copyright (C) WireGuard LLC, also MIT licensed.

InterGuard is an independent project and is not affiliated with or endorsed by the
WireGuard project. "WireGuard" is a registered trademark of Jason A. Donenfeld.

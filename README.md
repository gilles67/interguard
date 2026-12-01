# InterGuard

A fork of [wireguard-go](https://git.zx2c4.com/wireguard-go) with **one network interface
per peer on a single UDP port**. No AllowedIPs filtering, VRF-ready, built for BGP and
dynamic routing.

> Status: early development, not ready for production. A hub with one interface per peer
> runs, with carrier following the tunnel state, and is tested against standard wireguard-go
> peers; `igctl` is still missing. See [docs/design.md](docs/design.md).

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

The wire protocol is unchanged: remote peers run standard WireGuard.

## Multi-WAN routers

On a router with several Internet uplinks, each in its own VRF, run one hub per
WAN, started inside that WAN's VRF (`ip vrf exec vrf-wan1 interguard wan1`). A per-hub `Prefix` keeps interface
names apart (`w1-paris`, `w2-paris`), and BGP sees one session per site per uplink. See
[docs/multi-wan.md](docs/multi-wan.md) and [examples/multi-wan](examples/multi-wan/), and run the hubs
with the systemd template `contrib/systemd/interguard@.service`.

## Example

```ini
[Hub]
PrivateKey = ...
ListenPort = 51820
Prefix = w1-

[Peer]
PublicKey = ...
Endpoint = 203.0.113.10:51820
Interface = paris          # creates w1-paris
Address = 169.254.10.1/30, fe80::1/64
VRF = vrf-core

[Peer]
PublicKey = ...
Endpoint = 198.51.100.20:51820
Interface = lyon           # creates w1-lyon
Address = 169.254.11.1/30, fe80::1/64
VRF = vrf-core
```

See [docs/configuration.md](docs/configuration.md) (draft) for the full multi-WAN example.

## Platform

Linux, kernel 5.0 or newer.

## License and trademark

MIT, see [LICENSE](LICENSE). InterGuard is derived from wireguard-go, Copyright (C) WireGuard
LLC, also MIT licensed.

InterGuard is an independent project and is not affiliated with or endorsed by the
WireGuard project. "WireGuard" is a registered trademark of Jason A. Donenfeld.

# Multi-WAN example

A hub router with two Internet uplinks, WAN 1 and WAN 2, each in its own VRF
(`vrf-wan1`, `vrf-wan2`), and two remote sites, Paris and Lyon, reachable over both. One
InterGuard hub runs per WAN; their interfaces go into `vrf-core`, where BGP runs. WAN 1 is
preferred, WAN 2 takes over when it fails. The full walk-through is in
[docs/multi-wan.md](../../docs/multi-wan.md).

| File | Where it goes | What it is |
| --- | --- | --- |
| `wan1.conf`, `wan2.conf` | hub router, `/etc/interguard/` | the two hubs: prefixes `w1-` and `w2-`, same port, one interface per site, `OverlayVRF = vrf-core`; private keys in `wan1.key` / `wan2.key` |
| `wan1.key`, `wan2.key` | hub router, `/etc/interguard/`, mode 600 | the hubs' private keys, **examples published with the source: never use them** (`(umask 077; igctl genkey > wan1.key)` for your own) |
| `wan1.env`, `wan2.env` | hub router, `/etc/interguard/` | `WAN_VRF=vrf-wan1` / `vrf-wan2` for `interguard@.service` |
| `frr-hub.conf` | hub router, `/etc/frr/frr.conf` | BGP in `vrf-core`, BFD, WAN 1 preferred (local-preference and AS-path prepend) |
| `paris-w1.conf`, `paris-w2.conf` | Paris, `/etc/wireguard/` | the remote side: one standard WireGuard interface per hub |
| `frr-paris.conf`, `frr-lyon.conf` | Paris and Lyon, `/etc/frr/frr.conf` | one BGP session per hub |

Lyon's WireGuard files follow the same pattern as Paris's (`10.255.1.3/31`, `10.255.2.3/31`).

Addressing:

| Tunnel | Hub side | Site side |
| --- | --- | --- |
| `w1-paris` / `paris-w1` | 10.255.1.0/31 | 10.255.1.1/31 |
| `w1-lyon` / `lyon-w1` | 10.255.1.2/31 | 10.255.1.3/31 |
| `w2-paris` / `paris-w2` | 10.255.2.0/31 | 10.255.2.1/31 |
| `w2-lyon` / `lyon-w2` | 10.255.2.2/31 | 10.255.2.3/31 |

Site networks: Paris `192.168.1.0/24` (AS 65001), Lyon `192.168.2.0/24` (AS 65002); the hub
is AS 65000. The keys are examples only: generate your own with `igctl genkey` on the hub
(`wg genkey` on the sites, which run standard WireGuard), and put the hubs' public keys
(`igctl pubkey < wan1.key`) in the sites' files.

The BGP bench (`tests/bgp/run.sh --scenario multiwan`) loads `frr-*.conf` as they are, so
they stay tested.

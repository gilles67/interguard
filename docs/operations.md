# Operating InterGuard

How to install, configure, run, watch, upgrade and remove InterGuard on a Linux router, and
what to check when something does not work. For what the config keys mean, see
[configuration.md](configuration.md); for a router with several uplinks, see
[multi-wan.md](multi-wan.md).

Everything below runs as root (or with `sudo`).

## Install

### Debian, Ubuntu: .deb package

Download the package for your architecture (`amd64` or `arm64`) and the checksums from the
[releases page](https://github.com/gilles67/interguard/releases), check them, then install:

```sh
VERSION=0.1.0
ARCH=$(dpkg --print-architecture)          # amd64 or arm64
base=https://github.com/gilles67/interguard/releases/download/v$VERSION
curl -fLO "$base/interguard_${VERSION}_${ARCH}.deb"
curl -fLO "$base/interguard_${VERSION}_SHA256SUMS"
sha256sum --ignore-missing -c "interguard_${VERSION}_SHA256SUMS"   # must print OK
apt install "./interguard_${VERSION}_${ARCH}.deb"
```

`apt` (rather than `dpkg -i`) also installs the only dependency, `iproute2`. The keys are
generated with `wg`, from `wireguard-tools`: `apt install wireguard-tools`. It installs the
tools only, not the kernel module.

### Fedora, RHEL: .rpm package

```sh
dnf install ./interguard-0.1.0-1.x86_64.rpm     # or .aarch64.rpm
```

### What the package installs

| Path | What |
| --- | --- |
| `/usr/bin/interguard` | the program: daemon, `check`, `status`, `version` |
| `/usr/lib/systemd/system/interguard@.service` | the systemd template, one instance per hub (on Debian, `/lib/systemd/system` is the same directory) |
| `/etc/interguard/` | configuration, mode 700 (it holds private keys) |
| `/etc/interguard/hub.conf.example`, `hub.env.example` | commented examples to copy |
| `/usr/share/doc/interguard/` | these docs, `examples/multi-wan/`, `NOTICE`, the license |

Installing **starts nothing**: no hub runs until you enable one.

### Other distributions

The release also has a tarball per architecture with a static binary, the unit and the
examples:

```sh
tar xzf interguard_0.1.0_linux_amd64.tar.gz
install -m 755 interguard /usr/bin/interguard
install -m 644 contrib/systemd/interguard@.service /etc/systemd/system/
install -d -m 700 /etc/interguard
systemctl daemon-reload
```

Or from source, with Go: `make && make install`.

Check the installation:

```sh
interguard version
systemctl cat interguard@
```

## First configuration

A **hub** is one InterGuard process, with one private key and one UDP port, and one network
interface per remote site. Name it after the WAN uplink it uses: `wan1`. Its configuration is
`/etc/interguard/wan1.conf`.

1. Generate the hub's keys. `umask 077` makes the key file readable by root only. Give the
   public key to the sites.

   ```sh
   cd /etc/interguard
   (umask 077; wg genkey > wan1.key)
   wg pubkey < wan1.key > wan1.pub
   cat wan1.pub
   ```

2. Write the config from the example, then replace the `<...>` placeholders with each
   site's public key. The hub reads its private key from `wan1.key` (`PrivateKeyFile`), so
   the config file holds no secret, unless you add `PresharedKey` (keep those in files too,
   with `PresharedKeyFile`).

   ```sh
   (umask 077; cp hub.conf.example wan1.conf)
   editor wan1.conf
   ```

   A minimal hub with one site:

   ```ini
   [Hub]
   PrivateKeyFile = wan1.key
   ListenPort = 51820
   Prefix = w1-

   [Peer]
   PublicKey = <public key of the paris site>
   Endpoint = 203.0.113.10:51820
   PersistentKeepalive = 25
   Interface = paris
   Address = 10.255.1.0/31
   ```

   This creates the interface `w1-paris` with address `10.255.1.0/31`.

3. Check it. `interguard check` gives the file and line of each mistake, then shows the
   interfaces it would create. It also warns (without failing) when a file is readable by
   others or a key file is outside `/etc/interguard/`:

   ```sh
   interguard check /etc/interguard/wan1.conf
   ```

4. Choose the WAN. To make the hub use one uplink only, put that uplink in a VRF (see
   [multi-wan.md](multi-wan.md#1-create-the-vrfs)) and name the VRF in `wan1.env`:

   ```sh
   cp hub.env.example wan1.env
   editor wan1.env            # WAN_VRF=vrf-wan1
   ```

   Without `wan1.env` (or with `WAN_VRF=` empty), the hub uses the default routing table,
   like any program.

5. Configure the site. The remote side is a standard WireGuard interface with this hub
   as its only peer and `AllowedIPs = 0.0.0.0/0, ::/0`. Use `Table = off` with wg-quick when
   BGP manages the routes. Example:
   [`examples/multi-wan/paris-w1.conf`](../examples/multi-wan/paris-w1.conf). Use the same
   `PersistentKeepalive` on both sides.

## Start and stop

Each hub is an instance of the template `interguard@.service`, named after its
config file:

```sh
systemctl enable --now interguard@wan1     # start now and at every boot
systemctl status interguard@wan1
systemctl reload interguard@wan1           # after changing wan1.conf, see below
systemctl restart interguard@wan1          # after changing wan1.env, or PrivateKey, ListenPort, Prefix
systemctl stop interguard@wan1             # removes its interfaces
systemctl disable interguard@wan1          # no longer at boot
```

Before starting, systemd runs `interguard check`, so a broken config stops the start with
an error in the journal instead of a half-configured hub. A hub that crashes is restarted
after 2 seconds. Stopping a hub removes its interfaces, so the routes through them go away.

When a restart is needed, on a multi-WAN router, restart one hub at a time and wait for its
BGP sessions to come back before the next. The other WAN carries the traffic in the
meantime.

## Changing the configuration

Most changes apply live, without a restart: the other sites keep their interface, tunnel
and BGP session.

1. Edit the file: `editor /etc/interguard/wan1.conf`.
2. Check it: `interguard check /etc/interguard/wan1.conf`.
3. Reload: `systemctl reload interguard@wan1` (or `interguard reload wan1`).

```
$ systemctl reload interguard@wan1
$ journalctl -u interguard@wan1 -n 4 -o cat
INFO: reload: reading the config file hub=wan1 file=/etc/interguard/wan1.conf
INFO: reload: peer changed hub=wan1 interface=w1-lyon peer=vpLXa2CL changed="Address, MTU"
INFO: reload: peer added hub=wan1 interface=w1-nice peer=0hiBD+5/
INFO: reload: done hub=wan1 summary="1 added, 1 changed; 4 peers untouched"
```

The hub compares the new file with the one it runs and changes only what differs:

| Change in the file | What happens |
| --- | --- |
| a `[Peer]` added | its interface is created |
| a `[Peer]` removed | its interface is deleted |
| `Endpoint`, `PresharedKey`, `PersistentKeepalive`, `DeadTimeout` | set on the peer, the session and carrier stay |
| `MTU`, `Address`, `VRF` | set on the running interface, without recreating it |
| `Interface` of a peer | the interface is recreated (the peer is removed and added again) |
| `PublicKey` of a peer | the old peer and its interface go, the new peer gets a new interface |
| `OverlayVRF` | the interfaces that inherit it move to the new VRF |
| `FwMark` | set live |
| `PrivateKey`, `PrivateKeyFile` content, `ListenPort`, `Prefix` | **restart needed**: the reload fails and changes nothing |
| `wan1.env` (`WAN_VRF`) | **restart needed**: it is not part of the reload |

Moving an interface to another VRF, or changing its addresses, restarts the BGP session
over it, as on any router; the other interfaces are not touched.

`systemctl reload` waits for the result (up to 30 s) and fails if the reload failed; the
reason is in the journal and in `/run/interguard/wan1.reload`. A reload fails and **changes
nothing** when:

- the file is invalid (the same messages as `interguard check`);
- a setting that needs a restart changed:

  ```
  hub wan1: reload failed, the hub keeps running:
    ListenPort changed: restart the hub (systemctl restart interguard@wan1)
  ```

- a VRF it uses does not exist, or an interface name it creates is taken.

If applying fails halfway (the kernel refuses an address, for example), the reload fails
and the journal lists each step as applied, failed or not applied. Fix the file and reload
again: the next reload compares with what runs, so it only does what is still missing.

The file always wins. A setting changed live through UAPI (or later `igctl`) and not in the
file is brought back to the file at the next reload, and the journal says so
(`restored=MTU reason="changed outside the config file"`). One exception: an `Endpoint` is only
changed when its line changed in the file, since a peer that roams has a new endpoint
without anything being wrong. A removed `Endpoint` line cannot be undone live: the hub keeps
the last endpoint until a restart.

Reloads never overlap: a reload requested during another one runs right after it.

## Logs

The hub logs to the systemd journal:

```sh
journalctl -u interguard@wan1              # everything
journalctl -u interguard@wan1 -f           # follow
journalctl -u interguard@wan1 -b           # since the last boot
journalctl -u 'interguard@*' --since -1h   # every hub, last hour
```

InterGuard's own lines are `LEVEL: message key=value ...`, with stable keys, so that they
can be filtered:

```
INFO: starting hub=wan1 version=0.2.0 config=/etc/interguard/wan1.conf
INFO: carrier down hub=wan1 interface=w1-paris reason="waiting for a handshake"
INFO: hub started hub=wan1 interfaces=2 port=51820 wan_vrf=vrf-wan1
INFO: carrier up hub=wan1 interface=w1-paris reason="handshake completed"
INFO: carrier down hub=wan1 interface=w1-paris reason="nothing received for 1m20s"
INFO: reload: peer changed hub=wan1 interface=w1-lyon peer=vpLXa2CL changed="Address, MTU"
WARNING: endpoint does not resolve, the peer has no endpoint until it does hub=wan1 interface=w1-nice peer=0hiBD+5/ endpoint=vpn.nice.example.com:51820 error="..." retry_in=5s
ERROR: reload failed, the hub keeps running hub=wan1 error="ListenPort changed: restart the hub (systemctl restart interguard@wan1)"
```

| Key | Value |
| --- | --- |
| `hub` | the hub (`wan1`); on every line |
| `interface` | a peer interface (`w1-paris`) |
| `peer` | a peer's public key, its first 8 base64 characters |
| `reason` | why (carrier changes, removals, restored settings) |
| `error` | what failed |
| `from`, `to` | the old and new value of a change (endpoint, `OverlayVRF`, recreated interface) |

Other keys name what they hold (`endpoint`, `file`, `changed`, `summary`...). Values with
spaces are quoted. Keys are never removed or renamed within 1.x; new ones may appear. Key
material (private and preshared keys) is never logged.

```sh
journalctl -u interguard@wan1 -g 'interface=w1-paris'        # one interface
journalctl -u interguard@wan1 -g '^(WARNING|ERROR):'         # problems only
journalctl -u interguard@wan1 -g 'carrier (up|down)'         # carrier changes
journalctl -u 'interguard@*' -g 'peer=q/fHJtlD' --since today # one peer, every hub
```

`-g` takes a regular expression: escape a `+` in a peer key (`-g 'peer=0hiBD\+5/'`).

Lines from the code inherited from wireguard-go keep their own format,
`ERROR: (wan1) 2026/12/01 10:00:00 peer(q/fH…Bgvs) - ...` (and `DEBUG:` lines with
`LOG_LEVEL=verbose`).

`LOG_LEVEL`, in `/etc/interguard/wan1.env` (restart the hub to apply):

| `LOG_LEVEL` | InterGuard lines | wireguard-go lines |
| --- | --- | --- |
| unset or `error` (default) | `ERROR`, `WARNING`, `INFO` | `ERROR` |
| `verbose` or `debug` | all, with `DEBUG` | all, with `DEBUG` (every handshake and keepalive) |
| `silent` | none | none |

`verbose` is talkative: remove it once done.

## Status

```sh
interguard status            # every running hub
interguard status wan1       # one hub
interguard status --json     # the same, as JSON
```

```
hub wan1 (WAN VRF vrf-wan1): public key 9CjE...Zkc=, port 51820
  INTERFACE  STATE                           LAST HANDSHAKE  RECEIVED  SENT     ENDPOINT            PEER
  w1-lyon    down (waiting for a handshake)  never           0 B       1.2 KiB  198.51.100.20:51820  vpLX...yU=
  w1-paris   up                              12s ago         4.1 MiB   3.8 MiB  203.0.113.10:51820   q/fH...gvs=
```

- **STATE** `up` means the tunnel works: the interface has carrier. When it is `down`, the
  reason says why (see [Troubleshooting](#troubleshooting)).
- **LAST HANDSHAKE** is normally less than 2 minutes ago: sessions are renewed every 2
  minutes while traffic flows.
- The WAN VRF is the one the hub actually runs in, read from the running process.

Other views of the same hub:

```sh
wg show wan1                 # keys, endpoints, handshakes, transfer (wireguard-tools)
ip -br link show | grep w1-  # LOWER_UP: carrier; NO-CARRIER: tunnel down
```

### JSON

`interguard status --json [HUB...]` prints one JSON document, for scripts and monitoring.
It is an API from 1.0.0 on: within 1.x, fields are only added. `schema` changes if a field
is ever removed or changes meaning.

```json
{
  "schema": 1,
  "time": "2026-12-01T10:00:12Z",
  "hubs": [
    {
      "name": "wan1",
      "pid": 4242,
      "wan_vrf": "vrf-wan1",
      "public_key": "nBqa9pQZoo82OOXB8+0ZayeIEdcrgbJ1StyINQrVNT8=",
      "listen_port": 51820,
      "fwmark": null,
      "prefix": "w1-",
      "overlay_vrf": "vrf-core",
      "peers": [
        {
          "public_key": "q/fHJtlDQ446VMIOXW1kulWKkJ3Q4ulH05MhdL1Bgvs=",
          "has_preshared_key": true,
          "interface": "w1-paris",
          "endpoint": "203.0.113.10:51820",
          "last_handshake": "2026-12-01T10:00:00Z",
          "last_handshake_seconds_ago": 12,
          "rx_bytes": 1258291,
          "tx_bytes": 3584,
          "persistent_keepalive_seconds": 25,
          "dead_timeout_seconds": 80,
          "carrier": "up",
          "carrier_reason": "handshake completed",
          "mtu": 1380,
          "addresses": ["10.255.1.0/31"],
          "vrf": "vrf-core",
          "vrf_inherited": true
        }
      ]
    }
  ]
}
```

- Names are snake_case, times RFC 3339 in UTC (with a `_seconds_ago` field computed at
  `time`), byte counts integers.
- A value that is absent or off is `null`, never a missing field: `fwmark`, `prefix`,
  `overlay_vrf`, `vrf` when none; `wan_vrf` in the default VRF (or when unknown); `pid`
  when unknown; `endpoint` and `last_handshake` before the first one.
  `persistent_keepalive_seconds` is `0` when off, `dead_timeout_seconds` `0` when off.
- A peer without an interface of its own (not created by the hub) has `null` for
  `interface`, `carrier`, `mtu`, `addresses`, `vrf`, `vrf_inherited` and
  `dead_timeout_seconds`.
- `vrf` is the VRF the interface is in; `vrf_inherited` says whether it follows
  `overlay_vrf`.
- No key material: only public keys, and `has_preshared_key`.
- Hubs that cannot be read are reported on stderr and left out; the exit status is then
  1, as without `--json`. With no hub running, `hubs` is empty.

## Anti-spoofing

A hub delivers every packet it receives from a peer on that peer's interface, whatever its
source address: BGP may send any prefix over any tunnel, and during a failover a site may
carry traffic of another site. So the hub itself does not check source addresses (until
0.2.0, `AllowedIPs` in `[Peer]` did; it is now refused).

To drop spoofed sources, filter on each peer interface with nftables. This example accepts
from `w1-paris` only the sources in two sets and drops the rest, before routing and
connection tracking:

```
# /etc/nftables.d/interguard-antispoof.nft (include it from /etc/nftables.conf)
table inet antispoof {
	set paris_v4 {
		type ipv4_addr
		flags interval
		elements = { 10.255.1.1, 10.20.0.0/16 }
	}
	set paris_v6 {
		type ipv6_addr
		flags interval
		elements = { fe80::/64, 2001:db8:20::/48 }
	}
	chain prerouting {
		type filter hook prerouting priority raw; policy accept;
		iifname "w1-paris" ip saddr != @paris_v4 counter drop
		iifname "w1-paris" ip6 saddr != @paris_v6 counter drop
	}
}
```

```sh
nft -f /etc/nftables.d/interguard-antispoof.nft
nft list chain inet antispoof prerouting           # the counters show what is dropped
nft add element inet antispoof paris_v4 '{ 10.21.0.0/16 }'    # change the set live
```

- **What goes in the sets is up to you.** Put the site's tunnel address, the IPv6
  link-local range (BGP unnumbered, link-local next hops), and the prefixes the site may
  send from. Keep them in step with the BGP policy: the prefixes you accept from that
  neighbor (its prefix list) are the natural source, and a script can fill the sets from
  it. If a site may carry the traffic of other sites during a failover, their prefixes
  belong in its set too, or that traffic is dropped.
- **One set pair and two rules per interface**, with the interface's full name (Prefix +
  Interface: `w1-paris`, `w2-paris`). Interfaces without rules accept any source.
- It works the same when the interface is in an overlay VRF: the rule matches the peer
  interface, not the VRF. The recipe is tested by `tests/hub-netns.sh` on an interface in a
  VRF.

`rp_filter` (reverse path filtering, IPv4 only) is not a good substitute:

- **Strict mode** (`rp_filter=1`) drops a packet when the route back to its source does not
  leave through the interface it came in on. With several WANs, BGP often sends the
  return traffic over another tunnel than the one the remote site chose (ECMP, WAN
  preference, failover), and strict mode then drops legitimate traffic.
- **Loose mode** (`rp_filter=2`) only checks that the source is reachable through some
  interface. With a default route, nearly every address is, so it protects little.

Leave `rp_filter` at `0` or `2` on the peer interfaces and filter with nftables. Linux
uses the higher of `net.ipv4.conf.all.rp_filter` and the per-interface value, so check
both (`sysctl -a 2>/dev/null | grep '\.rp_filter'`).

## Upgrade

Install the new package as in [Install](#install). An upgrade:

- keeps `/etc/interguard` unchanged;
- does **not** restart the hubs, so the tunnels are not cut at an unexpected moment.
  Running hubs keep the old version until you restart them; the package lists them:

  ```
  interguard: these hubs still run the previous version; restart them when convenient:
    systemctl restart interguard@wan1.service
  ```

Restart them when convenient, one WAN at a time (see [Start and stop](#start-and-stop)),
and check:

```sh
interguard version
interguard status
```

Read the [CHANGELOG](../CHANGELOG.md) first. Before 1.0, a new minor version (0.2.0) may
change the config file; the changelog then says what to change.

## Uninstall

```sh
apt remove interguard        # stops every hub, keeps /etc/interguard
apt purge interguard         # also forgets which hubs were enabled
```

`apt purge` leaves your own files (`wan1.conf`, keys) in `/etc/interguard`; delete them by
hand when they are no longer needed: `rm -r /etc/interguard`. With rpm:
`dnf remove interguard`.

## Troubleshooting

Start with `interguard status` and `journalctl -u interguard@HUB`. The table in
[multi-wan.md](multi-wan.md#troubleshooting) has more cases specific to several WANs.

### The hub does not start

`systemctl status interguard@wan1` shows the last lines of the journal.

| Message | Cause and fix |
| --- | --- |
| `wan1.conf:12: ...` | a mistake in the config at that line: fix it, check with `interguard check` |
| `ConditionPathExists=/etc/interguard/wan1.conf was not met` | the instance name must match the file name: `interguard@wan1` reads `wan1.conf` |
| `hub wan1 is already running (pid N)` | another process runs this hub, often a manual `interguard wan1`: stop it |
| `interface w1-paris (...) already exists` | two hubs with the same `Prefix`, or a leftover interface: `ip -d link show w1-paris`, then `ip link del w1-paris` |
| `VRF vrf-core: Link not found (VRFs are not created by InterGuard)` | the overlay VRF named in a `[Peer]` does not exist: create it in the network configuration |
| `Invalid VRF name` | the WAN VRF named in `wan1.env` does not exist (yet): create it in the network configuration, which runs before `network-online.target` |

### No handshake (`down (waiting for a handshake)`)

The two sides have not agreed on a session yet. In order:

1. **Keys.** The site's peer key must be the hub's public key (`cat /etc/interguard/wan1.pub`,
   or the first line of `interguard status wan1`). The hub's `PublicKey` must be the site's
   public key (`wg show` on the site). A key copied with a missing character is the most
   common cause.
2. **Who knows whom.** At least one side needs an `Endpoint` that the other can be reached
   at. A site behind NAT must have the hub as its `Endpoint`, with `PersistentKeepalive`.
   With a host name as `Endpoint`, check that it resolved: the journal says
   `endpoint ... resolved to ...`, or `warning: endpoint ... does not resolve`, and
   `wg show wan1 endpoints` shows `(none)` for that peer until it does. If the journal also
   says `DNS servers in /etc/resolv.conf unreachable from VRF vrf-wan1`, the hub, which
   runs in its WAN VRF, cannot reach the DNS servers (systemd-resolved's `127.0.0.53` is
   the usual case): use a resolver reachable from each WAN VRF, or addresses as endpoints
   (see [multi-wan.md](multi-wan.md#dns-and-the-wan-vrf)).
3. **Packets reach the hub.** Watch UDP on the WAN interface while the site retries
   (every 5 seconds):

   ```sh
   tcpdump -ni eth-w1 udp port 51820
   ```

   No packets in: the site, the ISP or a firewall in between blocks them. Open UDP
   `ListenPort` inbound on that WAN (nftables, the ISP box's port forwarding). Packets in
   but no answer out: keys (step 1), or the hub listens on another WAN (next point).
4. **The right WAN.** `ss -uanp | grep 51820` must show `%vrf-wan1` for a hub that should
   run in `vrf-wan1`, and `ip route show vrf vrf-wan1` must have a default route.
5. **The details.** Set `LOG_LEVEL=verbose` in `wan1.env`, restart, and look for
   `Received handshake initiation` or `Sending handshake initiation` in the journal.

### Interface goes down: `nothing received for ...`

The session existed, but the site sent nothing for `DeadTimeout`. The site is down or its
WAN is cut; or the site sends no keepalives. Set `PersistentKeepalive` on the site too, with
the same value as on the hub. If the link is merely quiet, increase `DeadTimeout`.

### Small packets pass, big ones do not (MTU)

Typical signs:
- `ping` works, but SSH stalls after login and web pages or file transfers hang;
- a BGP session reaches `Established`, then drops when the routes are exchanged.

Every packet in the tunnel gets 60 bytes of headers (80 if the WAN uses IPv6). It must
still fit in the WAN's MTU. With the default tunnel MTU of 1420, the WAN needs 1500 bytes.
That is not the case with PPPoE (1492) or a 4G/5G link (often 1420 to 1460).

Find the largest packet that crosses, here for a 1420 tunnel (1392 + 28 bytes of IP/ICMP
headers = 1420):

```sh
ping -M do -s 1392 -I w1-paris 10.255.1.1     # the site's tunnel address
```

If it fails while `-s 1300` works, lower `MTU` on the `[Peer]` (for PPPoE: 1412, or 1392
with an IPv6 WAN). Use the same MTU on the site's interface, then restart both sides. On a
multi-WAN router, each WAN may need its own value, set in that WAN's hub.

### VRF problems

- **The hub uses the wrong WAN, or `interguard status` shows no WAN VRF.** `WAN_VRF` is
  missing from `/etc/interguard/wan1.env`, or the hub was started by hand without
  `ip vrf exec`. Check with `systemctl cat interguard@wan1` and
  `ip vrf identify $(systemctl show -p MainPID --value interguard@wan1)`.
- **`Failed to setup vrf cgroup2 directory` or `Failed to load BPF prog`.** `ip vrf exec`
  needs cgroup v2 and the capability `CAP_BPF`. Both are there with the packaged unit on a
  current systemd. If you edited `CapabilityBoundingSet` in an override, put `CAP_BPF` back
  (`CAP_SYS_ADMIN` on kernels older than 5.8).
- **The tunnel is up, but no traffic or no BGP.** The peer interfaces must be in the
  overlay VRF (`ip -d link show w1-paris` shows `vrf_slave` and the table), and the routing
  daemon must run in that VRF. Test with `ping -I vrf-core 10.255.1.1`. A plain `ping
  10.255.1.1` from the default VRF does not see addresses in `vrf-core`.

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
VERSION=0.2.0
ARCH=$(dpkg --print-architecture)          # amd64 or arm64
base=https://github.com/gilles67/interguard/releases/download/v$VERSION
curl -fLO "$base/interguard_${VERSION}_${ARCH}.deb"
curl -fLO "$base/interguard_${VERSION}_SHA256SUMS"
sha256sum --ignore-missing -c "interguard_${VERSION}_SHA256SUMS"   # must print OK
apt install "./interguard_${VERSION}_${ARCH}.deb"
```

`apt` (rather than `dpkg -i`) also installs the only dependency, `iproute2`. The package
has two programs: `interguard`, the daemon, and `igctl`, which generates keys and shows and
changes running hubs. `wireguard-tools` is not needed.

### Fedora, RHEL: .rpm package

```sh
dnf install ./interguard-0.2.0-1.x86_64.rpm     # or .aarch64.rpm
```

### What the package installs

| Path | What |
| --- | --- |
| `/usr/bin/interguard` | the daemon, and `check`, `status`, `reload`, `version` |
| `/usr/bin/igctl` | keys, state and live changes of running hubs (see [igctl](#igctl)) |
| `/usr/lib/systemd/system/interguard@.service` | the systemd template, one instance per hub (on Debian, `/lib/systemd/system` is the same directory) |
| `/usr/lib/systemd/system/interguard-exporter.service` | the Prometheus exporter, not enabled (see [Metrics](#metrics)) |
| `/etc/interguard/` | configuration, mode 700 (it holds private keys) |
| `/etc/interguard/hub.conf.example`, `hub.env.example`, `exporter.env.example` | commented examples to copy |
| `/usr/share/doc/interguard/` | these docs, `examples/multi-wan/`, `NOTICE`, the license |

Installing **starts nothing**: no hub runs until you enable one.

### Other distributions

The release also has a tarball per architecture with a static binary, the unit and the
examples:

```sh
tar xzf interguard_0.2.0_linux_amd64.tar.gz
install -m 755 interguard igctl /usr/bin/
install -m 644 contrib/systemd/interguard@.service contrib/systemd/interguard-exporter.service /etc/systemd/system/
install -d -m 700 /etc/interguard
systemctl daemon-reload
```

Or from source, with Go 1.26.3 or newer: `make && make install`.

Check the installation:

```sh
interguard version
igctl version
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
   (umask 077; igctl genkey > wan1.key)
   igctl pubkey < wan1.key > wan1.pub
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

### Hardening of the units

Both units run as root (the UAPI sockets are root's, as `wg` expects) with only the
capabilities they need, and systemd's sandboxing: read-only system, no access to `/home`,
a private `/tmp`, a device allow list (`/dev/net/tun` for the hub, none for the exporter),
a system call filter (`@system-service`, plus `bpf()` for `ip vrf exec`), no namespaces,
no writable and executable memory, `UMask=0077`. Each unit lists, in comments, the
directives left out and why: `ip vrf exec` creates a cgroup and attaches a BPF program to
it, so `ProtectControlGroups` and `ProtectKernelTunables` stay off.

```sh
systemd-analyze security interguard@wan1.service      # 2.7 OK
systemd-analyze security interguard-exporter.service  # 2.7 OK
```

The package test checks these scores (`tests/package/exposure-max`). If you add a
drop-in (`systemctl edit interguard@wan1`) that loosens the sandbox, `systemd-analyze
security` shows what it costs. If a hub dies with `status=31/SYS` in `systemctl status`, a
system call was refused by the filter: please report it, with the journal.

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

To change one peer without editing the file first, for a test or an emergency, use
[`igctl peer`](#changing-a-peer-live); the next reload undoes it unless the file is changed
too.

The file always wins. A setting changed live through UAPI (`igctl peer`, `wg set`) and not in the
file is brought back to the file at the next reload, and the journal says so
(`restored=MTU reason="changed outside the config file"`). One exception: an `Endpoint` is only
changed when its line changed in the file, since a peer that roams has a new endpoint
without anything being wrong. A removed `Endpoint` line cannot be undone live: the hub keeps
the last endpoint until a restart.

Reloads never overlap: a reload requested during another one runs right after it.

A reload also brings up again an interface [set down by hand](#what-the-hub-restores)
(`restored=up`).

## What the hub restores

The hub watches its interfaces (netlink events) and puts back what its configuration says
when something else changes them: an administrator by mistake, a script, a network
manager. "Its configuration" is the running state: the config file plus live changes made
with `igctl peer`. Every restore is logged with what was found and what was restored, and
counted (`interguard_interface_restores_total`).

| Outside change | What the hub does |
| --- | --- |
| interface deleted (`ip link del w1-paris`) | creates it again with its MTU, addresses and VRF, and brings it up. The WireGuard session is kept: the carrier comes back as soon as the site is heard from (its next keepalive). |
| address removed or added (`ip addr del/add`) | puts the configured addresses back and removes the others. IPv6 link-local addresses (`fe80::/10`) that are not configured are left alone: the kernel may add them. |
| MTU changed | sets the configured MTU again |
| interface moved to another VRF, or out of its VRF | moves it back |
| **interface set down** (`ip link set w1-paris down`) | **respected**: an operator taking a link down (for instance to drain BGP before maintenance) means it. The hub logs it, `interguard status` and `igctl show` show `admin down`, and it stays down until `igctl peer set wan1 --interface paris --up`, a reload or a restart. MTU and VRF are still restored meanwhile; addresses once it is up again. |
| **overlay VRF missing** at start, or deleted later | the interface is kept **down**, out of any VRF and without addresses, and its carrier is down with the reason `VRF vrf-core missing`. In the default VRF its addresses and routes would leak into the main table (an IPv4 address even keeps its local route on a down link). When the VRF appears, the hub puts the interface in it, adds its addresses and brings it up. Both transitions are logged. |

```
INFO: interface restored hub=wan1 interface=w1-paris restored=interface found="interface deleted"
INFO: interface restored hub=wan1 interface=w1-paris restored=mtu,address found="mtu 1500, address 10.255.1.0/31 missing"
WARNING: interface set down by hand: left down hub=wan1 interface=w1-paris hint="igctl peer set wan1 --interface w1-paris --up, a reload or a restart brings it up"
INFO: interface up again hub=wan1 interface=w1-paris
WARNING: VRF missing: interface kept down hub=wan1 interface=w1-lyon vrf=vrf-core
INFO: VRF present: interface enslaved and up hub=wan1 interface=w1-lyon vrf=vrf-core
ERROR: interface keeps changing: restores stopped hub=wan1 interface=w1-paris restores="more than 5 in 1m0s" retry=5m0s cause="another program probably manages it, such as systemd-networkd or NetworkManager (see docs/operations.md)"
```

A missing overlay VRF no longer stops a hub from starting: the VRF may be created later in
the boot, or by hand. A `VRF` name that exists but is not a VRF (a typo hitting another
link) is still an error. `systemctl reload` still refuses a new VRF that does not exist:
there the mistake is more likely a typo, and the reload changes nothing.

**Fight protection.** If the same interface needs restoring more than 5 times in 60
seconds, another program is changing it back each time. The hub stops restoring that
interface, logs the error above, and tries again after 5 minutes. Find the other program
(below) rather than raising the limit.

### Keep network managers away from InterGuard interfaces

InterGuard creates and configures its interfaces itself. A network manager that also
manages them would fight with the hub (and the fight protection would then leave the
interface as the manager set it). Tell it to leave them alone, by the hubs' prefixes.

systemd-networkd, `/etc/systemd/network/10-interguard.network` (sorted before the other
`.network` files):

```ini
[Match]
Name=w1-* w2-*

[Link]
Unmanaged=yes
```

NetworkManager, `/etc/NetworkManager/conf.d/interguard.conf`:

```ini
[keyfile]
unmanaged-devices=interface-name:w1-*;interface-name:w2-*
```

Then `networkctl reload` or `systemctl reload NetworkManager`. Check with `networkctl list`
(`unmanaged`) or `nmcli device` (`unmanaged`). The VRFs themselves stay with the network
manager: InterGuard never creates or deletes them.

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
INFO: interface restored hub=wan1 interface=w1-paris restored=address found="address 10.255.1.0/31 missing"
ERROR: reload failed, the hub keeps running hub=wan1 error="ListenPort changed: restart the hub (systemctl restart interguard@wan1)"
```

| Key | Value |
| --- | --- |
| `hub` | the hub (`wan1`); on every line |
| `interface` | a peer interface (`w1-paris`) |
| `peer` | a peer's public key, its first 8 base64 characters |
| `reason` | why (carrier changes, removals, restored settings) |
| `restored`, `found` | what the hub put back after an outside change, and what it found ([What the hub restores](#what-the-hub-restores)) |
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
  reason says why (see [Troubleshooting](#troubleshooting)). `admin down`: the interface
  was set down by hand and the hub leaves it so ([What the hub restores](#what-the-hub-restores)).
- **LAST HANDSHAKE** is normally less than 2 minutes ago: sessions are renewed every 2
  minutes while traffic flows.
- The WAN VRF is the one the hub actually runs in, read from the running process.

Other views of the same hub:

```sh
igctl show wan1              # keys, endpoints, handshakes, transfer, carrier, VRF, addresses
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
          "vrf_inherited": true,
          "admin_down": false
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
  `interface`, `carrier`, `mtu`, `addresses`, `vrf`, `vrf_inherited`, `admin_down` and
  `dead_timeout_seconds`.
- `admin_down` is `true` when the interface was set down by hand and the hub leaves it
  down (added in 0.3.0; still schema 1, since fields are only added).
- `vrf` is the VRF the interface is in; `vrf_inherited` says whether it follows
  `overlay_vrf`.
- No key material: only public keys, and `has_preshared_key`.
- Hubs that cannot be read are reported on stderr and left out; the exit status is then
  1, as without `--json`. With no hub running, `hubs` is empty.

## igctl

`igctl` comes with `interguard` and replaces `wg` (wireguard-tools) on a hub. It talks to
the hubs through their UAPI sockets (`/var/run/wireguard/HUB.sock`), as root.

| Command | What |
| --- | --- |
| `igctl genkey` | a new private key, as `wg genkey` |
| `igctl pubkey` | the public key of the private key on stdin, as `wg pubkey` |
| `igctl genpsk` | a new preshared key, as `wg genpsk` |
| `igctl show [--json] [HUB...]` | the running hubs, all by default |
| `igctl peer add\|set\|remove HUB ...` | change one peer live |
| `igctl reload HUB` | the same as `interguard reload HUB` |
| `igctl metrics [--output FILE] [HUB...]` | Prometheus metrics, for the textfile collector (see [Metrics](#metrics)) |
| `igctl exporter [--listen ADDR:PORT] [HUB...]` | the same over HTTP, at `/metrics` |
| `igctl version`, `igctl help [COMMAND]`, `igctl COMMAND --help` | |

Exit status: 0 success, 1 error (a hub not running, a value refused), 2 wrong usage
(unknown option, missing argument).

### Keys

```sh
cd /etc/interguard
(umask 077; igctl genkey > wan1.key)          # private key, readable by root only
igctl pubkey < wan1.key > wan1.pub            # its public key, for the sites
(umask 077; igctl genpsk > wan1-paris.psk)    # a preshared key, for PresharedKeyFile
```

Keys are base64, one per line, compatible with `wg`: a key made with either works with the
other. Like `wg`, `genkey` and `genpsk` warn when the file they write to can be read by
others. `pubkey` fails without printing its input when it is not a key.

### Show

```
$ igctl show wan1
hub: wan1
  public key: nBqa9pQZoo82OOXB8+0ZayeIEdcrgbJ1StyINQrVNT8=
  private key: (hidden)
  listening port: 51820
  prefix: w1-
  overlay vrf: vrf-core
  wan vrf: vrf-wan1
  pid: 4242

peer: vpLXa2CL958R9k+OOEylQxrDAE0mEfTdeDFsfHxWAyU=
  interface: w1-lyon
  carrier: down (nothing received for 1m20s)
  vrf: vrf-partner
  mtu: 1420
  addresses: 10.255.1.2/31, fe80::1/64
  endpoint: 198.51.100.20:51820
  persistent keepalive: every 25 seconds
  dead timeout: 1 minute, 20 seconds

peer: q/fHJtlDQ446VMIOXW1kulWKkJ3Q4ulH05MhdL1Bgvs=
  interface: w1-paris
  carrier: up
  vrf: vrf-core (inherited)
  mtu: 1380
  addresses: 10.255.1.0/31
  preshared key: (hidden)
  endpoint: 203.0.113.10:51820
  latest handshake: 12 seconds ago
  transfer: 1.20 MiB received, 3.50 KiB sent
  persistent keepalive: every 25 seconds
  dead timeout: 1 minute, 20 seconds
```

The layout is that of `wg show`, with per peer its interface, carrier (and why it is down),
VRF (`(inherited)` when it follows `OverlayVRF`), MTU and addresses. Lines without a value
are left out, as with `wg` (`latest handshake` before the first one, `transfer` before any
traffic). `igctl show --json` prints exactly the `interguard status --json` document (see
[JSON](#json)). Private and preshared keys are never shown.

### Changing a peer live

```sh
igctl peer add wan1 --public-key 0hiBD+5/... --interface nice \
    --endpoint 198.51.100.30:51820 --keepalive 25 --address 10.255.1.4/31
igctl peer set wan1 --interface nice --mtu 1380
igctl peer set wan1 --interface nice --replace-addresses --address 10.255.1.6/31
igctl peer remove wan1 --interface nice
```

| Option | `[Peer]` key | Notes |
| --- | --- | --- |
| `--public-key KEY` | `PublicKey` | `set` and `remove`: this or `--interface` names the peer |
| `--interface NAME` | `Interface` | the name after the hub's `Prefix` (`nice` for `w1-nice`); `set` and `remove` also take the full name |
| `--endpoint HOST:PORT` | `Endpoint` | a host name is resolved once, by `igctl`, in the VRF `igctl` runs in (use `ip vrf exec vrf-wan1 igctl ...` for the hub's WAN VRF), and not again |
| `--keepalive N\|off` | `PersistentKeepalive` | with `set` and without `--dead-timeout`, the dead timeout goes back to its default for N |
| `--dead-timeout N\|off` | `DeadTimeout` | |
| `--address CIDR` | `Address` | repeat for several; `set` adds to the current addresses |
| `--replace-addresses` | | `set` only: the `--address` options replace all addresses (none: remove them all) |
| `--mtu N` | `MTU` | |
| `--vrf NAME\|off` | `VRF` | without it, `add` uses the hub's `OverlayVRF` |
| `--preshared-key-file PATH` | `PresharedKeyFile` | a file written by `igctl genpsk`, relative to the current directory |
| `--up` | | `set` only: brings the interface up again after it was set down by hand (`admin down`) |

- The values are checked with the rules of the config file, with the same messages. `set`
  checks the peer as it will be: its running settings with the options on top.
- Each command is one UAPI transaction. `set` sends only what changes: the peer keeps its
  interface, session and carrier, as with a reload. `remove` deletes the interface.
- `add` refuses a public key or an interface name the hub already has.
- **The change is live only.** The next reload or restart brings the hub back to its
  config file, so `igctl` prints:

  ```
  Note: live change only: the next reload or restart of hub wan1 undoes it, unless /etc/interguard/wan1.conf is changed too.
  ```

  Make the same change in the file to keep it. The reload journal lists what it undid
  (`reason="added outside the config file"`, `restored=MTU`).
- If the hub refuses the change (an address the kernel refuses, a VRF name taken by
  another kind of link), `igctl` fails with the hub's errno and the hub's journal says
  why. A VRF that does not exist is accepted: the interface stays down until it does.

`wg set`, `wg show` and `wg showconf` still work on a hub for keys, endpoints and
handshakes, but they know nothing of interfaces, carrier or VRFs.

## Metrics

The hubs keep counters (handshake abuse, time under load, carrier changes, handshakes
without answer) and report them, with bytes and handshake times, through their UAPI
sockets. `igctl` turns them into Prometheus metrics. The hubs serve no HTTP themselves:
each runs in its WAN VRF, where a TCP socket would be reachable from the WAN side only.

Two ways to get them into Prometheus:

- **`igctl exporter`**, an HTTP server with `/metrics`, run by
  `interguard-exporter.service`. It reads the hubs at each scrape, nothing is cached.
- **`igctl metrics`**, for the node_exporter textfile collector, run by a timer.

### The exporter

```sh
cp /etc/interguard/exporter.env.example /etc/interguard/exporter.env   # optional
systemctl enable --now interguard-exporter
curl -s http://127.0.0.1:10064/metrics | grep interguard_hub_up
```

`/etc/interguard/exporter.env`:

| Variable | Default | What |
| --- | --- | --- |
| `LISTEN` | `127.0.0.1:10064` | address and port of `/metrics` |
| `MGMT_VRF` | none | start with `ip vrf exec $MGMT_VRF`, so that the exporter is reachable from the management VRF; with `LISTEN=0.0.0.0:10064`, from that VRF only |
| `HUBS` | every hub found | hubs to export, separated by spaces (`HUBS="wan1 wan2"`) |

- The port, 10064, follows the
  [Prometheus default port allocations](https://github.com/prometheus/prometheus/wiki/Default-port-allocations):
  the 9100-9999 range has no free port left, and the exporters outside it are numbered
  from 10001 on without a gap up to 10063.
- The exporter has no TLS and no authentication: keep it on `127.0.0.1`, in a management
  VRF, or behind a reverse proxy.
- It runs as root, to reach the hubs' sockets, but **without any capability** (`setpriv`
  empties the bounding set after `ip vrf exec`), in a read-only file system.
- Without `HUBS`, it exports every hub found: running (UAPI socket), or run since boot
  (lock file in `/run/interguard`). A hub that stopped stays visible as
  `interguard_hub_up 0` until the next boot. Set `HUBS` so that a hub that never started
  shows too.

Prometheus side:

```yaml
scrape_configs:
  - job_name: interguard
    static_configs:
      - targets: ["router1.example.net:10064"]
```

### The textfile collector

`igctl metrics --output FILE` writes the same metrics to a file, through a temporary file
renamed over it, so that node_exporter never reads half a file. A timer every 15 s:

```ini
# /etc/systemd/system/interguard-metrics.service
[Unit]
Description=InterGuard metrics for the node_exporter textfile collector

[Service]
Type=oneshot
ExecStart=/usr/bin/igctl metrics --output /var/lib/prometheus/node-exporter/interguard.prom
```

```ini
# /etc/systemd/system/interguard-metrics.timer
[Unit]
Description=InterGuard metrics every 15 s

[Timer]
OnBootSec=15s
OnUnitActiveSec=15s
AccuracySec=1s

[Install]
WantedBy=timers.target
```

```sh
systemctl daemon-reload
systemctl enable --now interguard-metrics.timer
```

node_exporter must run with `--collector.textfile.directory=/var/lib/prometheus/node-exporter`
(the default of Debian's `prometheus-node-exporter`).

### Metric list

Labels: `hub` on every metric; `interface` (empty for a peer without its own interface)
and `peer` (public key) on per-peer metrics. Counters start at 0 when the hub starts, or
when a peer is added; Prometheus' `rate()` and `increase()` handle the resets.

| Metric | Type | What |
| --- | --- | --- |
| `interguard_hub_up` | gauge | 1 if the hub answers on its UAPI socket, 0 if not (stopped, or not responding) |
| `interguard_hub_info` | gauge | always 1; labels `public_key`, `wan_vrf`, `overlay_vrf`, `prefix`, `listen_port` |
| `interguard_hub_peers` | gauge | number of peers |
| `interguard_hub_invalid_mac1_packets_total` | counter | handshake messages dropped for an invalid `mac1`: not made with this hub's public key (scans, garbage, a site with a wrong key for the hub) |
| `interguard_hub_rate_limited_handshakes_total` | counter | handshake messages refused by the per-address rate limiter (only active under load) |
| `interguard_hub_cookie_replies_sent_total` | counter | cookie replies sent: under load, handshakes must first prove their source address |
| `interguard_hub_unknown_peer_handshakes_total` | counter | handshake initiations made for the hub's public key by a key that is not one of its peers: a site configured with a wrong key, a peer removed from the hub but not from the site, or a probe |
| `interguard_hub_under_load_seconds_total` | counter | time spent under load, in seconds: the handshake queue was filling (a flood of handshake messages) |
| `interguard_hub_under_load` | gauge | 1 while under load |
| `interguard_process_goroutines` | gauge | goroutines of the hub's process |
| `interguard_process_open_fds` | gauge | open file descriptors of the hub's process |
| `interguard_process_resident_memory_bytes` | gauge | resident memory (RSS) of the hub's process: what it really uses |
| `interguard_process_heap_bytes` | gauge | Go heap in use; includes the packet buffers reserved per peer interface (up to 8 MiB each, mostly never touched), so it is far above the RSS: watch the RSS for memory use. The RSS grows towards it as peer interfaces are created again (restores, peers added), up to about 8 MiB per peer ([soak test results](testing.md#results)) |
| `interguard_peer_receive_bytes_total` | counter | bytes received from the peer |
| `interguard_peer_transmit_bytes_total` | counter | bytes sent to the peer |
| `interguard_peer_last_handshake_timestamp_seconds` | gauge | Unix time of the last handshake, 0 if none yet |
| `interguard_peer_handshake_timeouts_total` | counter | handshake initiations to the peer that got no answer within 5 s |
| `interguard_peer_carrier_up` | gauge | 1 if the peer's interface has carrier (the tunnel works); only for peers with an interface |
| `interguard_peer_carrier_up_changes_total` | counter | times the carrier went up |
| `interguard_peer_carrier_down_changes_total` | counter | times the carrier went down (not counting the initial down when the interface is created) |
| `interguard_interface_restores_total` | counter | times the hub restored the interface after an outside change ([What the hub restores](#what-the-hub-restores)) |
| `interguard_interface_admin_down` | gauge | 1 while the interface is set down by hand and left down |

"Under load" is wireguard-go's defense against handshake floods: while it lasts, a
handshake is only processed if it carries a cookie proving its source address, and each
address is rate limited. A site with a valid key still gets through, a few seconds later.
The counters show such attacks on the UDP port, so they can be alerted on.

### Alert rules

Examples, to adapt (thresholds, durations, labels):

```yaml
groups:
  - name: interguard
    rules:
      - alert: InterGuardHubDown
        expr: interguard_hub_up == 0
        for: 1m
        annotations:
          summary: "Hub {{ $labels.hub }} is not running"
      - alert: InterGuardCarrierDown
        expr: interguard_peer_carrier_up == 0
        for: 2m
        annotations:
          summary: "{{ $labels.interface }} on hub {{ $labels.hub }} has no carrier"
      - alert: InterGuardNoHandshake
        # Sessions are renewed every 2 minutes while traffic flows (keepalives
        # included); also fires for a peer that never had a handshake.
        expr: time() - interguard_peer_last_handshake_timestamp_seconds > 10 * 60
        for: 1m
        annotations:
          summary: "No handshake with {{ $labels.interface }} on hub {{ $labels.hub }} for 10 minutes"
      - alert: InterGuardCarrierFlapping
        expr: increase(interguard_peer_carrier_down_changes_total[1h]) > 5
        annotations:
          summary: "{{ $labels.interface }} on hub {{ $labels.hub }} went down {{ $value }} times in an hour"
      - alert: InterGuardInterfaceRestored
        # Something else changes the hub's interfaces: a network manager?
        expr: increase(interguard_interface_restores_total[1h]) > 0
        annotations:
          summary: "{{ $labels.interface }} on hub {{ $labels.hub }} was restored {{ $value }} times in an hour"
      - alert: InterGuardAdminDown
        expr: interguard_interface_admin_down == 1
        for: 1h
        annotations:
          summary: "{{ $labels.interface }} on hub {{ $labels.hub }} has been set down by hand for an hour"
      - alert: InterGuardInvalidPackets
        expr: rate(interguard_hub_invalid_mac1_packets_total[5m]) > 10
        for: 5m
        annotations:
          summary: "Hub {{ $labels.hub }} receives {{ $value }} invalid handshake messages/s"
      - alert: InterGuardHandshakesRateLimited
        expr: rate(interguard_hub_rate_limited_handshakes_total[5m]) > 1
        for: 5m
        annotations:
          summary: "Hub {{ $labels.hub }} rate limits {{ $value }} handshakes/s"
      - alert: InterGuardUnderLoad
        # increase() also catches load periods shorter than the scrape interval.
        expr: increase(interguard_hub_under_load_seconds_total[5m]) > 0
        annotations:
          summary: "Hub {{ $labels.hub }} was under handshake load for {{ $value }} s in 5 minutes"
```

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
  interface, not the VRF. `tests/hub-netns.sh` loads the recipe from this page, as written,
  on an interface in a VRF, and checks that IPv4 and IPv6 sources outside the sets are
  dropped and the others pass.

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

### AppArmor

The .deb installs an AppArmor profile for `/usr/bin/interguard`,
`/etc/apparmor.d/usr.bin.interguard`, and loads it when AppArmor is enabled (Debian and
Ubuntu enable it by default). It is in **complain mode** in 0.3.0: what it would forbid
is logged, nothing is blocked. 1.0.0 switches it to enforce mode. It covers every
subcommand: the hub, `check`, `status`, `reload`.

What it allows, and nothing else:

- reading `/etc/interguard/` (configs, `.env` files, key files), and of the rest of
  `/etc` only what the Go runtime and its resolver read (`resolv.conf`, `hosts`,
  `nsswitch.conf`, `host.conf`, `localtime`);
- `/dev/net/tun`; `/run/interguard/` (locks, reload results); the UAPI sockets in
  `/run/wireguard/`;
- its own `/proc` files and the cgroup of the hubs (`interguard status` reads their WAN
  VRF there; never the environment of another process);
- the capabilities `CAP_NET_ADMIN` and `CAP_NET_BIND_SERVICE`; UDP, netlink and UNIX
  sockets, and TCP for DNS answers too large for UDP;
- running `/usr/bin/interguard` itself (its re-exec when it goes to the background), and
  no other program, and no shared library: the released binaries are static;
- receiving the lifecycle signals (`TERM`, `INT`, `KILL`, `CONT`, `STOP`, `HUP`, `USR1`,
  `USR2`) from any sender: systemd (which sends `CONT` right after `TERM`) is unconfined
  on a host, but in a container it carries the label of its runtime (`crun` on Ubuntu
  24.04).

It never loads a kernel module: the kernel's attempt to load one named after an
interface that is gone (an ioctl on a deleted peer interface, before the hub restores it)
is refused without a log line. Sockets and files created in another mount namespace (the
unit's sandbox, `ip netns exec`) are named from the root (`attach_disconnected`), so
`interguard status` and `reload` reach a hub run by systemd.

So a compromised hub can neither read other keys or configs nor start a shell. The
profile does not limit what `CAP_NET_ADMIN` allows through netlink.

Consequences:

- **Key files must stay under `/etc/interguard/`** (`PrivateKeyFile`,
  `PresharedKeyFile`); `interguard check` warns otherwise.
- In enforce mode, `interguard check` can only read files under `/etc/interguard/`:
  copy a new config there before checking it.
- `ip vrf exec` is not confined: it runs before the profile applies, then executes
  `/usr/bin/interguard`, which enters the profile. The systemd unit's `sh` likewise.

Reading denials (complain mode logs them as `ALLOWED`, enforce mode as `DENIED`):

```sh
journalctl -k -g 'apparmor=.*profile="interguard"'
```

Each line names the operation, the file (`name=`) and the permission requested
(`requested_mask=`). Please report a denial that a normal use triggers.

**Enforce mode now:** `aa-enforce /usr/bin/interguard` (package `apparmor-utils`), or
without it:

```sh
sed -i 's/,complain)/)/' /etc/apparmor.d/usr.bin.interguard
apparmor_parser -r /etc/apparmor.d/usr.bin.interguard
grep interguard /sys/kernel/security/apparmor/profiles     # interguard (enforce)
```

The profile is a conffile: an upgrade that changes it asks whether to keep your version.
**Site additions** (another directory for keys, for example) go in
`/etc/apparmor.d/local/usr.bin.interguard`, created empty by the package and never
replaced by upgrades; reload the profile after editing it (`apparmor_parser -r
/etc/apparmor.d/usr.bin.interguard`).

`igctl` has no profile: its file arguments (`--output`, `--preshared-key-file`) take any
path the administrator gives, and the exporter already runs without any capability
(`setpriv`, see [Hardening of the units](#hardening-of-the-units)).

**Distributions without AppArmor** (RHEL, Fedora and others using SELinux, or none): the
.rpm ships no profile, and the hub only gets the systemd hardening. An SELinux policy is
out of scope for 1.0.0.

## Protecting the UDP port

A hub's UDP port is open to the Internet, as any WireGuard port. What reaches it costs
little:

- A packet that is not WireGuard, or a handshake message without a valid `mac1` (made
  without the hub's public key), is dropped after one hash, silently, and counted
  (`interguard_hub_invalid_mac1_packets_total`).
- A handshake initiation with a valid `mac1` (whoever knows the hub's public key, which is
  not secret, can make one) costs one Curve25519 operation before it fails. When they come
  faster than the hub can process them, the hub goes **under load**: it answers each
  initiation with a cookie and only processes those that come back with it (proving their
  source address), at most 20 per second per source address
  (`interguard_hub_under_load`, `..._cookie_replies_sent_total`,
  `..._rate_limited_handshakes_total`).
- Data packets of established sessions are checked against their session keys and never
  wait behind handshakes: established tunnels, their carrier and the BGP sessions over them
  stay up.

The BGP bench checks this (`tests/bgp/run.sh --scenario flood`): floods of 200,000 invalid
and 20,000 valid initiations per second, from 62 addresses, against a hub limited to 2
CPUs, for 60 s each, do not move any carrier or BGP/BFD session of its sites. One case
needs a setting: [spoofed floods on the WAN subnet](#spoofed-floods-and-the-neighbour-queue).

The nftables recipes below drop such floods in the kernel, before the hub sees them. They
are written for a hub in a WAN VRF (`ip vrf exec`, as `interguard@.service` does with
`WAN_VRF`), whose WAN interface is `eth-w1` in `vrf-wan1`; adapt the interface names and
the port. **Match the WAN interface (`iifname "eth-w1"`) in the `prerouting` hook.** A
packet for a socket in a VRF goes through `prerouting` twice, once with the WAN interface
and once with the VRF device (`vrf-wan1`), then through `input` with the VRF device only:
a rule in `prerouting` without `iifname` would count every packet twice (and halve a rate
limit). Matching the WAN interface in `prerouting` (priority `raw`, before connection
tracking) sees each packet once, as early as possible.

### 1. Allowlist of the sites' addresses

When every site that this hub talks to has a fixed public address, accept only those on
the hub's port: everything else is dropped by the kernel.

```
# /etc/nftables.d/interguard-allowlist.nft (include it from /etc/nftables.conf)
table inet interguard_allowlist {
	set wan1_sites_v4 {
		type ipv4_addr
		flags interval
		elements = { 203.0.113.10, 198.51.100.20 }
	}
	set wan1_sites_v6 {
		type ipv6_addr
		flags interval
		elements = { 2001:db8:10::/48 }
	}
	chain prerouting {
		type filter hook prerouting priority raw; policy accept;
		iifname "eth-w1" udp dport 51820 ip saddr != @wan1_sites_v4 counter drop
		iifname "eth-w1" udp dport 51820 ip6 saddr != @wan1_sites_v6 counter drop
	}
}
```

- Sites behind NAT or with dynamic addresses cannot be listed: use recipe 2 instead, or put
  only the fixed ones in a separate hub.
- A site whose address changes is cut until its new address is added: `nft add element
  inet interguard_allowlist wan1_sites_v4 '{ 192.0.2.77 }'`.
- One table per hub (WAN): the other WAN's hub has its own interface, port and sites.

### 2. Rate limit on handshake initiations

Without fixed addresses, limit how many handshake initiations each source address may send.
A WireGuard message starts with its type as a 4-byte little-endian number: the first byte
of the UDP payload (`@th,64,8`, the 8 bits after the 64 bits of the UDP header) is 1 for an
initiation and 4 for data. The rule matches the whole type, `@th,64,32 0x01000000` (bytes
`01 00 00 00`), so that data packets pass freely and established tunnels are never slowed.

```
# /etc/nftables.d/interguard-handshake-limit.nft (include it from /etc/nftables.conf)
table inet interguard_handshake_limit {
	set wan1_initiations_v4 {
		type ipv4_addr
		flags dynamic
		timeout 1m
		size 65536
	}
	set wan1_initiations_v6 {
		type ipv6_addr
		flags dynamic
		timeout 1m
		size 65536
	}
	chain prerouting {
		type filter hook prerouting priority raw; policy accept;
		iifname "eth-w1" udp dport 51820 @th,64,32 0x01000000 add @wan1_initiations_v4 { ip saddr limit rate over 5/second burst 10 packets } counter drop
		iifname "eth-w1" udp dport 51820 @th,64,32 0x01000000 add @wan1_initiations_v6 { ip6 saddr limit rate over 5/second burst 10 packets } counter drop
	}
}
```

- What it guarantees: from each source address, at most 10 + 5 per second of sending
  initiations reach the hub, whatever the flood's rate. Measured: 109 per source in 20 s
  (62 sources, 200,000 initiations/s in all, 99.8% dropped), on Linux 7.0 with
  nftables 1.0.9 and 1.1.3, with the machine idle and with every CPU saturated.
- A site sends an initiation every 2 minutes (new session keys), and every 5 seconds while
  it gets no answer: 5 per second, with a burst of 10, leaves room for several sites behind
  one NAT address.
- `nft list chain inet interguard_handshake_limit prerouting` shows what was dropped;
  `nft list set inet interguard_handshake_limit wan1_initiations_v4` the sources seen in the
  last minute.
- The limit is per source address. A flood with spoofed sources spreads over many
  addresses, each under the limit: the hub's own defense (cookies, which a spoofed source
  never receives) handles that case. A flood spoofing one site's address can use up that
  site's allowance, so that its new handshakes are dropped while it lasts; its established
  session keeps working until the keys must be renewed (2 to 3 minutes). Recipe 1 has the
  same weakness. Spoofing needs a network that lets forged source addresses out, which
  most ISPs filter.

Both recipes are tested by the `flood` scenario of the BGP bench, as written here: with the
rate limit, a flood is dropped by the kernel and the hub's counters barely move; with the
allowlist, the flood's sources never reach the hub.

### Spoofed floods and the neighbour queue

**Set this on every hub whose WAN is an Ethernet subnet** (not needed on point-to-point
WANs such as PPPoE):

```
# /etc/sysctl.d/60-interguard-wan.conf
# Short queues for neighbours that do not answer ARP/NDP, on the WAN interfaces
# (eth-w1 here) and on interfaces created later (default).
net.ipv4.neigh.default.unres_qlen_bytes = 4096
net.ipv6.neigh.default.unres_qlen_bytes = 4096
net.ipv4.neigh.eth-w1.unres_qlen_bytes = 4096
net.ipv6.neigh.eth-w1.unres_qlen_bytes = 4096
```

Then `sysctl --system`. Why: under load, the hub answers every initiation with a cookie
reply to its source address. When a flood spoofs source addresses of the hub's own WAN
subnet that nobody uses, each reply waits in the kernel for an ARP (or NDP) answer that
never comes, up to `unres_qlen_bytes` per address (208 KiB by default). Those waiting
packets count against the send buffer of the hub's UDP socket (8 MB): with a few dozen
such addresses it fills up, and the hub cannot send anything, data and keepalives of its
established tunnels included, until the neighbour entries fail. The bench measured it:
with 62 spoofed addresses on the WAN subnet, the two BGP sessions of the flooded hub
dropped 5 times in 15 s, with the hub at 11% CPU. With 4 KiB per address (two or three
packets, enough while a real neighbour answers), the socket stays below 250 KB and
nothing flaps.

This is not specific to InterGuard: any WireGuard implementation that sends cookie replies
from its single socket is exposed the same way. Spoofed sources outside the WAN subnet are
not a problem (their replies go to the gateway, whose address is known), nor are
point-to-point WANs (no ARP). Recipe 1 or 2 also prevents it, by keeping the hub out of
"under load".

### No fail2ban or CrowdSec profile

There is no log line to act on, on purpose: invalid packets are dropped silently (a log
line per packet would let a flood fill the disk), and the counters above give the
numbers. And UDP source addresses can be forged: banning addresses that send invalid
packets would let an attacker get a real site banned by sending packets with its address.
Recipe 2 limits each source without ever banning it, and recipe 1 only trusts addresses
you chose.

### What to alert on

The alert rules of [Metrics](#alert-rules) cover the UDP port:

- `InterGuardInvalidPackets`: a steady rate of invalid `mac1` packets (scans, a flood, a
  site configured with another hub's key);
- `InterGuardHandshakesRateLimited` and `InterGuardUnderLoad`: someone floods the port
  with valid initiations, enough to make the hub defend itself;
- `interguard_hub_unknown_peer_handshakes_total` rising every few seconds: a site with a
  wrong key (see [Troubleshooting](#no-handshake-down-waiting-for-a-handshake)).

With recipe 1 or 2 loaded, the nftables counters show the floods the kernel dropped; the
hub's counters then only show what got through.

## Files and permissions

| Path | Owner, mode | What |
| --- | --- | --- |
| `/etc/interguard/` | root, 700 | configs, keys: `interguard check` warns about a file group or others can read, and about a key file outside this directory |
| `/run/wireguard/HUB.sock` | root, 700 | the UAPI socket: only root can configure or read a hub (`igctl`, `wg`) |
| `/run/wireguard/` | root, 700 when the hub creates it (755 when wg-quick did first) | |
| `/run/interguard/` | root, 700 | no secret: `HUB.lock` (600, the hub's PID) and `HUB.reload` (644, the last reload's result) |

These are the modes with the unit's `UMask=0077`. `tests/hub-netns.sh` checks them, and
that a non-root user cannot connect to the socket.

## Upgrade

Install the new package as in [Install](#install). An upgrade:

- keeps `/etc/interguard` unchanged;
- does **not** restart the hubs, so the tunnels are not cut at an unexpected moment.
  Running hubs keep the old version until you restart them; the package lists them:

  ```
  interguard: these services still run the previous version; restart them when convenient:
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
| `vrf-core is a dummy link, not a VRF` | the overlay VRF name is taken by another kind of link: fix the name, or the network configuration |
| `Invalid VRF name` | the WAN VRF named in `wan1.env` does not exist (yet): create it in the network configuration, which runs before `network-online.target` |

### No handshake (`down (waiting for a handshake)`)

The two sides have not agreed on a session yet. In order:

1. **Keys.** The site's peer key must be the hub's public key (`cat /etc/interguard/wan1.pub`,
   or the first line of `interguard status wan1`). The hub's `PublicKey` must be the site's
   public key (`wg show` on a site running standard WireGuard). A key copied with a missing character is the most
   common cause. If the hub receives initiations from a key it does not know,
   `interguard_hub_unknown_peer_handshakes_total` (`igctl metrics wan1`) goes up every 5
   seconds while the site retries: its key, or the hub's `PublicKey` for it, is wrong.
2. **Who knows whom.** At least one side needs an `Endpoint` that the other can be reached
   at. A site behind NAT must have the hub as its `Endpoint`, with `PersistentKeepalive`.
   With a host name as `Endpoint`, check that it resolved: the journal says
   `INFO: endpoint resolved ... to=...`, or `WARNING: endpoint does not resolve, ...`, and
   `igctl show wan1` shows no `endpoint:` line for that peer until it does. If the journal also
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

### Interface down: `VRF vrf-core missing`

The interface's overlay VRF does not exist: the hub keeps the interface down, without
addresses, and brings it up as soon as the VRF is created
([What the hub restores](#what-the-hub-restores)). Create the VRF in the network
configuration (`ip -d link show type vrf` lists them), or fix the name in `OverlayVRF` or
`VRF`.

### Interface `admin down`

Someone or something ran `ip link set w1-paris down`; the hub leaves it so. Bring it up
with `igctl peer set wan1 --interface paris --up` (or reload). If it keeps going down, or
the journal says `interface keeps changing: restores stopped`, another program manages
InterGuard's interfaces: see
[Keep network managers away](#keep-network-managers-away-from-interguard-interfaces).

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

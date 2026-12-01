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

1. Generate the hub's keys. Give the public key to the sites.

   ```sh
   cd /etc/interguard
   (umask 077; wg genkey > wan1.key)
   wg pubkey < wan1.key > wan1.pub
   cat wan1.pub
   ```

2. Write the config from the example, then replace the `<...>` placeholders. Use the content
   of `wan1.key` for `PrivateKey`, and each site's public key for its `PublicKey`.

   ```sh
   cp hub.conf.example wan1.conf
   chmod 600 wan1.conf
   editor wan1.conf
   ```

   A minimal hub with one site:

   ```ini
   [Hub]
   PrivateKey = <content of wan1.key>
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
   interfaces it would create:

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
systemctl restart interguard@wan1          # after changing wan1.conf or wan1.env
systemctl stop interguard@wan1             # removes its interfaces
systemctl disable interguard@wan1          # no longer at boot
```

Before starting, systemd runs `interguard check`, so a broken config stops the start with
an error in the journal instead of a half-configured hub. A hub that crashes is restarted
after 2 seconds. Stopping a hub removes its interfaces, so the routes through them go away.

A config change needs a restart: the hub reads its file only when it starts. On a
multi-WAN router, restart one hub at a time and wait for its BGP sessions to come back
before the next. The other WAN carries the traffic in the meantime.

## Logs

The hub logs to the systemd journal:

```sh
journalctl -u interguard@wan1              # everything
journalctl -u interguard@wan1 -f           # follow
journalctl -u interguard@wan1 -b           # since the last boot
journalctl -u 'interguard@*' --since -1h   # every hub, last hour
```

By default it logs errors and one `INFO:` line for each interface that goes up or down,
with the reason:

```
INFO: (wan1) 2026/12/01 10:00:00 UDP port 51820 in WAN VRF vrf-wan1
INFO: (wan1) 2026/12/01 10:00:00 w1-paris: carrier down (waiting for a handshake)
INFO: (wan1) 2026/12/01 10:00:02 w1-paris: carrier up (handshake completed)
INFO: (wan1) 2026/12/01 11:30:15 w1-paris: carrier down (nothing received for 1m20s)
```

For details on handshakes and keepalives, add `LOG_LEVEL=verbose` to
`/etc/interguard/wan1.env` and restart the hub. Remove it afterwards: it is talkative.

## Status

```sh
interguard status            # every running hub
interguard status wan1       # one hub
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

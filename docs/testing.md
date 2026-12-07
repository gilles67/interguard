# Testing InterGuard

InterGuard has several levels of tests, from the cheapest to the most complete.

| Level | Command | Needs |
| --- | --- | --- |
| Unit tests | `go test ./...` | Go |
| Race detector | `go test -race ./...` | Go, gcc |
| Kernel integration (TUN, netlink, carrier, restores after outside changes) | `unshare -Urn go test -tags integration ./hub ./tun ./conn` | Go, user namespaces |
| Tunnels in network namespaces (incl. live reload, `igctl peer`, the metrics exporter, interfaces deleted or set down by hand, a VRF deleted or created late) | `tests/hub-netns.sh` | Go, wg, user namespaces, socat or python3 (UAPI socket), curl or python3 (exporter); nft optional (anti-spoofing recipe); the host-name endpoint checks run only as a normal user (they need the script's own mount namespace) |
| BGP bench with FRR | `tests/bgp/run.sh` | Go, wg, FRR, user namespaces |
| Scale (one hub, 200 peers) and soak (10 peers, 72 h) | `tests/scale.sh`, `tests/soak.sh` ([below](#scale-and-soak-tests), `tests/LONGRUN.md`) | Go, make, ip, ping, nft, python3, user namespaces |
| Lint | `make lint` | Go, staticcheck |
| Package install and upgrade | `make package && tests/package/install-deb.sh`, `tests/package/upgrade-deb.sh OLD.deb` | goreleaser, podman or docker |

None of the test scripts needs `sudo` when user namespaces are enabled (the default on Debian): the
scripts re-execute themselves in a user namespace in which they are root, so nothing on the
host changes. As root, they also work and still stay isolated.

## Prerequisites

- **Go** 1.26.3 or newer (the `go` line of `go.mod`). CI and releases use the patch release
  named by its `toolchain` line.
- **wireguard-tools** (`wg`), for the standard WireGuard peers the tests simulate (the
  remote sites): their keys and configuration. The hub side uses `igctl`.
- **gcc**, only for `go test -race` (cgo).
- **FRR** 10 or newer, only for the BGP bench: `bgpd`, `bfdd`, `zebra`, `mgmtd` and
  `vtysh`. From the official repository, on Debian 13 (trixie):

  ```sh
  curl -fsS https://deb.frrouting.org/frr/keys.gpg | sudo tee /usr/share/keyrings/frrouting.gpg >/dev/null
  echo 'deb [signed-by=/usr/share/keyrings/frrouting.gpg] https://deb.frrouting.org/frr trixie frr-stable' \
    | sudo tee /etc/apt/sources.list.d/frr.list
  sudo apt update && sudo apt install frr frr-pythontools
  sudo systemctl disable --now frr   # the bench runs its own daemons
  ```

  On a host that also has the Proxmox repository (which ships its own `frr`), pin the
  official one with `/etc/apt/preferences.d/frr`:
  `Package: frr*`, `Pin: origin deb.frrouting.org`, `Pin-Priority: 1001`.
- The **`upstream` git remote** (`https://git.zx2c4.com/wireguard-go`): the namespace tests
  build a standard wireguard-go from `upstream/master` for the remote peers.

## The BGP bench

### Topology

```
  site1 (AS 65001)             wan ("Internet")             site2 (AS 65002)
  wireguard-go wg1   eth0 --- bridge br0 100.64.0.0/24 --- eth0   wireguard-go wg2
  10.255.0.1/31                        |                          10.255.0.3/31
  lo0 192.168.1.1/24                 eth0 100.64.0.1              lo0 192.168.2.1/24
                                       |
                                hub (AS 65000)
                InterGuard hub, prefix "ig-": ig-site1 10.255.0.0/31
                                              ig-site2 10.255.0.2/31
```

- Four network namespaces: `wan`, `hub`, `site1`, `site2`. `wan` only holds a bridge that
  stands for the Internet; the WireGuard UDP traffic crosses it.
- The hub runs InterGuard with one interface per site. Both sides send keepalives every
  second; the hub uses `DeadTimeout = 3`.
- The sites run a standard wireguard-go (from `upstream/master`) with
  `AllowedIPs = 0.0.0.0/0`, as any remote peer of a hub would.
- FRR runs in `hub`, `site1` and `site2`: eBGP over the tunnel addresses, BFD with 300 ms
  intervals (multiplier 3, so about 0.9 s to detect a failure), and simple route-maps: each
  site announces its loopback, the hub accepts from each site that site's loopback only and
  sends both loopbacks to both sites. The configs are in
  [`tests/bgp/frr/`](../tests/bgp/frr/), one integrated `frr.conf` per router.
- Scenario `vrf`: on the hub, `ig-site1` and `ig-site2` are enslaved to VRF `vrf-core` by
  InterGuard (`VRF = vrf-core` in the hub config), and BGP runs in that VRF
  (`frr/hub-vrf/frr.conf`). The sites are unchanged.
- Scenario `multiwan`: the setup of [`examples/multi-wan/`](../examples/multi-wan/) and
  [multi-wan.md](multi-wan.md), built by `setup-multiwan.sh`. Two WAN namespaces (`wan1`,
  `wan2`, bridges 100.64.1.0/24 and 100.64.2.0/24); a `hub` with `vrf-wan1`, `vrf-wan2` and
  `vrf-core`, running hubs `wan1` and `wan2` on the same port, one per WAN VRF; sites `paris`
  and `lyon` with one standard wireguard-go per hub. FRR loads
  `examples/multi-wan/frr-*.conf` as they are, so the examples stay tested. The hub's
  default VRF has no route to the WANs: tunnels only come up if each hub's socket is bound to
  its WAN VRF.

  As real root, the hubs start with `ip vrf exec`. Without it (user namespace), `ip vrf
  exec` cannot work: its cgroup BPF program needs real root. The bench then uses its own
  build of interguard (build tag `interguard_bench`, `conn/bindtodevice_bench.go`), which
  binds the sockets with `SO_BINDTODEVICE` when `INTERGUARD_BENCH_BIND_DEVICE` is set: the
  same effect on the socket. Run `sudo tests/bgp/run.sh --scenario multiwan` to test
  `ip vrf exec` itself.
- Scenarios `mesh` and `mesh-unnumbered`: [`examples/mesh/`](../examples/mesh/) as it is,
  built by `setup-mesh.sh`: three InterGuard routers, two WANs each, 12 tunnels, 24 BGP
  sessions with BFD.

  ```
                          internet (routes between the two ISPs)
            br-w1 192.0.2.254/24 (ISP A)       br-w2 198.51.100.254/24 (ISP B)
             /          |          \             /          |          \
        eth-w1       eth-w1      eth-w1      eth-w2      eth-w2      eth-w2
      paris .1      lyon .2    nantes .3    paris .1    lyon .2    nantes .3
        |              |           |
     eth-lan        eth-lan     eth-lan        (in vrf-core, 192.168.N.1/24)
        |              |           |
    lan-paris       lan-lyon    lan-nantes     (a host at 192.168.N.10)
  ```

  Each router namespace gets the VRFs of `common/networkd/*.netdev`, the addresses and
  gateways of `common/networkd/20-eth-*.network` (paris's values, the others from the
  comments), the sysctls of `common/sysctl.d/`, two hubs from `ROUTER/wan1.conf` and
  `wan2.conf` with their keys, and FRR with `ROUTER/frr.conf`. The only changes, scripted:
  hubs renamed `paris-wan1` and so on (config, key file and `PrivateKeyFile` line), since
  the six hubs share one socket and lock directory, and the uplinks are veths. The example's
  WAN addresses are documentation ranges, used as they are. `mesh-unnumbered` loads
  `ROUTER/wan1-unnumbered.conf`, `wan2-unnumbered.conf` (no tunnel addresses) and
  `frr-unnumbered.conf` instead (BGP over IPv6 link-local).

### Running it

```sh
tests/bgp/run.sh                     # every scenario, about 2 minutes (mesh: 30 s each)
tests/bgp/run.sh --scenario vrf      # one scenario: default, vrf, multiwan, mesh, mesh-unnumbered, flood or all
tests/bgp/run.sh --shell             # build the bench and open a shell in it
```

The first run builds `interguard` and `igctl` from the working tree and wireguard-go from
`upstream/master` into `$TMPDIR/interguard-bgp-bin` (`/tmp` by default). Set `INTERGUARD`,
`IGCTL` and `WIREGUARD_GO` to use other binaries. The hubs' keys come from `igctl`, the
sites' from `wg`.

`--shell` is the way to explore by hand. Inside, for example:

```sh
ip netns exec hub vtysh -N hub                       # FRR CLI of the hub
ip netns exec site1 vtysh -N site1 -c 'show bgp summary'
$INTERGUARD status hub                               # InterGuard per-peer state
$IGCTL show hub                                      # the same, in detail
ip -n hub link show ig-site1                         # NO-CARRIER or LOWER_UP
ip netns exec site1 ping -I 192.168.1.1 192.168.2.1
kill $(cat /run/igbench/site1-wireguard-go.pid)      # cut site1
```

Type `exit` to tear the bench down.

### What run.sh checks

For each scenario:

- **a.** Both BGP sessions reach `Established`, BFD is up with both sites, and both hub
  interfaces have carrier.
- **b.** site1 learned `192.168.2.0/24` through the hub (`via 10.255.0.0 dev wg1`), site2
  learned `192.168.1.0/24`, and site1 pings site2's loopback from its own.
- **c.** site1's wireguard-go is killed. The script measures, from the kill, when each of
  these happens, and compares it with the expected delay:

  | Event | Expected | Why |
  | --- | --- | --- |
  | BFD with site1 down | <= 2.5 s | 3 missed packets of 300 ms, plus margin |
  | BGP with site1 down | <= 3 s | bgpd drops the session as soon as BFD reports it down |
  | site1's route gone from the hub and site2 | <= 3.5 s | withdrawn with the session |
  | `ig-site1` loses carrier | <= DeadTimeout + 2.5 s | 3 s without packets, plus up to 1 s between InterGuard checks and up to 1 s for the kernel to publish it |

  It also checks that the session with site2 and the carrier of `ig-site2` are not
  affected.
- **d.** site1's wireguard-go is restarted: carrier (<= 5 s), BFD, BGP, routes (<= 60 s)
  and the ping come back.
- **e.** The hub's file is changed for site1 only (`MTU = 1400`) and the hub reloaded with
  `interguard reload hub`: the new MTU is set, and neither BGP session flaps (FRR's counts
  of established and dropped sessions do not change, and both have been up for longer than
  the time since the reload).
- **f.** `ig-site1` is deleted on the hub (`ip link del`): the hub creates it again (new
  interface index, MTU 1400, in `vrf-core` for the `vrf` scenario), its carrier (<= 5 s)
  and BGP session (<= 60 s) come back, the restore is logged, and the session with site2
  does not flap.

For `multiwan`, run.sh checks:

- **0.** Each hub listens on 51820 in its WAN VRF (`ss` shows `%vrf-wan1`, `%vrf-wan2`),
  `interguard status` shows both WAN VRFs, and the hub's default VRF has no route to the WANs.
- **a.** The 4 sessions (2 sites x 2 WANs) are `Established` with BFD and carrier up, WAN 1
  is preferred in both directions (paris -> lyon over `paris-w1`, AS-path prepend; hub ->
  lyon over `w1-lyon`, local-preference), and paris pings lyon.
- **b.** WAN 1 fails upstream (its bridge goes down, the hub's link stays up): BFD and BGP
  down on both WAN 1 sessions (<= 2.5 s, <= 3 s), traffic on WAN 2 in both directions
  (<= 3.5 s), `w1-` interfaces without carrier (<= DeadTimeout + 2.5 s), WAN 2 untouched,
  ping over WAN 2.
- **c.** WAN 1 returns: carrier (<= 5 s), BFD, BGP and the preferred WAN 1 path come back.
- **d.** The exporter in a management VRF: the hub namespace gets `vrf-mgmt` with
  `mgmt0` 10.99.0.1, and run.sh starts the command of `interguard-exporter.service`
  (its `ExecStart`, read from the unit) with `MGMT_VRF=vrf-mgmt`, `LISTEN=10.99.0.1:10064`
  and `HUBS="wan1 wan2"`. It checks that the exporter answers from `vrf-mgmt`, that
  `interguard_hub_up` is 1 for both hubs, that its socket is bound to `vrf-mgmt`, that it
  cannot be reached from `vrf-wan1`, `vrf-wan2` or the default VRF, and that `igctl` runs
  without any capability. As real root, it also checks the `wan_vrf` label of
  `interguard_hub_info` and starts the exporter with `ip vrf exec`; otherwise the bench
  build of `igctl` binds its socket instead (`cmd/igctl/bindtodevice_bench.go`).

For `mesh` and `mesh-unnumbered`, run.sh checks, with the measured time of each event:

- **1.** All 24 sessions `Established` (8 per router, <= 90 s), BFD up on all of them,
  every pair of routers on its wan1-wan1 tunnel in both directions (`ip route get` of the
  other LAN in `vrf-core` gives `w1-ROUTER-w1`), and every LAN host pings every other.
  `mesh-unnumbered` also checks that the sessions are on interfaces and the routes go
  through IPv6 link-local next hops.
- **2.** WAN 1 of `paris` goes down (its port on the ISP A bridge, so both directions):
  paris's 4 sessions over WAN 1 down (<= 3 s), paris <-> lyon and paris <-> nantes on
  their wan2-wan2 tunnels (<= 3.5 s), lyon <-> nantes still on wan1-wan1 without any flap,
  pings over WAN 2.
- **3.** WAN 1 comes back: every pair back on wan1-wan1, 24 sessions again.
- **4.** The four paris-lyon tunnels go down (`prohibit` routes to lyon's WAN addresses in
  paris's WAN VRFs, so the WANs and the other pairs stay up): the 8 paris-lyon sessions
  down (<= 3 s), paris -> lyon and lyon -> paris through nantes (`w1-nantes-w1`,
  <= 3.5 s), pings both ways, no flap on the paris-nantes and lyon-nantes sessions; then
  the tunnels come back and so does the direct path.
- **5.** `paris-wan1` is reloaded with one peer changed (MTU 1400 on `lyon-w1`): the reload
  says `1 changed; 3 peers untouched`, the MTU is set, and none of the 24 sessions flapped
  (FRR's counts of established and dropped sessions are unchanged).

For `flood` (the `multiwan` setup, about 3.5 minutes), an `attacker` namespace on WAN 1
with 62 addresses (100.64.1.129 to .190) floods hub `wan1` with `tests/flood` (a test-only
program, build tag `interguard_bench`). Hub `wan1` is pinned to 2 CPUs with `taskset`, like
a small router (on 16 CPUs, its handshake workers keep up with any rate the flood sends,
and it never goes under load); the flood runs on the other CPUs. For each step, run.sh
prints the flood's result, the hub's CPU (100% = one CPU) and how its counters moved, and
checks that no carrier changed and no BGP or BFD session flapped on the 4 tunnels:

- **a.** `invalid-mac1`, 200,000 initiations/s for 60 s: every message that reached the
  hub is counted as invalid `mac1` (what the kernel dropped because the socket's receive
  buffer was full, `RcvbufErrors` of `/proc/net/snmp`, is printed and left out).
- **b.** `valid-mac1` for 60 s, from sources that answer the cookie replies, at a
  **calibrated rate**. The hub is "under load" (wireguard-go's rule) only while its
  handshake queue holds at least 128 initiations, and for 1 s after; only then does it
  ask for cookies and apply its per-source rate limiter (20/s, burst 5). Whether a given
  rate keeps it there depends on how fast the machine's 2 CPUs are, so run.sh first sends
  10 s probes, doubling the rate from 20,000/s, until the hub is under load for at least
  9 s of a probe. Then: under load >= 50 s of 60, cookie replies sent, and the rate limiter
  refuses >= 80% of what the hub received **while under load** (received = sent - kernel
  drops, times the share of the time under load; at most 62 sources x 20/s may pass); paris
  still pings lyon. If the flood tool cannot send fast enough to load the hub, the step
  fails and says the machine is too fast for the tool.
- **c.** `valid-mac1` from spoofed addresses of the WAN subnet (raw socket), 20 s at the
  calibrated rate, with the neighbour queue setting of `operations.md` applied (its sysctl
  file, from the doc): the hub went under load, cookie replies sent, nothing rate limited
  (spoofed sources never get the cookies), no flap.
- **d.** Recipe 2 of `operations.md` (rate limit on initiations), loaded from the doc:
  the kernel drops >= 95% of a 200,000/s flood (nft counters, against what the tool sent),
  and no source gets more through than the recipe guarantees: burst + rate x the flood's
  real duration (10 + 5/s x T, T measured by the tool, plus 1 s for what the kernel still
  had queued), checked per source (a bench-only set after the recipe's rule counts what
  each source got through; min, median and max are printed) and for the hub's total.
  The flood tool stops at its deadline even when the machine starves it: it used to
  catch up in one long burst, which made a 20 s flood last up to ~50 s on a busy runner.
- **e.** Recipe 1 (allowlist of the sites), loaded from the doc with the bench's site
  addresses: the kernel drops the whole flood, the hub sees nothing of it, the sites still
  get through.

Typical results on a 16-CPU machine: calibrated at 20,000/s; (a) hub at 82% of one CPU,
(b) 35%, under load 58 s of 60, 94% of what it received under load rate limited, (c) 30%,
(d) and (e) 0%.

A mesh failure usually shows in the paths: `ip -n paris route get 192.168.2.10 vrf
vrf-core` says which tunnel carries paris -> lyon, and `ip netns exec paris vtysh -N paris
-c 'show bgp vrf vrf-core summary'` which sessions are up. In `--shell`, the routers are
`paris`, `lyon`, `nantes`, their LAN hosts `lan-paris`... and the ISPs `internet`.

### Reading the results

Each check prints `[OK]` or `[ÉCHEC]` (failure), with the measured time when there is one:

```
=== Scenario default: peer interfaces and BGP in the hub's default VRF
c. site1 down (wireguard-go killed)
  [OK]     BFD with site1 down after 0.8 s (expected <= 2.5 s)
  [OK]     BGP with site1 down after 0.7 s (expected <= 3 s)
  [OK]     192.168.1.0/24 gone from the hub after 0.8 s (expected <= 3.5 s)
  [OK]     192.168.1.0/24 gone from site2 after 0.9 s (expected <= 3.5 s)
  [OK]     ig-site1 lost carrier (DeadTimeout 3 s) after 3.8 s (expected <= 5.5 s)
...
89 OK, 0 ÉCHEC. Logs: /tmp/interguard-bgp-logs
```

The exit code is 0 only if every check passed.

Things to know when reading the times:

- **BFD is faster than carrier.** BFD notices a dead peer in under a second; InterGuard's
  carrier follows `DeadTimeout` (3 s here, 80 s by default with a 25 s keepalive). Both are
  useful: BFD is the fast path for BGP; carrier also withdraws the connected route of the
  tunnel and protects routing protocols that run without BFD.
- Times are measured by polling each condition in turn, so they are precise to about
  0.1-0.2 s. BGP may thus appear a few hundredths of a second "before" BFD, although bgpd
  reacts to BFD.
- On restart, BGP is often `Established` before BFD is up: bgpd does not wait for BFD, and
  a new BFD session starts with slow 1 s intervals.

### Logs

`teardown.sh` copies every log to `$IG_BENCH_LOGS` (default
`$TMPDIR/interguard-bgp-logs`, i.e. `/tmp/interguard-bgp-logs`), one directory per
scenario:

- `hub-interguard.log`: InterGuard, with an `INFO: carrier up|down ... reason=...` line
  for every carrier change (`hub-wanN-interguard.log` for `multiwan`,
  `ROUTER-wanN-interguard.log` for the mesh, `hub-exporter.log` for the exporter);
- `ip-state.txt`: links, addresses, routes and rules of every namespace at teardown;
- `site1-wireguard-go.log`, `site2-wireguard-go.log`;
- `NS-DAEMON.log` for each FRR daemon (`hub-bgpd.log`, `site1-bfdd.log`...), and
  `NS-frr-start.log` for startup and config loading;
- `check.log`: `interguard check` of the bench's hub configs. It warns that the key files
  are outside `/etc/interguard/`: expected, the bench keeps its configs and keys in its
  private `/run/igbench`, and cannot put them in `/etc/interguard` without real root.

No private key is kept: the keys live in `/run/igbench`, which disappears with the bench,
and `teardown.sh` checks that none of them (base64 or hex) is in the logs it keeps; if one
is, the run fails. Under `sudo`, `run.sh` gives the logs to the user who ran it
(`SUDO_UID`), so they can be read and uploaded as CI artifacts. `tests/hub-netns.sh` with
`IG_TEST_LOGS` does the same check on its kept files, and blanks the `private_key` and
`preshared_key` lines of the `get=1` replies it keeps.

### How the bench isolates itself

[`tests/bgp/env.sh`](../tests/bgp/env.sh) runs the bench in private namespaces:

- **mount**: tmpfs over `/run` (network namespaces, UAPI and FRR sockets), `/etc/frr`,
  `/var/lib/frr` and `/var/tmp/frr`, so the host's FRR files are never touched;
- **PID**: when the bench ends, normally or not, the kernel kills every process started in
  it, daemons included;
- **user** (when not root): we are root inside, without sudo.

FRR daemons run as root inside the bench (`-u root -g root`) with pathspace `-N NS`
(sockets in `/run/frr/NS`, config in `/etc/frr/NS/frr.conf`, loaded with `vtysh -N NS -b`).
FRR refuses to start unless root belongs to the `frrvty` group, so `env.sh` bind-mounts, for
the bench only, a copy of `/etc/group` in which it does.

The scripts can also be run step by step, inside the bench environment:

```sh
tests/bgp/env.sh bash          # a shell in a fresh environment
tests/bgp/setup.sh [--vrf]     # in that shell
...
tests/bgp/teardown.sh
```

### Troubleshooting (bench)

- `FRR bgpd not found in /usr/lib/frr`: install FRR (see prerequisites), or set `FRR_LIB`.
- `unshare: unshare failed: Operation not permitted`: user namespaces are disabled; run as
  root, or enable them (`sysctl kernel.unprivileged_userns_clone=1` on older Debian).
- A check fails: look at the logs listed above, or rerun with `--shell` and inspect with
  `vtysh` and `interguard status`.

## Scale and soak tests

Two scripts that run long or need resources, for a machine of your own; short versions
run in CI (`tests.yml`: the scale test with 50 peers on every push, the soak test for 15
minutes every night). How to run them for days, follow them and send the results back:
[`tests/LONGRUN.md`](../tests/LONGRUN.md).

Both run the hub in a namespace `hub` and its peers in a namespace `sites`, one veth
between them, everything in the script's own mount namespace (nothing is left behind,
even if it is killed). The peers are `tests/scalepeers`: wireguard-go devices (the device
package, upstream behaviour: one interface, AllowedIPs) run by one process, each with its
own key, UDP port and an in-memory TUN, and answering pings. 200 wireguard-go processes
would need 200 TUNs and routes on the sites' side, whose cost would mix with the hub's;
one process keeps the peers cheap, so what is measured is the hub.

Each run writes `longrun-results/<script>-<UTC date-time>/` (or `--out DIR`) and packs it
as `DIR.tar.gz`: `summary.txt` gives the verdict (PASS, FAIL, or INCOMPLETE if stopped by
SIGINT or SIGTERM, with what was measured so far) per criterion, with the measured value
and the threshold, then the machine (`uname -a`, OS, CPU, memory, Go, `interguard
version`), the command and the times. `--check-only` checks the machine (root or user
namespaces, tools, kernel modules, free memory) and exits.

The hub reports its own resource use through `get=1` (`igctl metrics`:
`interguard_process_goroutines`, `_heap_bytes`, `_open_fds`, `_resident_memory_bytes`);
the scripts read RSS from `/proc/PID/status`. The Go heap in use counts the packet
buffers each peer interface reserves (a batch of 128 buffers of 64 KiB, about 8 MiB per
peer), far above the RSS: they become resident only as they are used (see the soak
results below).

### Scale test

`tests/scale.sh [--peers 200]`, about 1 minute with 200 peers (half of it the build):

1. start: time until the N interfaces exist, and until their N carriers are up;
2. at rest, 10 s later: RSS, Go heap, goroutines and open fds, total and per peer;
3. ping through one peer (20 pings), all peers idle, then with every peer sending 10 echo
   requests/s to the next one through the hub;
4. reload with one peer changed (its MTU), then with 10% of the peers changed;
5. stop: time until every interface is gone.

It fails if a step takes longer than its limit (30 s + N/5 for the interfaces, 60 s + N/5
for the carriers, 20 s + N/10 for a reload or the stop: they catch hangs, not slowness),
a carrier goes down during the reloads, a ping gets no answer, or the hub logs an error.

### Soak test

`tests/soak.sh [--duration 72h]`: a hub with 10 peers, traffic between them through the hub
all the time (10 echo requests/s per peer), and on a schedule: rekeys every 2 minutes (on
their own), a reload every 3 minutes alternating two configs (the MTU of two peers), a
peer flapping every 4 minutes (its packets dropped by nftables for its dead timeout + 5 s),
a temporary peer added with `igctl peer add` every 5 minutes and removed 30 s later, and a
peer interface deleted by hand every 7 minutes (the hub restores it). It takes the
duration plus about 5 minutes: build, 150 s of warm-up before the first sample (sessions
up, traffic flowing), and 60 s without disturbance at the end. `--events` runs only some
of the disturbances (`reload,flap,peer,delete`, or `none`).

Every minute, a row of `soak.csv`: UTC time, seconds, RSS (KiB), Go heap in use (bytes),
goroutines, open fds, carrier changes, handshakes (changes of each peer's last handshake
time), unexpected error lines in the hub's log. `progress.txt` repeats the latest row.

Pass criteria, after the 60 s without disturbance:

| Criterion | Threshold |
| --- | --- |
| no unexpected error line in the hub's log | 0 (the TUN read and write errors of an interface deleted by hand are expected) |
| goroutines back to their level at the first sample | at most 5% + 10 above |
| open fds back to their level at the first sample | at most 5 above |
| no upward trend of RSS | median of the last tenth of the samples at most 20% + 4 MiB above the median of the first tenth (3 samples at least each) |
| no upward trend of the Go heap | the same |
| traffic still flows | bytes received in the last 5 s |

### Results

Measured on a 12th Gen Intel Core i5-12600H, 16 CPUs, 31 GiB, Debian 13,
kernel 7.0.14-31-pve, Go 1.27.4, as a normal user (user namespaces), InterGuard
v0.2.1-35 (prompt 09's tree).

Scale test:

| Peers | Interfaces | Carriers up | RSS at rest | Go heap in use | Goroutines | Open fds | Ping idle | Ping, traffic on all | Reload 1 peer | Reload 10% | Stop | Verdict |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| 50 | 0.11 s | 0.11 s | 37.2 MiB (763 KiB/peer) | 526 MiB | 442 (8.8/peer) | 220 (4.4/peer) | 0.331 ms | 0.319 ms (500 req/s) | 0.06 s | 0.05 s | 0.53 s | PASS |
| 200 | 0.32 s | 0.43 s | 218.6 MiB (1119 KiB/peer) | 2149 MiB | 1492 (7.5/peer) | 820 (4.1/peer) | 0.286 ms | 0.274 ms (2000 req/s) | 0.06 s | 0.05 s | 2.22 s | PASS |

The peers' process used 45.5 MiB (50 peers) and 152.8 MiB (200 peers).

Soak test (RSS and heap: median of the first and of the last tenth of the samples):

| Run | Disturbances | Goroutines | Open fds | RSS | Go heap | Errors | Verdict |
| --- | --- | --- | --- | --- | --- | --- | --- |
| 15 min (as in CI) | all (5 reloads, 4 flaps, 2 deletes, 3 temporary peers); 17 samples, 90 handshakes, 22 carrier changes | 162 → 162 | 58 → 58 | 19.7 → 37.0 MiB (limit 27.6) | 122.1 → 129.8 MiB | 0 | FAIL (RSS) |
| 45 min | all (15 reloads, 11 flaps, 6 deletes, 9 temporary peers; with `GODEBUG=scavtrace=1`) | 162 → 162 | 58 → 58 | 20.2 → 45.8 MiB (limit 28.3) | 122.6 → 130.4 MiB | 0 | FAIL (RSS) |
| 45 min | none (traffic only) | 162 → 162 | 58 → 58 | 20.2 → 24.9 MiB (limit 28.2) | 122.4 → 122.8 MiB | 0 | PASS |
| 45 min | reloads and flaps only (15, 11) | 162 → 162 | 58 → 58 | 20.2 → 25.5 MiB (limit 28.3) | 122.6 → 122.4 MiB | 0 | PASS |
| 45 min | interfaces deleted and temporary peers only (6, 9) | 162 → 162 | 58 → 58 | 20.3 → 44.0 MiB (limit 28.4) | 122.4 → 130.6 MiB | 0 | FAIL (RSS) |
| 72 h | all | | | | | | (maintainer's run) |

What the soak shows: goroutines, file descriptors and the Go heap come back to their
level, but **RSS grows each time a peer interface is created again** (deleted by hand and
restored, or a peer added): 15 new interfaces in 45 min added about 25 MiB, and in a run
that created one every 12 s, RSS went from 19 to 53 MiB in the first 60 and from 53 to
62 MiB in the next 90 (heap in use 135 to 148 MiB all along): the growth slows down as it
nears the heap in use. Each new
interface's reader takes a batch of 128 packet buffers of 64 KiB; buffers allocated in
memory the Go runtime reuses are zeroed, which makes all their pages resident, where fresh
ones only had the pages that packets touched. The heap in use does not grow (no buffer is
lost) and creating and closing 600 TUNs alone (a one-off measurement in a test program)
leaves RSS flat: RSS tends towards the heap
in use, about 8 MiB per peer, and nothing is leaked beyond it; but a hub whose interfaces
are recreated often ends up with that resident. The criterion stays as it is: this growth
is real, and the soak test reports it.

## Lint

`make lint` checks that every file is formatted with `gofmt`, then runs `go vet` and
[staticcheck](https://staticcheck.dev), with and without the `integration` build tag. Install
staticcheck with `go install honnef.co/go/tools/cmd/staticcheck@latest` (it lands in
`~/go/bin`, which must be in `PATH`).

A few staticcheck checks are turned off in `device/` and `conn/` only
(`device/staticcheck.conf`, `conn/staticcheck.conf`): they report code inherited from
wireguard-go that we keep as upstream has it. Our own packages get every check.

`make lint` also refuses a `#nosec` comment (gosec, below) without rule IDs and a reason:
`// #nosec G304 -- the config file, chosen by the administrator`.

## Security checks

All run without root, in GitHub Actions and locally. Install the pinned tools with
`make security-tools` (versions in the `Makefile`; they land in `~/go/bin`).

| Check | Command | In CI | Fails on |
| --- | --- | --- | --- |
| [govulncheck](https://go.dev/doc/security/vuln/): known vulnerabilities of the Go release and the modules | `make vulncheck` | `ci.yml` (every push and pull request), `security.yml` (every night) | a vulnerability in code that is actually called |
| [gosec](https://github.com/securego/gosec) | `make gosec` (`tests/security/gosec.sh`) | `ci.yml` | any finding in InterGuard's packages; findings in the code inherited from wireguard-go are reported only |
| Fuzzing (`go test -fuzz`) | `make fuzz` (30 s per target; `FUZZTIME=10m` for longer) | `ci.yml`: 30 s per target; `security.yml`: 30 min per target, the corpus kept from night to night | a panic or a broken property |
| [CodeQL](https://codeql.github.com/), `security-extended` queries | (GitHub only) | `codeql.yml`: push to `main`, pull requests, every Monday | new alerts are shown on the pull request |
| Dependabot | (GitHub only) | `.github/dependabot.yml`: Go modules and actions, weekly | its pull requests go through `ci.yml` |

**Reading the results.**

- govulncheck prints each vulnerability with its ID (`GO-2026-1234`), the module and
  version that fixes it, and the call path from our code. Fix it by upgrading
  (`go get module@fixed-version`, or a newer Go in `go.mod`'s `toolchain` line for the
  standard library). Vulnerabilities in code we do not call are listed without failing.
- gosec, blocking part: `[file:line] - G304 (CWE-22): ...`. Fix the code. If the finding
  is not a problem, add `// #nosec G304 -- why` on that line. The report on the inherited
  packages is `dist/gosec-inherited.sarif` locally, the `gosec-inherited-sarif` artifact of
  the CI run, and in the repository's
  Security tab (category `gosec-inherited`); only findings in InterGuard's own files there
  (such as `device/peer_tun.go`) fail. A new package must be added to `OWN` or `INHERITED`
  in `tests/security/gosec.sh`.
- CodeQL and gosec alerts: Security tab > Code scanning. The repository is public, so code
  scanning costs nothing. CodeQL runs as an "advanced setup" (`codeql.yml`): do not enable
  its "default setup" in the settings, which would disable the workflow.
- Fuzzing: a failure prints the input and saves it as
  `PACKAGE/testdata/fuzz/FuzzName/HASH`. CI keeps these files as the `fuzz-failures`
  artifact. Copy the file into the package's `testdata/fuzz/FuzzName/` (give it a name
  that says what it is), fix the code, and commit both: `go test` then runs it every time.
- The nightly `security.yml` emails its failures to whoever last changed its `cron` line
  (GitHub's rule for scheduled workflows), if their notification settings send failed
  Actions runs. In a public repository, GitHub disables scheduled workflows after 60 days
  without activity; re-enable them in the Actions tab.

### Security regression tests

Tests that pin security properties, so that a later change cannot break them silently.
Unit tests are named `TestSecurity...` (`go test -run TestSecurity ./...`); the root tests
are the `security:` and `nftables:` checks of `tests/hub-netns.sh`.

| Property | Test |
| --- | --- |
| A key that is not a peer, sending valid handshake initiations, gets no session, makes no interface appear, and is counted (`unknown_peer_handshakes`) | `TestSecurityUnknownPeer` (`device`) |
| A removed peer: its interface is gone, its old session's packets go nowhere, a new handshake from it fails | `TestSecurityRemovedPeer` (`device`) |
| With three peers, a packet received from one only comes out of its own interface, whatever its inner addresses (another peer's, broadcast, multicast, link-local) | `TestSecurityIsolationReceive` (`device`) |
| Nothing read from one peer's interface is sent to another peer | `TestSecurityIsolationSend` (`device`) |
| `interguard check` warns about a config or key file readable by group or others, and a key file outside `/etc/interguard/` | `TestSecurityCheckWarnings` (root package) |
| No key material in errors and logs for invalid UAPI input | `TestSecurityNoKeysInUAPIErrors` (`device`) |
| No key material in `igctl show`, `--json`, the metrics, `igctl peer` errors | `TestSecurityNoKeysInOutputs` (`cmd/igctl`) |
| No key material in `interguard status` and `--json` | `TestSecurityStatusNoKeys` (root package) |
| No key material in the hub's logs (start, reload, restore, invalid UAPI input, stop; every level) | `TestSecurityLogsHoldNoKeys` (`hub`, integration tag) |
| The UAPI socket is root's, mode 700; `/run/wireguard` and `/run/interguard` 755, the lock and reload files 644 (no secret in them); a non-root user cannot connect to the socket | `tests/hub-netns.sh`, `security:` (the non-root check needs root or `/etc/subuid` entries) |
| The nftables anti-spoofing recipe of `operations.md`, loaded from the doc as written: sources outside the sets are dropped (IPv4 and IPv6), sources in them pass | `tests/hub-netns.sh`, `nftables:` |

Fuzzing (below) covers the parsers of untrusted or hand-written input.

### Fuzzing

| Target | Package | Checks |
| --- | --- | --- |
| `FuzzParse` | `config` | the config file parser never panics, ends quickly, gives the same result twice, and what it accepts is valid (names, MTU, unique keys...); there is no config writer to round-trip through |
| `FuzzParseKey` | `config` | base64 keys (config file, `igctl`): exactly the canonical 44-character encoding of 32 bytes is accepted, and printed back the same |
| `FuzzIpcSet` | `device` | UAPI `set=1`, InterGuard keys included, on a device with the fake interface manager: never panics, and `get=1` still prints the whole state |
| `FuzzPubkey` | `cmd/igctl` | `igctl pubkey` accepts exactly one key (spaces around it allowed), prints a valid public key, never echoes its input |

Run one target:

```sh
go test -run '^$' -fuzz '^FuzzParse$' -fuzztime 5m ./config
```

Without `-fuzz`, `go test` runs each target on its seeds (`f.Add` in the test) and on the
files in `testdata/fuzz/FuzzName/`, so they are regression tests too. The inputs the fuzzer
found interesting are kept in `$(go env GOCACHE)/fuzz`.

To add a target: write `func FuzzName(f *testing.F)` in a `_test.go` file of the package,
seed it with `f.Add` from the inputs of the existing tests, check properties (not only "no
panic") in `f.Fuzz`, keep it away from the network and from files outside a temporary
directory, and add `./package:FuzzName` to `FUZZ_TARGETS` in the `Makefile` (CI runs that
list).

## Package install test

`tests/package/install-deb.sh` installs the `.deb` built by `make package` in a Debian 13
container that runs systemd (podman, rootless is fine, or docker), and checks what an
administrator sees:

- `iproute2` comes with the package, `wireguard-tools` is not needed, `interguard version`
  and `igctl version` work, both binaries are static;
- `systemctl cat interguard@` and `systemd-analyze verify` on the unit;
- the AppArmor profile: installed as a conffile, its local include created, and it
  compiles. Where the container may load AppArmor policy (rootful and privileged, as in
  CI), it is loaded in complain mode, switched to enforce mode while two hubs run under
  their units (with `ip vrf exec`), with no denial in the host's kernel log, and unloaded
  by `apt remove`; elsewhere the install works without loading it;
- `systemd-analyze security` on `interguard@wan1.service` and
  `interguard-exporter.service`: the tables are printed, and the exposure scores must not
  exceed those in `tests/package/exposure-max` (lower them there when the units get
  stricter);
- the hardened units at work: two hubs under their units, each with its interface in its
  own overlay VRF, complete a handshake and carry pings (small and 1400 bytes); a live
  reload, an interface deleted and restored, the exporter reading both, and no system call
  refused (seccomp) in the journal. With `IG_PKG_PRIVILEGED=1` (rootful podman, as in CI),
  a hub with `WAN_VRF` also starts through `ip vrf exec` under the unit; rootless, that
  check is skipped (no cgroup BPF program in a user namespace);
- `/etc/interguard` is mode 700 with the examples as conffiles, and nothing started;
- a hub made from the packaged example, with keys from `igctl genkey`, starts with
  `systemctl enable --now`, creates its interface, answers `interguard status` and
  `igctl show`, logs to the journal, and removes its interface on stop (without a WAN VRF:
  `ip vrf exec` cannot run in a container);
- `interguard-exporter.service` is not enabled by the install, passes `systemd-analyze
  verify`, serves the hub's metrics once started, and runs `igctl` without any
  capability; `igctl metrics` works;
- reinstalling leaves the hub running and prints the restart command; `apt remove` stops
  the hub and the exporter and keeps the config; `apt purge` removes their enable links.

`IMAGE=debian:bookworm-slim tests/package/install-deb.sh` tries another release.

`tests/package/upgrade-deb.sh OLD.deb [NEW.deb]` checks an upgrade the way the CHANGELOG
describes it: it installs the old package, starts a hub with a config in the old format,
upgrades, and checks that the running hub is left alone and listed, that systemd sees the
new unit, and that after a restart the hub runs the new binary, answers `igctl show` and
applies `systemctl reload`. Build the new package with the version it will have, so that it
sorts above the old one; for the old one, use the release's .deb or build it from its tag:

```sh
make package VERSION=0.2.0
git worktree add --detach /tmp/ig-v0.1.0 v0.1.0 && make -C /tmp/ig-v0.1.0 package
tests/package/upgrade-deb.sh /tmp/ig-v0.1.0/dist/interguard_*_amd64.deb
git worktree remove /tmp/ig-v0.1.0
```

## Continuous integration

GitHub Actions, in `.github/workflows/`:

| Workflow | When | What |
| --- | --- | --- |
| `ci.yml` | every push to `main`, every pull request | static builds (amd64, arm64), `go test`, `go test -race`, `make lint`, a goreleaser snapshot whose packages are kept for 7 days, and the [security checks](#security-checks): govulncheck, gosec, 30 s of fuzzing per target |
| `security.yml` | every night, and by hand | govulncheck, and 30 minutes of fuzzing per target |
| `codeql.yml` | every push to `main`, every pull request, every Monday | CodeQL code scanning |
| `release.yml` | a `v*` tag is pushed | the release build, published as a **draft** GitHub Release (see below) |
| `tests.yml` ("Root tests") | every push to `main` and every pull request that touch Go code, `tests/`, `contrib/`, `examples/` or the workflows; every night; by hand (Actions > Root tests > Run workflow, with a choice of bench scenario) | as root, in parallel jobs: integration tests, `tests/hub-netns.sh`, the BGP bench (one job per scenario, with the real `ip vrf exec`), and the package install test (hardened units, exposure scores, `ip vrf exec` under the unit in a privileged container); hubs under the real systemd unit on the runner (`tests/apparmor/systemd.sh`), the scale test with 50 peers, and every night only the soak test for 15 minutes (their tarballs are kept as artifacts); `hub-netns.sh`, the bench and the systemd test run the hub confined by the AppArmor profile in **enforce** mode, and fail on any denial |

AppArmor in the root tests: `tests/apparmor/enforce.sh load BINARY hub-netns|bench|systemd`
installs the binary under test as `/usr/bin/interguard` (the profile attaches by path) and
loads `contrib/apparmor/usr.bin.interguard` in enforce mode, with the test's own paths
(configs, keys and logs under `/tmp/tmp.*` or `/run/igbench`, and for the bench build its
reading of the environment of other interguard processes) in the profile's local include:
the shipped rules stay as they are; `systemd` adds none. `enforce.sh check` then fails on
any `apparmor="DENIED"` line of the profile in the kernel log. The integration tests (`go
test`) do not run `/usr/bin/interguard`, so the profile does not apply to them.

Every binary the root tests run is built static, as releases are: `make build` (`TAGS=`
for the bench build, `OUT=` for the output directory) sets `CGO_ENABLED=0`. A binary
built with cgo loads libc, which the profile rightly refuses; `enforce.sh load` refuses
such a binary (it has a `PT_INTERP` header) with a message saying so, rather than letting
the tests fail on denials of `ld.so.cache`.

`tests/apparmor/systemd.sh IGCTL` (job `systemd`) installs `interguard@.service` on the
runner and runs three hubs under it: two with a session between them (overlay VRFs), and
one with `WAN_VRF` (`ip vrf exec` under the unit). It checks start, the session and a
ping through it, `interguard status`, `systemctl reload` and `interguard reload`,
`igctl show`, `interguard check`, an interface deleted by hand and restored, and a stop by
`SIGTERM`, and that only the hubs carry the `interguard` AppArmor label (the package
test checks the same in its container). The unit runs the hub in its own mount
namespace: this is where the profile's `attach_disconnected` flag matters.

`enforce.sh check` fails with "the profile was never loaded in this job" when `load`
did not run (an earlier step failed), rather than reporting nothing. The package test runs the same unit in a container,
where the profile can only be loaded when the container is privileged.

When a root test fails, its job keeps the logs as an artifact: `netns-logs` (hub, peers,
exporter, the namespaces' `ip` state), `bgp-logs-SCENARIO` (FRR, hubs, sites,
`ip-state.txt`), `package-logs` (the container's journal and `ip` state). Locally,
`IG_TEST_LOGS=DIR` keeps the same files for `tests/hub-netns.sh` and
`tests/package/install-deb.sh`.

The scenario list of the manual run (`options:` in `tests.yml`) must be kept in sync with
the scenarios of `tests/bgp/run.sh`; push and nightly runs take every scenario of the
matrix in the same file.

Every workflow starts with no token permission (`permissions: {}`) and each job asks only
for what it needs. Actions are pinned by commit, with the version in a comment
(`actions/checkout@3d3c42e... # v7.0.1`); Dependabot updates both.

### Making a release

1. Move the `[Unreleased]` entries of `CHANGELOG.md` into a new section
   `## [X.Y.Z] - YYYY-MM-DD` with the release date, update the links at the bottom, and
   commit. Before tagging, run the root tests (or the `tests.yml` workflow), the package
   install test and the upgrade test from the previous version (above).
2. Tag and push the tag (only that tag: `git push --tags` would also push the tags
   inherited from wireguard-go):

   ```sh
   git tag -a vX.Y.Z -m "InterGuard vX.Y.Z"
   git push origin main vX.Y.Z
   ```

3. `release.yml` builds the binaries, packages and `interguard_X.Y.Z_SHA256SUMS`, and
   creates a draft release whose text is the changelog section. Check it on GitHub, then
   click *Publish release*.

#!/bin/bash
# SPDX-License-Identifier: MIT
#
# Copyright (C) 2026 gilles67.
#
# Usage: tests/bgp/run.sh [--scenario default|vrf|multiwan|mesh|mesh-unnumbered|all] [--shell]
#
# Builds the BGP bench (setup.sh), checks it, and tears it down (teardown.sh),
# for each scenario:
#   default  peer interfaces and BGP in the hub's default VRF
#   vrf      peer interfaces in VRF vrf-core on the hub, BGP in that VRF
#   multiwan two hubs, one per WAN VRF, each site reachable over both WANs
#            (examples/multi-wan), and the exporter in a management VRF; see
#            run_multiwan for its checks
#   mesh     three InterGuard routers with two WANs each, examples/mesh as it
#            is (setup-mesh.sh); see run_mesh for its checks
#   mesh-unnumbered  the same with BGP unnumbered (ROUTER/frr-unnumbered.conf)
#   flood    the multiwan setup, hub wan1 flooded with handshake initiations
#            (tests/flood) and the nftables recipes of docs/operations.md,
#            "Protecting the UDP port"; see run_flood for its checks
#
# The list of scenarios is also in .github/workflows/tests.yml (options of
# the manual run, and the matrix): keep them in sync.
#
# Checks, each reported as [OK] or [ÉCHEC]:
#   a. both BGP sessions reach Established (with BFD up);
#   b. site1 reaches site2's loopback through the hub;
#   c. after killing site1's wireguard-go: ig-site1 loses carrier, BFD then
#      BGP go down and site1's route disappears, each within its expected delay;
#   d. after restarting it: everything comes back;
#   e. reloading the hub with site1 changed (MTU) keeps site2's BGP session
#      up, without a flap, and site1's too;
#   f. deleting ig-site1 on the hub (ip link del): the hub creates it again
#      (MTU, VRF, addresses), site1's BGP session comes back, site2's does
#      not flap.
#
# --shell builds the bench and opens a shell in it instead of running the
# checks; the bench is torn down when the shell exits.
#
# Needs FRR (bgpd, bfdd), wg, Go (or prebuilt INTERGUARD, IGCTL and WIREGUARD_GO).
# Runs as a normal user if user namespaces are enabled; nothing on the host
# changes (see env.sh). Exit code 0 if every check passed.

set -u
here=$(cd "$(dirname "$0")" && pwd)
source "$here/lib.sh"

args=("$@") # the loop below consumes them; env.sh needs them again
ALL_SCENARIOS=(default vrf multiwan mesh mesh-unnumbered flood)
scenarios=("${ALL_SCENARIOS[@]}")
shell=false
while (($#)); do
	case "$1" in
	--scenario)
		case "${2:-}" in
		default | vrf | multiwan | mesh | mesh-unnumbered | flood) scenarios=("$2") ;;
		all) scenarios=("${ALL_SCENARIOS[@]}") ;;
		*) die "--scenario takes ${ALL_SCENARIOS[*]} or all" ;;
		esac
		shift 2
		;;
	--shell)
		shell=true
		shift
		;;
	*) die "usage: $0 [--scenario default|vrf|multiwan|mesh|mesh-unnumbered|flood|all] [--shell]" ;;
	esac
done

# --- outside the bench: prerequisites, binaries, then enter it ------------------

if [[ ${IG_BENCH:-} != 1 ]]; then
	for d in "${FRR_DAEMONS[@]}"; do
		[[ -x $FRR_LIB/$d ]] || die "FRR $d not found in $FRR_LIB: install FRR (see docs/testing.md)"
	done
	for tool in vtysh wg ip unshare python3; do
		command -v "$tool" >/dev/null || die "$tool not found (see docs/testing.md)"
	done
	build_binaries # as the calling user, with their Go toolchain
	exec "$here/env.sh" "$0" ${args[@]+"${args[@]}"}
fi

trap 'bench_teardown >/dev/null 2>&1' EXIT

# --- shell mode -----------------------------------------------------------------

if $shell; then
	scenario=${scenarios[0]}
	case $scenario in
	vrf) "$here/setup.sh" --vrf || exit 1 ;;
	multiwan | flood) "$here/setup-multiwan.sh" || exit 1 ;;
	mesh) "$here/setup-mesh.sh" || exit 1 ;;
	mesh-unnumbered) "$here/setup-mesh.sh" --unnumbered || exit 1 ;;
	*) "$here/setup.sh" || exit 1 ;;
	esac
	cat <<EOF

You are in the bench ($scenario). Examples:
  ip -br link; ip netns list             namespaces: hub, sites, WANs
  ip netns exec hub vtysh -N hub         FRR shell of the hub (sites likewise)
  $INTERGUARD status                     every hub, with its WAN VRF
  $IGCTL show                          details per peer: carrier, VRF, addresses
  ip netns exec site1 ping -I 192.168.1.1 192.168.2.1    (multiwan: paris, lyon)
  ip -n wan1 link set br0 down           multiwan: cut WAN 1
Logs: $STATE/logs. Type exit to tear the bench down.
EOF
	bash -i
	exit 0
fi

# --- checks ---------------------------------------------------------------------

# bench_teardown: teardown.sh, which fails if a private key of the bench is
# in the logs it keeps.
bench_teardown() {
	"$here/teardown.sh" || ko "teardown: a private key of the bench is in the logs (see above)"
}

VRF=""
PEER1=$(site_ip 1)
PEER2=$(site_ip 2)

bgp_up() { [[ $(bgp_state hub "$1" "$VRF") == Established ]]; }
bfd_up() { [[ $(bfd_state hub "$1" "$VRF") == up ]]; }

# Conditions watched by observe; cond_NAME must be cheap.
cond_carrier_down() { ! has_carrier hub ig-site1; }
cond_bfd_down() { ! bfd_up "$PEER1"; }
cond_bgp_down() { ! bgp_up "$PEER1"; }
cond_route_gone_hub() { ! has_route hub 192.168.1.0/24 "$VRF"; }
cond_route_gone_site2() { ! has_route site2 192.168.1.0/24; }
cond_carrier_up() { has_carrier hub ig-site1; }
cond_bfd_up() { bfd_up "$PEER1"; }
cond_bgp_up() { bgp_up "$PEER1"; }
cond_route_back_hub() { has_route hub 192.168.1.0/24 "$VRF"; }
cond_route_back_site2() { has_route site2 192.168.1.0/24; }

# observe START SECONDS NAME...: polls every cond_NAME until each has been
# true once, and sets T_NAME to the seconds since START (a now timestamp) at
# which it was seen, or empty if it never was. Each round checks every
# condition in turn, so times are precise to a round (about 0.1-0.2 s).
observe() {
	local start=$1 timeout=$2 name
	shift 2
	local pending=("$@")
	for name in "$@"; do
		printf -v "T_$name" '%s' ""
	done
	while ((${#pending[@]})); do
		local still=()
		for name in "${pending[@]}"; do
			if "cond_$name"; then
				printf -v "T_$name" '%s' "$(since "$start")"
			else
				still+=("$name")
			fi
		done
		pending=(${still[@]+"${still[@]}"})
		le "$timeout" "$(since "$start")" && break
		sleep 0.05
	done
}

# within NAME LIMIT DESCRIPTION: reports whether T_NAME is set and <= LIMIT.
within() {
	local t_var="T_$1" limit=$2 what=$3
	local t=${!t_var}
	if [[ -z $t ]]; then
		ko "$what: did not happen"
	elif le "$t" "$limit"; then
		ok "$what after $t s (expected <= $limit s)"
	else
		ko "$what after $t s (expected <= $limit s)"
	fi
}

ping_sites() { in_ns site1 ping -c 3 -i 0.2 -W 2 -I 192.168.1.1 192.168.2.1 >/dev/null 2>&1; }

run_scenario() {
	local scenario=$1 start t
	echo
	if [[ $scenario == vrf ]]; then
		VRF=vrf-core
		echo "=== Scenario vrf: ig-site1 and ig-site2 in VRF vrf-core on the hub, BGP in that VRF"
		"$here/setup.sh" --vrf >/dev/null || {
			ko "setup failed"
			bench_teardown # leave nothing behind for the next scenario
			return
		}
	else
		VRF=""
		echo "=== Scenario default: peer interfaces and BGP in the hub's default VRF"
		"$here/setup.sh" >/dev/null || {
			ko "setup failed"
			bench_teardown # leave nothing behind for the next scenario
			return
		}
	fi

	echo "a. BGP sessions"
	start=$(now)
	if wait_until 60 eval 'bgp_up "$PEER1" && bgp_up "$PEER2"'; then
		ok "hub <-> site1 and hub <-> site2 Established after $(since "$start") s"
	else
		ko "sessions not Established after 60 s: site1 $(bgp_state hub "$PEER1" "$VRF"), site2 $(bgp_state hub "$PEER2" "$VRF")"
	fi
	if wait_until 30 eval 'bfd_up "$PEER1" && bfd_up "$PEER2"'; then
		ok "BFD up with both sites (300 ms x 3)"
	else
		ko "BFD not up: site1 $(bfd_state hub "$PEER1" "$VRF"), site2 $(bfd_state hub "$PEER2" "$VRF")"
	fi
	check "carrier up on ig-site1 and ig-site2" eval 'has_carrier hub ig-site1 && has_carrier hub ig-site2'

	echo "b. site1 -> site2 loopback through the hub"
	check "site1 learned 192.168.2.0/24 via the hub (10.255.0.0 dev wg1)" \
		wait_until 30 eval 'ip -n site1 route get 192.168.2.1 from 192.168.1.1 2>/dev/null | grep -q "via 10.255.0.0 dev wg1"'
	check "site2 learned 192.168.1.0/24" wait_until 30 has_route site2 192.168.1.0/24
	check "ping 192.168.1.1 (site1) -> 192.168.2.1 (site2)" ping_sites

	echo "c. site1 down (wireguard-go killed)"
	start=$(now)
	site_wg_stop 1
	observe "$start" 15 bfd_down bgp_down route_gone_hub route_gone_site2 carrier_down
	within bfd_down 2.5 "BFD with site1 down"
	within bgp_down 3 "BGP with site1 down"
	within route_gone_hub 3.5 "192.168.1.0/24 gone from the hub"
	within route_gone_site2 3.5 "192.168.1.0/24 gone from site2"
	within carrier_down "$(awk -v d="$DEAD_TIMEOUT" 'BEGIN { print d + 2.5 }')" \
		"ig-site1 lost carrier (DeadTimeout $DEAD_TIMEOUT s)"
	check "hub <-> site2 still Established" bgp_up "$PEER2"
	check "ig-site2 keeps its carrier" has_carrier hub ig-site2

	echo "d. site1 back (wireguard-go restarted)"
	start=$(now)
	site_wg_start 1
	observe "$start" 60 carrier_up bfd_up bgp_up route_back_hub route_back_site2
	within carrier_up 5 "ig-site1 got carrier back"
	within bfd_up 60 "BFD with site1 up"
	within bgp_up 60 "BGP with site1 Established"
	within route_back_hub 60 "192.168.1.0/24 back on the hub"
	within route_back_site2 60 "192.168.1.0/24 back on site2"
	check "ping site1 -> site2 again" wait_until 10 ping_sites

	echo "e. hub reloaded with site1 changed (MTU 1400)"
	local before1 before2
	wait_until 30 eval 'bgp_up "$PEER1" && bgp_up "$PEER2"' >/dev/null
	before1=$(bgp_flaps hub "$PEER1" "$VRF")
	before2=$(bgp_flaps hub "$PEER2" "$VRF")
	start=$(now)
	sed -i '0,/^Interface = site1$/s//&\nMTU = 1400/' "$STATE/interguard/hub.conf"
	check "interguard reload hub: 1 changed" eval '"$INTERGUARD" reload hub | grep -q "reloaded: 1 changed; 1 peer untouched"'
	check "ig-site1 has MTU 1400" eval 'ip -n hub link show ig-site1 | grep -q "mtu 1400"'
	sleep 3 # BFD would take a session down within 1 s
	# No flap: same counts of established and dropped sessions, and up for
	# longer than the time since the reload.
	no_flap() { # no_flap PEER BEFORE
		local up_ms
		up_ms=$(bgp_uptime_ms hub "$1" "$VRF")
		[[ -n $2 && $(bgp_flaps hub "$1" "$VRF") == "$2" && -n $up_ms ]] &&
			awk -v u="$up_ms" -v s="$(since "$start")" 'BEGIN { exit !(u / 1000 > s) }' && bgp_up "$1"
	}
	check "hub <-> site2 did not flap (established/dropped: $before2)" no_flap "$PEER2" "$before2"
	check "hub <-> site1 did not flap either (MTU only)" no_flap "$PEER1" "$before1"
	check "ping site1 -> site2 after the reload" ping_sites

	echo "f. ig-site1 deleted on the hub (ip link del): created again"
	local index1
	ifindex() { ip -n hub -o link show "$1" 2>/dev/null | cut -d: -f1; }
	index1=$(ifindex ig-site1)
	before2=$(bgp_flaps hub "$PEER2" "$VRF")
	start=$(now)
	ip -n hub link del ig-site1
	check "ig-site1 created again (new interface)" wait_until 5 eval \
		'[[ -n $(ifindex ig-site1) && $(ifindex ig-site1) != "$index1" ]]'
	check "ig-site1 has MTU 1400 again" wait_until 5 eval 'ip -n hub link show ig-site1 | grep -q "mtu 1400"'
	if [[ -n $VRF ]]; then
		check "ig-site1 in $VRF again" wait_until 5 eval 'ip -n hub -d link show ig-site1 | grep -q vrf_slave'
	fi
	observe "$start" 60 carrier_up bgp_up route_back_hub route_back_site2
	within carrier_up 5 "ig-site1 got carrier back"
	within bgp_up 60 "BGP with site1 Established again"
	within route_back_site2 60 "192.168.1.0/24 on site2 again"
	check "restore logged" grep -q "INFO: interface restored hub=hub interface=ig-site1 restored=interface" "$STATE/logs/hub-interguard.log"
	check "hub <-> site2 did not flap (established/dropped: $before2)" no_flap "$PEER2" "$before2"
	check "ping site1 -> site2 after the recreation" wait_until 10 ping_sites

	bench_teardown
}

# --- multiwan ------------------------------------------------------------------

# Hub-side tunnel addresses of each site, per WAN: paris .1, lyon .3.
MW_PEERS_W1=(10.255.1.1 10.255.1.3)
MW_PEERS_W2=(10.255.2.1 10.255.2.3)

all_up() { # all_up PEER...: every hub session in vrf-core is Established
	local p
	for p in "$@"; do
		[[ $(bgp_state hub "$p" vrf-core) == Established ]] || return 1
	done
}
all_down() { # all_down PEER...: no hub session in vrf-core is Established
	local p
	for p in "$@"; do
		[[ $(bgp_state hub "$p" vrf-core) != Established ]] || return 1
	done
}
all_bfd() { # all_bfd up|down PEER...
	local want=$1 p state
	shift
	for p in "$@"; do
		state=$(bfd_state hub "$p" vrf-core)
		if [[ $want == up ]]; then [[ $state == up ]] || return 1; else [[ $state != up ]] || return 1; fi
	done
}
carriers() { # carriers up|down IFACE...
	local want=$1 i
	shift
	for i in "$@"; do
		if [[ $want == up ]]; then has_carrier hub "$i" || return 1; else ! has_carrier hub "$i" || return 1; fi
	done
}
# paris_via WAN: paris sends to lyon's loopback over WAN (1 or 2).
paris_via() { ip -n paris route get 192.168.2.1 from 192.168.1.1 2>/dev/null | grep -q "dev paris-w$1"; }
# hub_via WAN: the hub sends to lyon's loopback over WAN.
hub_via() { ip -n hub route get 192.168.2.1 vrf vrf-core 2>/dev/null | grep -q "dev w$1-lyon"; }
ping_mw() { in_ns paris ping -c 3 -i 0.2 -W 2 -I 192.168.1.1 192.168.2.1 >/dev/null 2>&1; }

cond_w1_bfd_down() { all_bfd down "${MW_PEERS_W1[@]}"; }
cond_w1_bgp_down() { all_down "${MW_PEERS_W1[@]}"; }
cond_w1_carrier_down() { carriers down w1-paris w1-lyon; }
cond_paris_via_w2() { paris_via 2; }
cond_hub_via_w2() { hub_via 2; }
cond_w1_carrier_up() { carriers up w1-paris w1-lyon; }
cond_w1_bfd_up() { all_bfd up "${MW_PEERS_W1[@]}"; }
cond_w1_bgp_up() { all_up "${MW_PEERS_W1[@]}"; }
cond_paris_via_w1() { paris_via 1; }
cond_hub_via_w1() { hub_via 1; }

run_multiwan() {
	local start
	echo
	echo "=== Scenario multiwan: hubs wan1 and wan2 in WAN VRFs, paris and lyon over both WANs"
	"$here/setup-multiwan.sh" >/dev/null || {
		ko "setup failed"
		bench_teardown # leave nothing behind for the next scenario
		return
	}

	echo "0. Hub UDP sockets follow their WAN VRF"
	if [[ $IG_BENCH_REAL_ROOT == 1 ]]; then
		echo "  (hubs started with ip vrf exec)"
	else
		echo "  (not real root: hubs bound by the bench build, like ip vrf exec; see docs/testing.md)"
	fi
	check "hub wan1 listens on 51820 in vrf-wan1, hub wan2 on 51820 in vrf-wan2" \
		eval 'in_ns hub ss -uanH | grep -q "%vrf-wan1:51820" && in_ns hub ss -uanH | grep -q "%vrf-wan2:51820"'
	check "interguard status shows both WAN VRFs" \
		eval '"$INTERGUARD" status | grep -q "hub wan1 (WAN VRF vrf-wan1)" && "$INTERGUARD" status | grep -q "hub wan2 (WAN VRF vrf-wan2)"'
	check "the hub's default VRF has no route to the WANs" eval '! ip -n hub route get 100.64.1.11 >/dev/null 2>&1'

	echo "a. 4 BGP sessions"
	start=$(now)
	if wait_until 60 all_up "${MW_PEERS_W1[@]}" "${MW_PEERS_W2[@]}"; then
		ok "hub <-> paris and lyon, over WAN 1 and WAN 2: 4 sessions Established after $(since "$start") s"
	else
		ko "not all sessions Established after 60 s"
	fi
	check "BFD up on the 4 sessions" wait_until 30 all_bfd up "${MW_PEERS_W1[@]}" "${MW_PEERS_W2[@]}"
	check "carrier up on w1-paris, w1-lyon, w2-paris, w2-lyon" carriers up w1-paris w1-lyon w2-paris w2-lyon
	check "WAN 1 preferred: paris -> lyon over paris-w1 (AS-path prepend on WAN 2)" wait_until 30 paris_via 1
	check "WAN 1 preferred: hub -> lyon over w1-lyon (local-preference 200)" wait_until 30 hub_via 1
	check "ping paris 192.168.1.1 -> lyon 192.168.2.1" ping_mw

	echo "b. WAN 1 down (its bridge stops forwarding, the hub's link stays up)"
	start=$(now)
	ip -n wan1 link set br0 down
	observe "$start" 15 w1_bfd_down w1_bgp_down paris_via_w2 hub_via_w2 w1_carrier_down
	within w1_bfd_down 2.5 "BFD down on both WAN 1 sessions"
	within w1_bgp_down 3 "BGP down on both WAN 1 sessions"
	within paris_via_w2 3.5 "paris -> lyon switched to WAN 2"
	within hub_via_w2 3.5 "hub -> lyon switched to WAN 2"
	within w1_carrier_down "$(awk -v d="$DEAD_TIMEOUT" 'BEGIN { print d + 2.5 }')" \
		"w1-paris and w1-lyon lost carrier (DeadTimeout $DEAD_TIMEOUT s)"
	check "WAN 2 sessions still Established" all_up "${MW_PEERS_W2[@]}"
	check "w2-paris and w2-lyon keep their carrier" carriers up w2-paris w2-lyon
	check "ping paris -> lyon over WAN 2" ping_mw

	echo "c. WAN 1 back"
	start=$(now)
	ip -n wan1 link set br0 up
	observe "$start" 60 w1_carrier_up w1_bfd_up w1_bgp_up paris_via_w1 hub_via_w1
	within w1_carrier_up 5 "w1-paris and w1-lyon got carrier back"
	within w1_bfd_up 60 "BFD up on both WAN 1 sessions"
	within w1_bgp_up 60 "BGP Established on both WAN 1 sessions"
	within paris_via_w1 60 "paris -> lyon back on WAN 1 (preferred)"
	within hub_via_w1 60 "hub -> lyon back on WAN 1 (preferred)"
	check "4 sessions Established" all_up "${MW_PEERS_W1[@]}" "${MW_PEERS_W2[@]}"
	check "ping paris -> lyon again" wait_until 10 ping_mw

	echo "d. the exporter in a management VRF, as interguard-exporter.service runs it"
	exporter_in_mgmt_vrf

	bench_teardown
}

# scrape_from VRF: GET /metrics of the exporter (10.99.0.1:10064), from a
# socket in VRF ("" for the default VRF), in the hub's namespace.
scrape_from() {
	in_ns hub python3 -I -c '
import socket, sys
s = socket.socket()
if sys.argv[1]:
    s.setsockopt(socket.SOL_SOCKET, socket.SO_BINDTODEVICE, sys.argv[1].encode())
s.settimeout(3)
s.connect(("10.99.0.1", 10064))
s.sendall(b"GET /metrics HTTP/1.0\r\n\r\n")
data = b""
while True:
    chunk = s.recv(65536)
    if not chunk:
        break
    data += chunk
sys.stdout.write(data.decode())
' "$1"
}

# exporter_in_mgmt_vrf starts the exporter with the command of
# contrib/systemd/interguard-exporter.service (its ExecStart, $$ unescaped
# as systemd does), with MGMT_VRF=vrf-mgmt, and checks it serves both hubs
# in the management VRF only.
exporter_in_mgmt_vrf() {
	local unit=$REPO_DIR/contrib/systemd/interguard-exporter.service cmd mgmt_vrf bind_device="" pid
	cmd=$(sed -n "s/^ExecStart=\/bin\/sh -c '\(.*\)'$/\1/p" "$unit" | sed -e 's/\$\$/$/g' -e "s|/usr/bin/igctl|$IGCTL|")
	[[ -n $cmd ]] || {
		ko "no ExecStart=/bin/sh -c '...' line in $unit"
		return
	}
	ip -n hub link add vrf-mgmt type vrf table 110
	ip -n hub link set vrf-mgmt up
	ip -n hub link add mgmt0 type dummy
	ip -n hub link set mgmt0 master vrf-mgmt
	ip -n hub addr add 10.99.0.1/24 dev mgmt0
	ip -n hub link set mgmt0 up
	if [[ $IG_BENCH_REAL_ROOT == 1 ]]; then
		mgmt_vrf=vrf-mgmt
		echo "  (ip vrf exec vrf-mgmt, as the unit does with MGMT_VRF)"
	else
		mgmt_vrf=""
		bind_device=vrf-mgmt
		echo "  (not real root: the unit's command without ip vrf exec, the socket bound to vrf-mgmt by the bench build)"
	fi
	MGMT_VRF=$mgmt_vrf LISTEN=10.99.0.1:10064 HUBS="wan1 wan2" INTERGUARD_BENCH_BIND_DEVICE=$bind_device \
		ip netns exec hub /bin/sh -c "$cmd" >>"$STATE/logs/hub-exporter.log" 2>&1 &
	pid=$!
	echo "$pid" >"$STATE/exporter.pid"
	check "the exporter answers from vrf-mgmt" wait_until 5 eval 'scrape_from vrf-mgmt >"$STATE/metrics" 2>/dev/null'
	check "interguard_hub_up is 1 for wan1 and wan2" eval \
		'grep -qx "interguard_hub_up{hub=\"wan1\"} 1" "$STATE/metrics" && grep -qx "interguard_hub_up{hub=\"wan2\"} 1" "$STATE/metrics"'
	# The WAN VRF of a hub is read from the cgroup ip vrf exec puts it in;
	# the bench's stand-in (a variable in /proc/PID/environ) cannot be read
	# by an igctl without capabilities.
	if [[ $IG_BENCH_REAL_ROOT == 1 ]]; then
		check "interguard_hub_info gives each hub its WAN VRF" eval \
			'grep -q "interguard_hub_info{hub=\"wan1\",.*wan_vrf=\"vrf-wan1\"" "$STATE/metrics" && grep -q "interguard_hub_info{hub=\"wan2\",.*wan_vrf=\"vrf-wan2\"" "$STATE/metrics"'
	else
		echo "  SKIP     interguard_hub_info's wan_vrf label (needs the hubs started with ip vrf exec: real root)"
	fi
	check "its socket is bound to vrf-mgmt (ss: 10.99.0.1%vrf-mgmt:10064)" eval \
		'in_ns hub ss -tlnH | grep -q "10.99.0.1%vrf-mgmt:10064"'
	check "not reachable from vrf-wan1" eval '! scrape_from vrf-wan1 >/dev/null 2>&1'
	check "not reachable from vrf-wan2" eval '! scrape_from vrf-wan2 >/dev/null 2>&1'
	check "not reachable from the default VRF" eval '! scrape_from "" >/dev/null 2>&1'
	check "igctl runs without any capability" eval \
		'grep -qx "CapEff:[[:space:]]*0000000000000000" "/proc/$pid/status"'
	stop_pid "$pid"
}

# --- mesh ----------------------------------------------------------------------

# mesh_states ROUTER: "NEIGHBOR STATE" for each BGP session of ROUTER, in one
# vtysh call.
mesh_states() {
	vty "$1" "show bgp vrf vrf-core summary json" 2>/dev/null | python3 -I -c '
import json, sys
try:
    j = json.load(sys.stdin)
except ValueError:
    sys.exit()
for k, v in j.get("ipv4Unicast", {}).get("peers", {}).items():
    print(k, v.get("state"))
'
}
# mesh_flaps ROUTER: "NEIGHBOR ESTABLISHED DROPPED UPTIME_MS" for each session.
mesh_flaps() {
	vty "$1" "show bgp vrf vrf-core neighbors json" 2>/dev/null | python3 -I -c '
import json, sys
try:
    j = json.load(sys.stdin)
except ValueError:
    sys.exit()
for k, v in sorted(j.items()):
    if isinstance(v, dict) and "bgpState" in v:
        print(k, v.get("connectionsEstablished"), v.get("connectionsDropped"), v.get("bgpTimerUpMsec", 0))
'
}
# mesh_up_count ROUTER [IFACE-PATTERN]: sessions Established (on interfaces
# matching the pattern, default all).
mesh_up_count() {
	local r=$1 pat=${2:-.} n=0 id iface state
	declare -A st=()
	while read -r id state; do st[$id]=$state; done < <(mesh_states "$r")
	while read -r id iface; do
		[[ $iface =~ $pat && ${st[$id]:-} == Established ]] && n=$((n + 1))
	done < <(mesh_sessions "$r")
	echo "$n"
}
# mesh_bfd_up_count ROUTER: BFD sessions up on ROUTER.
mesh_bfd_up_count() {
	vty "$1" "show bfd vrf vrf-core peers json" 2>/dev/null | python3 -I -c '
import json, sys
try:
    print(sum(1 for p in json.load(sys.stdin) if p.get("status") == "up"))
except ValueError:
    print(0)
'
}
mesh_all_bfd() { # BFD up on all 24 sessions
	local r
	for r in "${MESH_ROUTERS[@]}"; do [[ $(mesh_bfd_up_count "$r") == 8 ]] || return 1; done
}
mesh_all_up() { # all 24 sessions Established
	local r
	for r in "${MESH_ROUTERS[@]}"; do [[ $(mesh_up_count "$r") == 8 ]] || return 1; done
}
lan_ip() { case $1 in paris) echo 192.168.1.10 ;; lyon) echo 192.168.2.10 ;; nantes) echo 192.168.3.10 ;; esac }
# mesh_via FROM TO IFACE: FROM sends to TO's LAN over IFACE.
mesh_via() { ip -n "$1" route get "$(lan_ip "$2")" vrf vrf-core 2>/dev/null | grep -q " dev $3 "; }
mesh_ping() { in_ns "lan-$1" ping -c 3 -i 0.2 -W 2 "$(lan_ip "$2")" >/dev/null 2>&1; } # mesh_ping FROM TO
all_lans() { # every LAN reaches every other
	local a b
	for a in "${MESH_ROUTERS[@]}"; do for b in "${MESH_ROUTERS[@]}"; do
		[[ $a == "$b" ]] || mesh_ping "$a" "$b" || return 1
	done; done
}
all_w11() { # every pair on its wan1-wan1 tunnel, both ways
	local a b
	for a in "${MESH_ROUTERS[@]}"; do for b in "${MESH_ROUTERS[@]}"; do
		[[ $a == "$b" ]] || mesh_via "$a" "$b" "w1-$b-w1" || return 1
	done; done
}
# flaps_snapshot: established/dropped counts of every session of the mesh.
flaps_snapshot() {
	local r
	for r in "${MESH_ROUTERS[@]}"; do mesh_flaps "$r" | awk -v r="$r" '{ print r, $1, $2, $3 }'; done
}
# flaps_same BEFORE PATTERN: the sessions whose line matches PATTERN have the
# same counts as in BEFORE (a flaps_snapshot).
flaps_same() {
	diff <(grep -E "$2" <<<"$1") <(flaps_snapshot | grep -E "$2") >/dev/null
}
# sessions_of ROUTER OTHER: a pattern of ROUTER's session ids towards OTHER.
sessions_of() {
	local ids
	ids=$(mesh_sessions "$1" | awk -v o="$2" '$2 ~ "-" o "-" { print $1 }' | paste -sd'|')
	echo "^$1 ($ids) "
}

cond_paris_lyon_w22() { mesh_via paris lyon w2-lyon-w2; }
cond_paris_nantes_w22() { mesh_via paris nantes w2-nantes-w2; }
cond_lyon_paris_w22() { mesh_via lyon paris w2-paris-w2; }
cond_nantes_paris_w22() { mesh_via nantes paris w2-paris-w2; }
cond_paris_w1_down() { [[ $(mesh_up_count paris '^w1-') == 0 ]]; }
cond_paris_w11_back() { mesh_via paris lyon w1-lyon-w1 && mesh_via paris nantes w1-nantes-w1; }
cond_others_w11_back() { mesh_via lyon paris w1-paris-w1 && mesh_via nantes paris w1-paris-w1; }
cond_all_up() { mesh_all_up; }
cond_pl_down() { [[ $(mesh_up_count paris '-lyon-') == 0 && $(mesh_up_count lyon '-paris-') == 0 ]]; }
cond_paris_lyon_transit() { mesh_via paris lyon w1-nantes-w1; }
cond_lyon_paris_transit() { mesh_via lyon paris w1-nantes-w1; }
cond_pl_back() { mesh_via paris lyon w1-lyon-w1 && mesh_via lyon paris w1-paris-w1; }

run_mesh() {
	local variant=$1 setup_args=() start before t
	echo
	if [[ $variant == mesh-unnumbered ]]; then
		echo "=== Scenario mesh-unnumbered: examples/mesh with BGP unnumbered (frr-unnumbered.conf)"
		setup_args=(--unnumbered)
	else
		echo "=== Scenario mesh: three routers, two WANs each, examples/mesh as it is"
	fi
	"$here/setup-mesh.sh" "${setup_args[@]}" >/dev/null || {
		ko "setup failed"
		bench_teardown # leave nothing behind for the next scenario
		return
	}

	echo "1. 24 BGP sessions, every LAN reachable, wan1-wan1 preferred"
	start=$(now)
	if wait_until 90 mesh_all_up; then
		ok "24 sessions Established (8 per router) after $(since "$start") s (expected <= 90 s)"
	else
		ko "not all sessions Established after 90 s: paris $(mesh_up_count paris), lyon $(mesh_up_count lyon), nantes $(mesh_up_count nantes) of 8"
	fi
	start=$(now)
	if wait_until 60 mesh_all_bfd; then
		ok "BFD up on the 24 sessions after $(since "$start") s more (expected <= 60 s)"
	else
		ko "BFD not up everywhere: paris $(mesh_bfd_up_count paris), lyon $(mesh_bfd_up_count lyon), nantes $(mesh_bfd_up_count nantes) of 8"
	fi
	start=$(now)
	if wait_until 30 all_w11; then
		ok "each pair, both ways, on its wan1-wan1 tunnel after $(since "$start") s (expected <= 30 s)"
	else
		ko "not every pair on its wan1-wan1 tunnel"
	fi
	check "every LAN reaches every LAN (6 pings)" all_lans
	if [[ $variant == mesh-unnumbered ]]; then
		check "unnumbered: sessions on interfaces, IPv4 routes via IPv6 link-local next hops" eval \
			'ip -n paris route get 192.168.2.10 vrf vrf-core | grep -q "via inet6 fe80:.* dev w1-lyon-w1" &&
			 [[ $(mesh_sessions paris | awk "\$1 !~ /^w[12]-/" | wc -l) == 0 ]]'
	fi

	echo "2. WAN 1 of paris down (both directions)"
	before=$(flaps_snapshot)
	start=$(now)
	ip -n internet link set paris-w1 down
	observe "$start" 15 paris_w1_down paris_lyon_w22 paris_nantes_w22 lyon_paris_w22 nantes_paris_w22
	within paris_w1_down 3 "paris: the 4 sessions over its WAN 1 down"
	within paris_lyon_w22 3.5 "paris -> lyon moved to w2-lyon-w2 (wan2-wan2)"
	within paris_nantes_w22 3.5 "paris -> nantes moved to w2-nantes-w2"
	within lyon_paris_w22 3.5 "lyon -> paris moved to w2-paris-w2"
	within nantes_paris_w22 3.5 "nantes -> paris moved to w2-paris-w2"
	check "lyon <-> nantes untouched: still wan1-wan1" eval 'mesh_via lyon nantes w1-nantes-w1 && mesh_via nantes lyon w1-lyon-w1'
	check "lyon <-> nantes sessions did not flap" flaps_same "$before" "$(sessions_of lyon nantes)|$(sessions_of nantes lyon)"
	check "ping paris -> lyon and nantes over WAN 2" eval 'mesh_ping paris lyon && mesh_ping paris nantes'

	echo "3. WAN 1 of paris back"
	start=$(now)
	ip -n internet link set paris-w1 up
	observe "$start" 90 paris_w11_back others_w11_back all_up
	within paris_w11_back 90 "paris -> lyon and nantes back on wan1-wan1"
	within others_w11_back 90 "lyon and nantes -> paris back on wan1-wan1"
	within all_up 90 "24 sessions Established again"
	check "every LAN reaches every LAN" wait_until 10 all_lans

	check "BFD up on the 24 sessions again" wait_until 60 mesh_all_bfd

	echo "4. the four paris-lyon tunnels down: transit through nantes"
	local lyon_w1 lyon_w2
	lyon_w1=$(network_addr_of lyon 1)
	lyon_w2=$(network_addr_of lyon 2)
	before=$(flaps_snapshot)
	start=$(now)
	for w in 1 2; do
		for dst in "$lyon_w1" "$lyon_w2"; do
			ip -n paris route add prohibit "$dst/32" vrf "vrf-wan$w"
		done
	done
	observe "$start" 15 pl_down paris_lyon_transit lyon_paris_transit
	within pl_down 3 "the 8 paris-lyon sessions down (4 on each side)"
	within paris_lyon_transit 3.5 "paris -> lyon through nantes (w1-nantes-w1)"
	within lyon_paris_transit 3.5 "lyon -> paris through nantes (w1-nantes-w1)"
	check "ping paris -> lyon through nantes" mesh_ping paris lyon
	check "ping lyon -> paris through nantes" mesh_ping lyon paris
	check "paris-nantes and lyon-nantes sessions did not flap" flaps_same "$before" \
		"$(sessions_of paris nantes)|$(sessions_of nantes paris)|$(sessions_of lyon nantes)|$(sessions_of nantes lyon)"
	start=$(now)
	for w in 1 2; do
		for dst in "$lyon_w1" "$lyon_w2"; do
			ip -n paris route del prohibit "$dst/32" vrf "vrf-wan$w"
		done
	done
	observe "$start" 90 pl_back all_up
	within pl_back 90 "paris <-> lyon back on w1-lyon-w1 / w1-paris-w1"
	within all_up 90 "24 sessions Established again"
	check "BFD up on the 24 sessions again" wait_until 60 mesh_all_bfd

	echo "5. reload of paris-wan1 with one peer changed (lyon-w1: MTU 1400)"
	wait_until 30 mesh_all_up >/dev/null
	before=$(flaps_snapshot)
	start=$(now)
	sed -i '0,/^Interface = lyon-w1$/s//&\nMTU = 1400/' "$STATE/interguard/paris-wan1.conf"
	check "interguard reload paris-wan1: 1 changed, 3 untouched" eval \
		'"$INTERGUARD" reload paris-wan1 | grep -q "reloaded: 1 changed; 3 peers untouched"'
	check "w1-lyon-w1 has MTU 1400" eval 'ip -n paris link show w1-lyon-w1 | grep -q "mtu 1400"'
	sleep 3 # BFD would take a session down within 1 s
	check "no session of the mesh flapped (24 sessions, counts unchanged)" flaps_same "$before" .
	check "every LAN reaches every LAN" all_lans

	bench_teardown
}

# network_addr_of ROUTER W: ROUTER's WAN W address, from examples/mesh.
network_addr_of() {
	local f=$REPO_DIR/examples/mesh/common/networkd/20-eth-w$2.network a
	if [[ $1 == paris ]]; then
		a=$(awk -F= '$1 == "Address" { print $2; exit }' "$f")
	else
		a=$(grep -o "$1 *Address=[0-9./]*" "$f" | sed 's/.*Address=//')
	fi
	echo "${a%/*}"
}

# --- flood -----------------------------------------------------------------------

FLOOD_SOURCES=100.64.1.128/26 # 62 addresses of the attacker, on WAN 1
FLOOD_SPOOF=100.64.1.192/26   # spoofed sources: nobody has them
HUB_CPUS=0,1                  # hub wan1 on 2 CPUs, like a small router

hub_counter() { # hub_counter NAME: a counter of hub wan1 (igctl metrics)
	"$IGCTL" metrics wan1 | awk -v m="interguard_hub_$1{hub=\"wan1\"}" '$1 == m { print $2 }'
}
hub_ticks() { awk '{ print $14 + $15 }' "/proc/$1/stat"; } # CPU time of a process, in ticks
carrier_lines() { grep -c "carrier \(up\|down\)" "$STATE"/logs/hub-wan*-interguard.log | awk -F: '{ s += $2 } END { print s }'; }
sessions_snapshot() { # established/dropped counts and BFD state of the 4 sessions
	local p
	for p in "${MW_PEERS_W1[@]}" "${MW_PEERS_W2[@]}"; do
		echo "$p $(bgp_flaps hub "$p" vrf-core) $(bfd_state hub "$p" vrf-core)"
	done
}
delta() { awk -v a="$1" -v b="$2" 'BEGIN { printf "%.3f", b - a }'; }
# udp_rcvbuf_errors: UDP datagrams the kernel of the hub's namespace dropped
# because a socket's receive buffer was full (/proc/net/snmp, RcvbufErrors):
# at high rates, part of a flood never reaches the hub.
udp_rcvbuf_errors() {
	in_ns hub awk '$1 == "Udp:" { if (!h) { for (i = 2; i <= NF; i++) if ($i == "RcvbufErrors") c = i; h = 1 } else print $c }' /proc/net/snmp
}

# flood_run DESCRIPTION SECONDS FLOOD-ARGS...: floods hub wan1, prints the
# flood's result and the hub's CPU, and checks the established sites saw
# nothing: no carrier change, no BGP flap, BFD up. Sets FLOOD_SENT and
# D_<counter> (the counters' increase).
flood_run() {
	local what=$1 secs=$2 pid before carriers t0 s0 cpu out c
	shift 2
	pid=$(cat "$STATE/hub-wan1-interguard.pid")
	before=$(sessions_snapshot)
	carriers=$(carrier_lines)
	declare -gA C0
	for c in invalid_mac1_packets_total rate_limited_handshakes_total cookie_replies_sent_total under_load_seconds_total; do
		C0[$c]=$(hub_counter "$c")
	done
	local rcv0
	rcv0=$(udp_rcvbuf_errors)
	t0=$(hub_ticks "$pid")
	s0=$(now)
	out=$("${FLOOD_CPU[@]}" ip netns exec attacker "$FLOOD" -target 100.64.1.1:51820 -hub-key "$HUB_PUB" -duration "${secs}s" "$@")
	cpu=$(awk -v a="$t0" -v b="$(hub_ticks "$pid")" -v s="$(since "$s0")" -v hz="$(getconf CLK_TCK)" 'BEGIN { printf "%.0f", 100 * (b - a) / hz / s }')
	FLOOD_SENT=$(json "j['sent']" <<<"$out")
	FLOOD_ELAPSED=$(json "j['elapsed_seconds']" <<<"$out")
	FLOOD_SECS=$secs
	echo "  $what: flood $out ($(awk -v n="$FLOOD_SENT" -v s="$FLOOD_ELAPSED" 'BEGIN { printf "%.0f/s over %.1f s", (s > 0 ? n / s : 0), s }')); hub wan1 CPU ${cpu}% (of one CPU, hub on CPUs $HUB_CPUS)"
	for c in invalid_mac1_packets_total rate_limited_handshakes_total cookie_replies_sent_total under_load_seconds_total; do
		printf -v "D_$c" '%s' "$(delta "${C0[$c]}" "$(hub_counter "$c")")"
	done
	D_rcvbuf=$(delta "$rcv0" "$(udp_rcvbuf_errors)")
	FLOOD_RECEIVED=$(awk -v s="$FLOOD_SENT" -v d="$D_rcvbuf" 'BEGIN { printf "%.0f", s - d }')
	echo "  hub counters: +$D_invalid_mac1_packets_total invalid mac1, +$D_rate_limited_handshakes_total rate limited," \
		"+$D_cookie_replies_sent_total cookie replies, +$D_under_load_seconds_total s under load;" \
		"kernel: +$D_rcvbuf dropped at the socket (receive buffer full)"
	check "$what: no carrier change on the 4 tunnels" test "$(carrier_lines)" = "$carriers"
	local after
	after=$(sessions_snapshot)
	check "$what: no BGP flap, BFD up on the 4 sessions" eval \
		'[[ "$after" == "$before" ]] && all_bfd up "${MW_PEERS_W1[@]}" "${MW_PEERS_W2[@]}"'
	if [[ $after != "$before" ]]; then
		echo "           sessions before (peer, established, dropped, BFD):"
		sed 's/^/             /' <<<"$before"
		echo "           after:"
		sed 's/^/             /' <<<"$after"
	fi
}

# calibrate_valid: finds a rate of valid-mac1 initiations (from sources that
# answer cookies) that keeps hub wan1 under load: 10 s probes, doubling from
# 20,000/s, until the hub is under load for >= 9 s of a probe. "Under load"
# is wireguard-go's: the handshake queue holds >= 128 initiations (and 1 s
# after), so it depends on how fast this machine's 2 CPUs process them.
# Sets CAL_RATE, or fails if the flood tool cannot send fast enough here.
# FLOOD_CAL_START and FLOOD_CAL_MAX change the first and the highest rate
# tried (to test the calibration itself).
calibrate_valid() {
	local rate=${FLOOD_CAL_START:-20000} max=${FLOOD_CAL_MAX:-2560000} ul0 ul sent tool_rate
	CAL_RATE=""
	while ((rate <= max)); do
		ul0=$(hub_counter under_load_seconds_total)
		sent=$("${FLOOD_CPU[@]}" ip netns exec attacker "$FLOOD" -target 100.64.1.1:51820 -hub-key "$HUB_PUB" \
			-duration 10s -mode valid-mac1 -sources "$FLOOD_SOURCES" -rate "$rate" | json "j['sent']")
		ul=$(delta "$ul0" "$(hub_counter under_load_seconds_total)")
		tool_rate=$((sent / 10))
		echo "  probe at $rate/s: the tool sent $tool_rate/s, hub under load $ul s of 10"
		if awk -v u="$ul" 'BEGIN { exit !(u >= 9) }'; then
			CAL_RATE=$rate
			return 0
		fi
		if ((tool_rate < rate * 9 / 10)); then
			ko "calibration: the flood tool sends at most $tool_rate/s here, and the hub (2 CPUs) is under load only $ul s of 10 at that rate: this machine is too fast for the tool, step b cannot test the hub's defense"
			return 1
		fi
		sleep 2 # let the hub leave "under load" between probes
		rate=$((rate * 2))
	done
	ko "calibration: no rate up to $max/s keeps the hub under load"
	return 1
}

# nft_recipe FILE: the nftables recipe FILE of docs/operations.md, as
# written, with the example sites' addresses replaced by the bench's.
nft_recipe() {
	awk -v f="$1" 'index($0, "# /etc/nftables.d/" f) == 1 { p = 1 } p && /^```/ { exit } p' "$REPO_DIR/docs/operations.md" |
		sed -e 's/203\.0\.113\.10, 198\.51\.100\.20/100.64.1.11, 100.64.1.12/'
}
# passed_per_source: what recipe 2 let through from each source during the
# flood (the bench's bench_passed_v4 set): sources, total, min, median, max.
# Sets PASSED_MAX and PASSED_TOTAL.
passed_per_source() {
	local out
	out=$(in_ns hub nft -j list set inet interguard_handshake_limit bench_passed_v4 | python3 -I -c '
import json, sys
counts = []
for item in json.load(sys.stdin)["nftables"]:
    for e in item.get("set", {}).get("elem", []):
        # {"elem": {"val": ADDR, "counter": {...}}}, or a bare ADDR without counter
        e = e.get("elem", e) if isinstance(e, dict) else {}
        c = e.get("counter")
        for st in e.get("stmt", []):
            c = st.get("counter", c)
        if c is not None:
            counts.append(c["packets"])
counts.sort()
if not counts:
    print("0 0 0 0 0")
else:
    print(len(counts), sum(counts), counts[0], counts[len(counts) // 2], counts[-1])
')
	read -r n PASSED_TOTAL min median PASSED_MAX <<<"$out"
	echo "  let through by the recipe: $PASSED_TOTAL from $n sources; per source min $min, median $median, max $PASSED_MAX"
}

nft_dropped() { # nft_dropped TABLE: packets dropped by the table's rules
	in_ns hub nft list table inet "$1" | awk '/counter packets/ { for (i = 1; i <= NF; i++) if ($i == "packets") s += $(i + 1) } END { print s + 0 }'
}

run_flood() {
	local nft limit_max
	echo
	echo "=== Scenario flood: hub wan1 (multiwan setup) flooded with handshake initiations"
	"$here/setup-multiwan.sh" >/dev/null || {
		ko "setup failed"
		bench_teardown # leave nothing behind for the next scenario
		return
	}
	nft=$(command -v nft || true)
	ip netns add attacker
	ip -n attacker link set lo up
	ip -n wan1 link add attacker type veth peer name eth0 netns attacker
	ip -n wan1 link set attacker master br0 up
	local i
	for i in $(seq 129 190); do ip -n attacker addr add "100.64.1.$i/24" dev eth0; done
	ip -n attacker link set eth0 up
	taskset -a -p -c "$HUB_CPUS" "$(cat "$STATE/hub-wan1-interguard.pid")" >/dev/null
	FLOOD_CPU=()
	(($(nproc) >= 4)) && FLOOD_CPU=(taskset -c "2-$(($(nproc) - 1))")
	HUB_PUB=$("$IGCTL" show wan1 | awk '/^  public key:/ { print $3; exit }')

	echo "0. 4 BGP sessions with BFD, as in multiwan"
	check "4 sessions Established" wait_until 60 all_up "${MW_PEERS_W1[@]}" "${MW_PEERS_W2[@]}"
	check "BFD up on the 4 sessions" wait_until 30 all_bfd up "${MW_PEERS_W1[@]}" "${MW_PEERS_W2[@]}"

	echo "a. invalid mac1: 200,000 initiations/s for 60 s, from 62 sources"
	flood_run "invalid-mac1" 60 -mode invalid-mac1 -sources "$FLOOD_SOURCES" -rate 200000
	check "every message that reached the hub counted as invalid mac1 (>= 99% of sent - dropped by the kernel)" \
		awk -v d="$D_invalid_mac1_packets_total" -v r="$FLOOD_RECEIVED" 'BEGIN { exit !(r > 0 && d >= 0.99 * r) }'

	echo "b. valid mac1 for 60 s, from 62 sources that answer cookies, at a rate that keeps the hub under load"
	if calibrate_valid; then
		echo "  calibrated: $CAL_RATE initiations/s"
		flood_run "valid-mac1" 60 -mode valid-mac1 -sources "$FLOOD_SOURCES" -rate "$CAL_RATE"
		check "the hub went under load (>= 50 s of 60)" awk -v d="$D_under_load_seconds_total" 'BEGIN { exit !(d >= 50) }'
		check "it sent cookie replies" awk -v d="$D_cookie_replies_sent_total" 'BEGIN { exit !(d > 0) }'
		# While under load, the hub only processes an initiation whose mac2
		# carries a valid cookie and whose source is under its limit (20/s,
		# burst 5): the rest is answered with a cookie or rate limited.
		# Initiations received while under load, at a steady rate:
		#   R_ul = (sent - dropped by the kernel) x (time under load / duration)
		# of which at most 62 x (20 x T_ul + 5) pass the limiter, and one
		# cookie reply per source and cookie lifetime goes out. So rate
		# limited >= 80% of R_ul holds whenever the rate is well above the
		# 1,240/s the sources may pass, and fails if the limiter does not act.
		check "its per-source rate limiter refused >= 80% of what it received while under load" \
			awk -v d="$D_rate_limited_handshakes_total" -v r="$FLOOD_RECEIVED" -v ul="$D_under_load_seconds_total" -v t="$FLOOD_SECS" \
			'BEGIN { rul = r * (ul > t ? t : ul) / t; printf "rate limited %d of %d received under load (%.0f%%)\n", d, rul, 100 * d / rul; exit !(rul > 0 && d >= 0.8 * rul) }'
	fi
	check "ping paris -> lyon still passes" ping_mw

	echo "c. spoofed sources of the WAN subnet (raw socket): valid initiations for 20 s at ${CAL_RATE:-20000}/s,"
	echo "   with the neighbour queue setting of operations.md (without it, the tunnels stall)"
	awk 'index($0, "# /etc/sysctl.d/60-interguard-wan.conf") == 1 { p = 1 } p && /^```/ { exit } p' \
		"$REPO_DIR/docs/operations.md" >"$STATE/60-interguard-wan.conf"
	# -e: the neigh/default entries exist in the host's namespace only.
	check "the sysctl file of operations.md applies (eth-w1)" \
		eval 'in_ns hub sysctl -e -q -p "$STATE/60-interguard-wan.conf" && [[ $(in_ns hub sysctl -n net.ipv4.neigh.eth-w1.unres_qlen_bytes) == 4096 ]]'
	flood_run "spoofed valid-mac1" 20 -mode valid-mac1 -spoof "$FLOOD_SPOOF" -rate "${CAL_RATE:-20000}"
	check "under load, answered with cookies that never come back: nothing rate limited" \
		awk -v u="$D_under_load_seconds_total" -v c="$D_cookie_replies_sent_total" -v r="$D_rate_limited_handshakes_total" \
		'BEGIN { exit !(u > 0 && c > 0 && r == 0) }'

	if [[ -z $nft ]]; then
		echo "  SKIP     nftables recipes (nft not found)"
		bench_teardown
		return
	fi

	echo "d. recipe 2 of operations.md, rate limit on initiations: 200,000/s for 20 s (what the tool sends)"
	nft_recipe interguard-handshake-limit.nft >"$STATE/limit.nft"
	check "the recipe loads (nft -f)" in_ns hub nft -f "$STATE/limit.nft"
	echo "  kernel $(uname -r), $(nft --version)"
	# The bench only (not the recipe): count, per source, the initiations the
	# recipe lets through, in a set after its drop rule.
	in_ns hub nft add set inet interguard_handshake_limit bench_passed_v4 \
		'{ type ipv4_addr; flags dynamic; size 65536; }'
	in_ns hub nft add rule inet interguard_handshake_limit prerouting iifname '"eth-w1"' udp dport 51820 \
		@th,64,32 0x01000000 add @bench_passed_v4 '{ ip saddr counter }'
	flood_run "with the rate limit" 20 -mode invalid-mac1 -sources "$FLOOD_SOURCES" -rate 200000
	passed_per_source
	# What recipe 2 guarantees (operations.md): per source, at most its burst
	# plus its rate times the time the source sends: 10 + 5/s x T, T the
	# flood's real duration (elapsed_seconds of the tool, first to last
	# message), plus 1 s for what the kernel still had queued at the end.
	# (The tool stops at its deadline: the flood that once ran ~50 s on a
	# starved runner, against a bound computed for 20 s, cannot recur.)
	per_source_max=$(awk -v t="$FLOOD_ELAPSED" 'BEGIN { printf "%d", 10 + 5 * (t + 1) }')
	limit_max=$((62 * per_source_max))
	check "the kernel dropped the flood (nft counters >= 95% of it)" \
		awk -v d="$(nft_dropped interguard_handshake_limit)" -v s="$FLOOD_SENT" 'BEGIN { exit !(s > 0 && d >= 0.95 * s) }'
	check "each source got at most burst + rate x duration through (max $PASSED_MAX <= $per_source_max)" \
		test "$PASSED_MAX" -le "$per_source_max"
	check "the hub saw at most what the limit lets through ($D_invalid_mac1_packets_total <= $limit_max)" \
		awk -v d="$D_invalid_mac1_packets_total" -v m="$limit_max" 'BEGIN { exit !(d <= m) }'
	in_ns hub nft delete table inet interguard_handshake_limit

	echo "e. recipe 1 of operations.md, allowlist of the sites: 200,000/s for 20 s (what the tool sends)"
	nft_recipe interguard-allowlist.nft >"$STATE/allowlist.nft"
	check "the recipe loads (nft -f)" in_ns hub nft -f "$STATE/allowlist.nft"
	flood_run "with the allowlist" 20 -mode invalid-mac1 -sources "$FLOOD_SOURCES" -rate 200000
	check "the kernel dropped the whole flood (nft counters)" \
		awk -v d="$(nft_dropped interguard_allowlist)" -v s="$FLOOD_SENT" 'BEGIN { exit !(s > 0 && d >= s) }'
	check "nothing of it reached the hub (invalid mac1 +0)" awk -v d="$D_invalid_mac1_packets_total" 'BEGIN { exit !(d == 0) }'
	check "the sites still get through (BFD up on WAN 1)" all_bfd up "${MW_PEERS_W1[@]}"
	in_ns hub nft delete table inet interguard_allowlist

	bench_teardown
}

for s in "${scenarios[@]}"; do
	case $s in
	multiwan) run_multiwan ;;
	flood) run_flood ;;
	mesh | mesh-unnumbered) run_mesh "$s" ;;
	*) run_scenario "$s" ;;
	esac
done

# The logs belong to the user who ran sudo, so that they can read them
# (and CI can upload them).
if [[ -n ${SUDO_UID:-} ]]; then
	chown -R "$SUDO_UID:${SUDO_GID:-$SUDO_UID}" "$LOG_DIR" 2>/dev/null || true
fi

echo
echo "$PASSED OK, $FAILED ÉCHEC. Logs: $LOG_DIR"
((FAILED == 0))

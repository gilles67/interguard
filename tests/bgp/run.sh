#!/bin/bash
# SPDX-License-Identifier: MIT
#
# Copyright (C) 2026 gilles67.
#
# Usage: tests/bgp/run.sh [--scenario default|vrf|multiwan|all] [--shell]
#
# Builds the BGP bench (setup.sh), checks it, and tears it down (teardown.sh),
# for each scenario:
#   default  peer interfaces and BGP in the hub's default VRF
#   vrf      peer interfaces in VRF vrf-core on the hub, BGP in that VRF
#   multiwan two hubs, one per WAN VRF, each site reachable over both WANs
#            (examples/multi-wan); see run_multiwan for its checks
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
scenarios=(default vrf multiwan)
shell=false
while (($#)); do
	case "$1" in
	--scenario)
		case "${2:-}" in
		default | vrf | multiwan) scenarios=("$2") ;;
		all) scenarios=(default vrf multiwan) ;;
		*) die "--scenario takes default, vrf, multiwan or all" ;;
		esac
		shift 2
		;;
	--shell)
		shell=true
		shift
		;;
	*) die "usage: $0 [--scenario default|vrf|multiwan|all] [--shell]" ;;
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

trap '"$here/teardown.sh" >/dev/null 2>&1' EXIT

# --- shell mode -----------------------------------------------------------------

if $shell; then
	scenario=${scenarios[0]}
	case $scenario in
	vrf) "$here/setup.sh" --vrf || exit 1 ;;
	multiwan) "$here/setup-multiwan.sh" || exit 1 ;;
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
			return
		}
	else
		VRF=""
		echo "=== Scenario default: peer interfaces and BGP in the hub's default VRF"
		"$here/setup.sh" >/dev/null || {
			ko "setup failed"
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

	"$here/teardown.sh"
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

	"$here/teardown.sh"
}

for s in "${scenarios[@]}"; do
	if [[ $s == multiwan ]]; then
		run_multiwan
	else
		run_scenario "$s"
	fi
done

echo
echo "$PASSED OK, $FAILED ÉCHEC. Logs: $LOG_DIR"
((FAILED == 0))

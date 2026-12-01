#!/bin/bash
# SPDX-License-Identifier: MIT
#
# Copyright (C) 2026 gilles67.
#
# Usage: tests/bgp/run.sh [--scenario default|vrf|all] [--shell]
#
# Builds the BGP bench (setup.sh), checks it, and tears it down (teardown.sh),
# for each scenario:
#   default  peer interfaces and BGP in the hub's default VRF
#   vrf      peer interfaces in VRF vrf-core on the hub, BGP in that VRF
#
# Checks, each reported as [OK] or [ÉCHEC]:
#   a. both BGP sessions reach Established (with BFD up);
#   b. site1 reaches site2's loopback through the hub;
#   c. after killing site1's wireguard-go: ig-site1 loses carrier, BFD then
#      BGP go down and site1's route disappears, each within its expected delay;
#   d. after restarting it: everything comes back.
#
# --shell builds the bench and opens a shell in it instead of running the
# checks; the bench is torn down when the shell exits.
#
# Needs FRR (bgpd, bfdd), wg, Go (or prebuilt INTERGUARD and WIREGUARD_GO).
# Runs as a normal user if user namespaces are enabled; nothing on the host
# changes (see env.sh). Exit code 0 if every check passed.

set -u
here=$(cd "$(dirname "$0")" && pwd)
source "$here/lib.sh"

args=("$@") # the loop below consumes them; env.sh needs them again
scenarios=(default vrf)
shell=false
while (($#)); do
	case "$1" in
	--scenario)
		case "${2:-}" in
		default | vrf) scenarios=("$2") ;;
		all) scenarios=(default vrf) ;;
		*) die "--scenario takes default, vrf or all" ;;
		esac
		shift 2
		;;
	--shell)
		shell=true
		shift
		;;
	*) die "usage: $0 [--scenario default|vrf|all] [--shell]" ;;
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
	"$here/setup.sh" $([[ $scenario == vrf ]] && echo --vrf) || exit 1
	cat <<EOF

You are in the bench. Examples:
  ip netns exec hub vtysh -N hub        FRR shell of the hub (site1, site2 likewise)
  ip -n hub link show                   the hub's interfaces (ig-site1, ig-site2)
  $INTERGUARD status hub
  ip netns exec site1 ping -I 192.168.1.1 192.168.2.1
  kill \$(cat $STATE/site1-wireguard-go.pid)   cut site1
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

	"$here/teardown.sh"
}

for s in "${scenarios[@]}"; do
	run_scenario "$s"
done

echo
echo "$PASSED OK, $FAILED ÉCHEC. Logs: $LOG_DIR"
((FAILED == 0))

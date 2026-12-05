#!/bin/bash
# SPDX-License-Identifier: MIT
#
# Copyright (C) 2026 gilles67.
#
# Usage: tests/bgp/env.sh tests/bgp/setup-mesh.sh [--unnumbered]
#
# Builds the mesh bench from examples/mesh/ as it is: three InterGuard routers,
# each with two WANs, BGP and BFD on all 24 tunnels.
#
#                       internet (routes between the two ISPs)
#           br-w1 192.0.2.254/24 (ISP A)      br-w2 198.51.100.254/24 (ISP B)
#            /          |          \            /          |          \
#       eth-w1       eth-w1      eth-w1     eth-w2      eth-w2      eth-w2
#     paris .1      lyon .2    nantes .3   paris .1    lyon .2    nantes .3
#
#   paris, lyon, nantes  one namespace per router: vrf-wan1, vrf-wan2 and
#          vrf-core as in common/networkd/*.netdev, eth-w1/eth-w2 with the
#          addresses and gateways of common/networkd/20-eth-w*.network, the
#          sysctls of common/sysctl.d/, two hubs ROUTER-wan1 and ROUTER-wan2
#          (ROUTER/wanN.conf, .key, .env), FRR with ROUTER/frr.conf
#          (with --unnumbered: wanN-unnumbered.conf, frr-unnumbered.conf)
#   lan-paris, lan-lyon, lan-nantes  a host on each router's LAN (eth-lan in
#          vrf-core, 192.168.N.1/24, as in 20-eth-lan.network), at .10
#
# What the bench changes from the example, and why (nothing else):
#   - hub names: wan1 -> paris-wan1 and so on (config, key file name and the
#     PrivateKeyFile line): the six hubs share one socket and lock directory;
#   - the uplinks are veths to the internet namespace, not real NICs.
# The WAN addresses of the example (192.0.2.0/24, 198.51.100.0/24) are
# documentation ranges: the bench uses them as they are.
#
# As root, the hubs start with ip vrf exec, as interguard@.service does with
# WAN_VRF; otherwise the bench build binds their sockets to the WAN VRF
# (conn/bindtodevice_bench.go), which has the same effect.

set -eu
source "$(dirname "$0")/lib.sh"
require_bench

MESH=$REPO_DIR/examples/mesh
NETWORKD=$MESH/common/networkd
frr_file=frr.conf
hub_suffix=""
scenario=mesh
if [[ ${1:-} == --unnumbered ]]; then
	# The BGP unnumbered variant of the example: hubs without tunnel
	# addresses, sessions on the interfaces.
	frr_file=frr-unnumbered.conf
	hub_suffix=-unnumbered
	scenario=mesh-unnumbered
fi

build_binaries
mkdir -p "$STATE/logs" "$STATE/interguard"
echo "$scenario" >"$STATE/scenario"

# --- the plan, read from the example's network files ------------------------------

# netdev_table NAME: the routing table of VRF NAME (common/networkd/*.netdev).
netdev_table() {
	awk -v name="$1" -F= '$1 == "Name" { n = $2 } $1 == "Table" && n == name { print $2 }' "$NETWORKD"/*.netdev
}
# network_value FILE KEY: KEY= of a .network file (paris's values).
network_value() { awk -F= -v k="$2" '$1 == k { print $2; exit }' "$NETWORKD/$1"; }
# network_addr FILE ROUTER: the Address= of ROUTER in FILE: paris's in the
# file, the others' in its comment ("lyon Address=192.0.2.2/24 ...").
network_addr() {
	if [[ $2 == paris ]]; then
		network_value "$1" Address
	else
		grep -o "$2 *Address=[0-9./]*" "$NETWORKD/$1" | sed 's/.*Address=//'
	fi
}

for vrf in vrf-core vrf-wan1 vrf-wan2; do
	[[ -n $(netdev_table "$vrf") ]] || die "no table for $vrf in $NETWORKD"
done

# --- namespaces -----------------------------------------------------------------

ip netns add internet
ip -n internet link set lo up
in_ns internet sysctl -qw net.ipv4.ip_forward=1
for w in 1 2; do
	gw=$(network_value "20-eth-w$w.network" Gateway)
	prefix_len=$(network_addr "20-eth-w$w.network" paris | cut -d/ -f2)
	ip -n internet link add "br-w$w" type bridge
	ip -n internet addr add "$gw/$prefix_len" dev "br-w$w"
	ip -n internet link set "br-w$w" up
done

for r in "${MESH_ROUTERS[@]}"; do
	ip netns add "$r"
	ip -n "$r" link set lo up
	for vrf in vrf-core vrf-wan1 vrf-wan2; do
		ip -n "$r" link add "$vrf" type vrf table "$(netdev_table "$vrf")"
		ip -n "$r" link set "$vrf" up
	done
	for w in 1 2; do
		ip -n internet link add "$r-w$w" type veth peer name "eth-w$w" netns "$r"
		ip -n internet link set "$r-w$w" master "br-w$w" up
		ip -n "$r" link set "eth-w$w" master "vrf-wan$w"
		ip -n "$r" addr add "$(network_addr "20-eth-w$w.network" "$r")" dev "eth-w$w"
		ip -n "$r" link set "eth-w$w" up
		ip -n "$r" route add default via "$(network_value "20-eth-w$w.network" Gateway)" vrf "vrf-wan$w"
	done
	# After the uplinks: the file sets values of eth-w1 and eth-w2. -e: its
	# neigh/default lines exist in the host's namespace only.
	in_ns "$r" sysctl -e -q -p "$MESH/common/sysctl.d/90-interguard-mesh.conf" >/dev/null

	# The LAN: eth-lan in vrf-core, and a host on it.
	lan=$(network_addr 20-eth-lan.network "$r")
	ip netns add "lan-$r"
	ip -n "lan-$r" link set lo up
	ip -n "$r" link add eth-lan type veth peer name eth0 netns "lan-$r"
	ip -n "$r" link set eth-lan master vrf-core
	ip -n "$r" addr add "$lan" dev eth-lan
	ip -n "$r" link set eth-lan up
	ip -n "lan-$r" addr add "${lan%.*}.10/${lan#*/}" dev eth0
	ip -n "lan-$r" link set eth0 up
	ip -n "lan-$r" route add default via "${lan%/*}"
done

# --- hubs: the example's configs, renamed ------------------------------------------

for r in "${MESH_ROUTERS[@]}"; do
	for w in 1 2; do
		hub=$r-wan$w
		(umask 077 && cp "$MESH/$r/wan$w.key" "$STATE/interguard/$hub.key")
		sed "s/^PrivateKeyFile = wan$w\.key$/PrivateKeyFile = $hub.key/" "$MESH/$r/wan$w$hub_suffix.conf" >"$STATE/interguard/$hub.conf"
		chmod 600 "$STATE/interguard/$hub.conf"
		grep -q "^PrivateKeyFile = $hub.key$" "$STATE/interguard/$hub.conf" ||
			die "$MESH/$r/wan$w$hub_suffix.conf: no PrivateKeyFile = wan$w.key line to rename"
		# (It warns that the bench's key files are outside /etc/interguard.)
		"$INTERGUARD" check "$STATE/interguard/$hub.conf" >/dev/null 2>&1 ||
			die "$MESH/$r/wan$w$hub_suffix.conf: interguard check fails"
		start_mesh_hub "$r" "$w"
	done
done
for r in "${MESH_ROUTERS[@]}"; do
	for iface in $(mesh_ifaces "$r"); do
		wait_until 5 eval "ip -n $r link show $iface >/dev/null 2>&1" ||
			die "$r: no interface $iface, see $STATE/logs/$r-wan*-interguard.log"
	done
done

# --- FRR: the example's configs, as they are -----------------------------------------

for r in "${MESH_ROUTERS[@]}"; do
	frr_start "$r" "$MESH/$r/$frr_file"
done
echo "$frr_file" >"$STATE/mesh-frr"

if [[ $IG_BENCH_REAL_ROOT == 1 ]]; then
	echo "Bench ready (scenario: $scenario, hubs started with ip vrf exec)."
else
	echo "Bench ready (scenario: $scenario, hubs bound to their WAN VRF by the bench build)."
fi

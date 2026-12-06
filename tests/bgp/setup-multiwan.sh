#!/bin/bash
# SPDX-License-Identifier: MIT
#
# Copyright (C) 2026 gilles67.
#
# Usage: tests/bgp/env.sh tests/bgp/setup-multiwan.sh
#
# Builds the multi-WAN bench, the setup of examples/multi-wan:
#
#          wan1 (bridge, 100.64.1.0/24)              wan2 (bridge, 100.64.2.0/24)
#         /             |              \           /             |              \
#     paris      hub eth-w1 .1        lyon     paris      hub eth-w2 .1        lyon
#      .11       in vrf-wan1           .12      .11       in vrf-wan2           .12
#
#   hub    two InterGuard hubs, one per WAN VRF, same port 51820:
#          wan1 -> w1-paris 10.255.1.0/31, w1-lyon 10.255.1.2/31
#          wan2 -> w2-paris 10.255.2.0/31, w2-lyon 10.255.2.2/31
#          all in vrf-core, where FRR runs examples/multi-wan/frr-hub.conf
#   paris  wireguard-go paris-w1 (port 51821) and paris-w2 (51822), lo0
#          192.168.1.1/24, FRR examples/multi-wan/frr-paris.conf
#   lyon   the same with .3 addresses, 192.168.2.1/24, frr-lyon.conf
#
# The hub's default VRF has no route to either WAN: the hubs only reach the
# sites if their UDP sockets are bound to their WAN VRF. As root, the hubs
# start with `ip vrf exec`; otherwise, whose cgroup BPF program needs real
# root, the bench build of interguard binds them with SO_BINDTODEVICE, which
# has the same effect (conn/bindtodevice_bench.go).

set -eu
source "$(dirname "$0")/lib.sh"
require_bench

EXAMPLES=$REPO_DIR/examples/multi-wan
SITES=(paris lyon)

build_binaries
mkdir -p "$STATE/logs"
echo multiwan >"$STATE/scenario"

# --- namespaces and the two "Internets" -------------------------------------------

for ns in wan1 wan2 hub "${SITES[@]}"; do
	ip netns add "$ns"
	ip -n "$ns" link set lo up
done

for w in 1 2; do
	ip -n "wan$w" link add br0 type bridge
	ip -n "wan$w" link set br0 up
	ip -n "wan$w" link add hub type veth peer name "eth-w$w" netns hub
	ip -n "wan$w" link set hub master br0 up
	i=10
	for site in "${SITES[@]}"; do
		i=$((i + 1))
		ip -n "wan$w" link add "$site" type veth peer name "eth-w$w" netns "$site"
		ip -n "wan$w" link set "$site" master br0 up
		ip -n "$site" addr add "100.64.$w.$i/24" dev "eth-w$w"
		ip -n "$site" link set "eth-w$w" up
	done
done

# Hub: each WAN in its VRF, the overlay in vrf-core.
for w in 1 2; do
	ip -n hub link add "vrf-wan$w" type vrf table $((100 + w))
	ip -n hub link set "vrf-wan$w" up
	ip -n hub link set "eth-w$w" master "vrf-wan$w"
	ip -n hub addr add "100.64.$w.1/24" dev "eth-w$w"
	ip -n hub link set "eth-w$w" up
done
ip -n hub link add vrf-core type vrf table 100
ip -n hub link set vrf-core up
in_ns hub sysctl -qw net.ipv4.ip_forward=1

# Site loopbacks, announced in BGP.
n=0
for site in "${SITES[@]}"; do
	n=$((n + 1))
	ip -n "$site" link add lo0 type dummy
	ip -n "$site" addr add "192.168.$n.1/24" dev lo0
	ip -n "$site" link set lo0 up
done

# --- keys -------------------------------------------------------------------------------

(
	umask 077
	# The hubs' keys with igctl, the sites' (standard WireGuard) with wg.
	for name in wan1 wan2; do
		"$IGCTL" genkey >"$STATE/$name.key"
		"$IGCTL" pubkey <"$STATE/$name.key" >"$STATE/$name.pub"
	done
	for name in paris-w1 paris-w2 lyon-w1 lyon-w2; do
		wg genkey >"$STATE/$name.key"
		wg pubkey <"$STATE/$name.key" >"$STATE/$name.pub"
	done
)

# --- InterGuard: one hub per WAN ---------------------------------------------------------

mkdir -p "$STATE/interguard"
for w in 1 2; do
	# As in examples/multi-wan: the key in wanN.key next to the config, and
	# vrf-core inherited by every interface from OverlayVRF.
	(umask 077 && cp "$STATE/wan$w.key" "$STATE/interguard/wan$w.key")
	{
		cat <<EOF
[Hub]
PrivateKeyFile = wan$w.key
ListenPort = 51820
Prefix = w$w-
OverlayVRF = vrf-core
EOF
		n=0
		for site in "${SITES[@]}"; do
			n=$((n + 1))
			cat <<EOF

[Peer]
PublicKey = $(cat "$STATE/$site-w$w.pub")
Endpoint = 100.64.$w.$((10 + n)):$((51820 + w))
PersistentKeepalive = $KEEPALIVE
DeadTimeout = $DEAD_TIMEOUT
Interface = $site
Address = 10.255.$w.$((2 * n - 2))/31
EOF
		done
	} >"$STATE/interguard/wan$w.conf"
	chmod 600 "$STATE/interguard/wan$w.conf"
	"$INTERGUARD" check "$STATE/interguard/wan$w.conf" >>"$STATE/logs/check.log" 2>&1 ||
		die "interguard check failed, see $STATE/logs/check.log" # warns about key files outside /etc/interguard: expected here

	if [[ ${IG_BENCH_REAL_ROOT:-} == 1 ]]; then
		vrf_exec=(ip vrf exec "vrf-wan$w")
		bind_device=""
	else
		vrf_exec=()
		bind_device=vrf-wan$w
	fi
	INTERGUARD_CONFIG_DIR=$STATE/interguard LOG_LEVEL=verbose \
		INTERGUARD_BENCH_BIND_DEVICE=$bind_device \
		ip netns exec hub "${vrf_exec[@]}" "$INTERGUARD" -f "wan$w" \
		>>"$STATE/logs/hub-wan$w-interguard.log" 2>&1 &
	echo $! >"$STATE/hub-wan$w-interguard.pid"
done
for w in 1 2; do
	for site in "${SITES[@]}"; do
		wait_until 5 eval "ip -n hub link show w$w-$site >/dev/null 2>&1" ||
			die "hub wan$w did not create w$w-$site, see $STATE/logs/hub-wan$w-interguard.log"
	done
done

# --- sites: one standard wireguard-go interface per hub ------------------------------------

n=0
for site in "${SITES[@]}"; do
	n=$((n + 1))
	for w in 1 2; do
		wg_start "$site" "$site-w$w" "$STATE/$site-w$w.key" $((51820 + w)) \
			"$STATE/wan$w.pub" "100.64.$w.1:51820" "10.255.$w.$((2 * n - 1))/31"
	done
done

# --- FRR: the example configs, as they are ----------------------------------------------------

frr_start hub "$EXAMPLES/frr-hub.conf"
frr_start paris "$EXAMPLES/frr-paris.conf"
frr_start lyon "$EXAMPLES/frr-lyon.conf"

if [[ ${IG_BENCH_REAL_ROOT:-} == 1 ]]; then
	echo "Bench ready (scenario: multiwan, hubs started with ip vrf exec)."
else
	echo "Bench ready (scenario: multiwan, hubs bound to their WAN VRF by the bench build)."
fi

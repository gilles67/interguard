#!/bin/bash
# SPDX-License-Identifier: MIT
#
# Copyright (C) 2026 gilles67.
#
# Usage: tests/bgp/env.sh tests/bgp/setup.sh [--vrf]
#
# Builds the BGP bench (see lib.sh for the topology): four network namespaces,
# an InterGuard hub with two peers, two standard wireguard-go sites, and FRR
# (bgpd + bfdd) in hub, site1 and site2. With --vrf, the hub's peer interfaces
# go into VRF vrf-core and the hub runs BGP in that VRF.
#
# Run inside the bench environment (env.sh); run.sh does it for you.

set -eu
source "$(dirname "$0")/lib.sh"
require_bench

vrf=""
case "${1:-}" in
"") ;;
--vrf) vrf=vrf-core ;;
*) die "usage: $0 [--vrf]" ;;
esac

build_binaries
mkdir -p "$STATE/logs"
echo "${vrf:-default}" >"$STATE/scenario"

# --- namespaces and the "Internet" ----------------------------------------------

for ns in "${NAMESPACES[@]}"; do
	ip netns add "$ns"
	ip -n "$ns" link set lo up
done

ip -n wan link add br0 type bridge
ip -n wan link set br0 up
for ns in hub site1 site2; do
	ip -n wan link add "$ns" type veth peer name eth0 netns "$ns"
	ip -n wan link set "$ns" master br0 up
	ip -n "$ns" link set eth0 up
done
ip -n hub addr add 100.64.0.1/24 dev eth0
ip -n site1 addr add 100.64.0.11/24 dev eth0
ip -n site2 addr add 100.64.0.12/24 dev eth0

# The hub routes between sites.
in_ns hub sysctl -qw net.ipv4.ip_forward=1

# Site loopbacks, announced in BGP.
for n in 1 2; do
	ip -n "site$n" link add lo0 type dummy
	ip -n "site$n" addr add "192.168.$n.1/24" dev lo0
	ip -n "site$n" link set lo0 up
done

# --- keys -------------------------------------------------------------------------

(
	umask 077
	# The hub's keys with igctl, the sites' (standard WireGuard) with wg.
	"$IGCTL" genkey >"$STATE/hub.key"
	"$IGCTL" pubkey <"$STATE/hub.key" >"$STATE/hub.pub"
	for name in site1 site2; do
		wg genkey >"$STATE/$name.key"
		wg pubkey <"$STATE/$name.key" >"$STATE/$name.pub"
	done
)

# --- InterGuard hub -----------------------------------------------------------------

if [[ -n $vrf ]]; then
	ip -n hub link add "$vrf" type vrf table 100
	ip -n hub link set "$vrf" up
fi

mkdir -p "$STATE/interguard"
{
	cat <<EOF
[Hub]
PrivateKey = $(cat "$STATE/hub.key")
ListenPort = 51820
Prefix = ig-
EOF
	for n in 1 2; do
		cat <<EOF

[Peer]
PublicKey = $(cat "$STATE/site$n.pub")
Endpoint = 100.64.0.$((10 + n)):51820
PersistentKeepalive = $KEEPALIVE
DeadTimeout = $DEAD_TIMEOUT
Interface = site$n
Address = $(hub_ip "$n")/31
EOF
		[[ -n $vrf ]] && echo "VRF = $vrf"
	done
} >"$STATE/interguard/hub.conf"
chmod 600 "$STATE/interguard/hub.conf" # it holds the private key
"$INTERGUARD" check "$STATE/interguard/hub.conf" >>"$STATE/logs/check.log" 2>&1 ||
	die "interguard check failed, see $STATE/logs/check.log" # warns about key files outside /etc/interguard: expected here

INTERGUARD_CONFIG_DIR=$STATE/interguard LOG_LEVEL=verbose \
	ip netns exec hub "$INTERGUARD" -f hub >>"$STATE/logs/hub-interguard.log" 2>&1 &
echo $! >"$STATE/hub-interguard.pid"
wait_until 5 eval 'ip -n hub link show ig-site1 && ip -n hub link show ig-site2' >/dev/null 2>&1 ||
	die "hub: InterGuard did not create its interfaces, see $STATE/logs/hub-interguard.log"

# --- sites ---------------------------------------------------------------------------

for n in 1 2; do
	site_wg_start "$n"
done

# --- FRR -------------------------------------------------------------------------------

frr_start hub "hub${vrf:+-vrf}"
frr_start site1 site1
frr_start site2 site2

echo "Bench ready (scenario: ${vrf:-default VRF})."

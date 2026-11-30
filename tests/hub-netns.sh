#!/bin/bash
# SPDX-License-Identifier: MIT
#
# Copyright (C) 2026 gilles67.
#
# End-to-end test of an InterGuard hub against two standard wireguard-go peers,
# each in its own network namespace:
#
#   ns a: wireguard-go (wga)                 ns b: wireguard-go (wgb)
#     192.168.10.2/30, fe80::2/64              192.168.20.2/30, fe80::2/64
#           | veth 10.0.1.0/24                       | veth 10.0.2.0/24
#           +--------- ns hub: interguard -----------+
#               t-a: 192.168.10.1/30, fe80::1/64, source filter (AllowedIPs)
#               t-b: 192.168.20.1/30, fe80::1/64, in VRF vrf-core
#
# Both tunnels use the same link-local addresses: only per-peer interfaces
# make that possible.
#
# Usage: tests/hub-netns.sh [INTERGUARD [WIREGUARD-GO]]
#
# Without arguments, interguard is built from this tree and wireguard-go from
# the upstream/master branch (git remote "upstream"). Needs Go, wg (from
# wireguard-tools), ip and ping. Run as root, or as a normal user if user
# namespaces are enabled: the script then re-executes itself with
# `unshare -Urnm`, so nothing on the host is touched.

set -eu
umask 077 # keys are written to the temporary directory

if [[ $(id -u) != 0 ]]; then
	IG_TEST_UNSHARED=1 exec unshare -Urnm --propagation private "$0" "$@"
fi

repo=$(cd "$(dirname "$0")/.." && pwd)
tmp=$(mktemp -d)
pids=()
suffix=$$
nsh=ig-hub-$suffix
nsa=ig-a-$suffix
nsb=ig-b-$suffix
hub=ighub$suffix
ok=0
failed=0

cleanup() {
	set +e
	for pid in "${pids[@]}"; do
		kill "$pid" 2>/dev/null
	done
	wait 2>/dev/null
	for ns in "$nsh" "$nsa" "$nsb"; do
		ip netns del "$ns" 2>/dev/null
	done
	rm -rf "$tmp"
}
trap cleanup EXIT

pass() { echo "PASS: $*"; ok=$((ok + 1)); }
fail() { echo "FAIL: $*"; failed=$((failed + 1)); }
check() { # check DESCRIPTION COMMAND...
	local what=$1
	shift
	if "$@" >"$tmp/last.out" 2>&1; then pass "$what"; else fail "$what"; sed 's/^/    /' "$tmp/last.out"; fi
}
check_not() { # check_not DESCRIPTION COMMAND...
	local what=$1
	shift
	if "$@" >"$tmp/last.out" 2>&1; then fail "$what"; sed 's/^/    /' "$tmp/last.out"; else pass "$what"; fi
}
nh() { ip netns exec "$nsh" "$@"; }
na() { ip netns exec "$nsa" "$@"; }
nb() { ip netns exec "$nsb" "$@"; }
# Programs, not functions: ip netns exec cannot run shell functions.
ping4="ping -4 -c 3 -i 0.2 -W 2"
ping6="ping -6 -c 3 -i 0.2 -W 2"
link_exists() { nh ip link show "$1" >/dev/null 2>&1; }
wait_for() { # wait_for COMMAND...: up to 5 s
	for _ in $(seq 50); do
		"$@" && return 0
		sleep 0.1
	done
	return 1
}

# In a user namespace, /run belongs to the real root: use a private one
# (the mount namespace is private, so the host does not see it).
if [[ ${IG_TEST_UNSHARED:-} == 1 ]]; then
	mount -t tmpfs none /run
fi
mkdir -p /run/netns /run/wireguard

# --- binaries -----------------------------------------------------------------

interguard=${1:-}
wggo=${2:-}
if [[ -z $interguard ]]; then
	echo "Building interguard..."
	(cd "$repo" && go build -o "$tmp/interguard" .)
	interguard=$tmp/interguard
fi
if [[ -z $wggo ]]; then
	echo "Building upstream wireguard-go..."
	mkdir "$tmp/upstream"
	git -C "$repo" archive upstream/master | tar -x -C "$tmp/upstream"
	(cd "$tmp/upstream" && go build -o "$tmp/wireguard-go" .)
	wggo=$tmp/wireguard-go
fi

# --- underlay -----------------------------------------------------------------

for ns in "$nsh" "$nsa" "$nsb"; do
	ip netns add "$ns"
	ip -n "$ns" link set lo up
done
ip -n "$nsh" link add ul-a type veth peer name ul netns "$nsa"
ip -n "$nsh" link add ul-b type veth peer name ul netns "$nsb"
ip -n "$nsh" addr add 10.0.1.1/24 dev ul-a
ip -n "$nsh" addr add 10.0.2.1/24 dev ul-b
ip -n "$nsa" addr add 10.0.1.2/24 dev ul
ip -n "$nsb" addr add 10.0.2.2/24 dev ul
ip -n "$nsh" link set ul-a up
ip -n "$nsh" link set ul-b up
ip -n "$nsa" link set ul up
ip -n "$nsb" link set ul up
ip -n "$nsh" link add vrf-core type vrf table 100
ip -n "$nsh" link set vrf-core up

# --- keys ---------------------------------------------------------------------

for k in hub a b; do
	wg genkey >"$tmp/$k.key"
	wg pubkey <"$tmp/$k.key" >"$tmp/$k.pub"
done

# --- InterGuard hub -------------------------------------------------------------

mkdir "$tmp/conf"
cat >"$tmp/conf/$hub.conf" <<EOF
[Hub]
PrivateKey = $(cat "$tmp/hub.key")
ListenPort = 51820
Prefix = t-

[Peer]
PublicKey = $(cat "$tmp/a.pub")
Endpoint = 10.0.1.2:51820
Interface = a
Address = 192.168.10.1/30, fe80::1/64
AllowedIPs = 192.168.10.2/32, fe80::/64

[Peer]
PublicKey = $(cat "$tmp/b.pub")
Endpoint = 10.0.2.2:51820
Interface = b
Address = 192.168.20.1/30, fe80::1/64
VRF = vrf-core
EOF
"$interguard" check "$tmp/conf/$hub.conf" >/dev/null

INTERGUARD_CONFIG_DIR=$tmp/conf LOG_LEVEL=verbose \
	ip netns exec "$nsh" "$interguard" -f "$hub" >"$tmp/hub.log" 2>&1 &
pids+=($!)
hub_pid=$!

# --- standard wireguard-go peers ----------------------------------------------

start_peer() { # start_peer NS NAME KEY ADDR4 HUB-ENDPOINT
	local ns=$1 name=$2 key=$3 addr=$4 endpoint=$5
	LOG_LEVEL=verbose ip netns exec "$ns" "$wggo" -f "$name" >"$tmp/$name.log" 2>&1 &
	pids+=($!)
	wait_for test -S "/run/wireguard/$name.sock"
	wg set "$name" private-key "$key" listen-port 51820 \
		peer "$(cat "$tmp/hub.pub")" endpoint "$endpoint" allowed-ips 0.0.0.0/0,::/0
	ip -n "$ns" addr add "$addr" dev "$name"
	ip -n "$ns" addr add fe80::2/64 dev "$name" nodad
	ip -n "$ns" link set "$name" up
}
start_peer "$nsa" wga "$tmp/a.key" 192.168.10.2/30 10.0.1.1:51820
start_peer "$nsb" wgb "$tmp/b.key" 192.168.20.2/30 10.0.2.1:51820

# --- tests ----------------------------------------------------------------------

echo
check "hub created t-a and t-b" wait_for eval 'link_exists t-a && link_exists t-b'
check "t-b is in VRF vrf-core" sh -c "ip -n $nsh -d link show t-b | grep -q 'vrf_slave table 100'"
check "t-a has MTU 1420" sh -c "ip -n $nsh link show t-a | grep -q 'mtu 1420'"

check "IPv4 hub -> a over t-a" nh $ping4 192.168.10.2
check "IPv4 hub -> b over t-b (VRF)" nh $ping4 -I vrf-core 192.168.20.2
check "IPv4 a -> hub" na $ping4 192.168.10.1
check "IPv4 b -> hub" nb $ping4 192.168.20.1
check "IPv6 link-local hub -> a (fe80::2%t-a)" nh $ping6 fe80::2%t-a
check "IPv6 link-local hub -> b (fe80::2%t-b, same address)" nh $ping6 fe80::2%t-b
check "IPv6 link-local a -> hub" na $ping6 fe80::1%wga
check "IPv6 link-local b -> hub" nb $ping6 fe80::1%wgb

# Source filter: a has AllowedIPs, b has none. Both peers send from an extra
# address that the hub routes back through their interface.
na ip addr add 10.99.0.1/32 dev wga
nb ip addr add 10.99.0.2/32 dev wgb
nh ip route add 10.99.0.1/32 dev t-a
nh ip route add 10.99.0.2/32 dev t-b vrf vrf-core
check "no filter on b: any source accepted" nb $ping4 -I 10.99.0.2 192.168.20.1
check_not "filter on a: source 10.99.0.1 dropped" na $ping4 -I 10.99.0.1 192.168.10.1
check "filter on a: drop logged by the hub" grep -q "disallowed source address" "$tmp/hub.log"

# Removing a peer deletes its interface only.
wg set "$hub" peer "$(cat "$tmp/a.pub")" remove
check "removing peer a deletes t-a" wait_for eval '! link_exists t-a'
check "t-b still works" nh $ping4 -I vrf-core 192.168.20.2

# Stopping the hub deletes the remaining interfaces.
kill "$hub_pid"
wait "$hub_pid" || true
check "stopping the hub deletes t-b" wait_for eval '! link_exists t-b'

echo
echo "$ok passed, $failed failed"
if ((failed > 0)); then
	echo "--- hub log (last 30 lines) ---"
	tail -30 "$tmp/hub.log"
	exit 1
fi

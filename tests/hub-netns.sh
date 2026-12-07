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
#               t-a: 192.168.10.1/30, fe80::1/64, VRF = off, preshared key
#               t-b: 192.168.20.1/30, fe80::1/64, in vrf-core (from OverlayVRF)
#
# The hub reads its private key and a's preshared key from files
# (PrivateKeyFile, PresharedKeyFile). The hub's keys come from igctl genkey /
# pubkey, cross-checked with wg; the sites, standard WireGuard, use wg.
#
# Outside changes: t-a deleted, set down, an address removed; vrf-core
# deleted and created again; a second hub started before its VRF exists.
#
# A third site, d (ns d, veth 10.0.4.0/24), is not in the config file: igctl
# adds it live, changes its address and removes it; then a reload brings the
# hub back to the file.
#
# igctl exporter runs in the hub's namespace from the start; its metrics are
# scraped once t-a went up, down (link cut) and up again, then after traffic
# and crafted handshake messages with an invalid mac1.
#
# Both tunnels use the same link-local addresses: only per-peer interfaces
# make that possible.
#
# Carrier: t-a and t-b have no carrier until their handshake. All sides send
# keepalives every second; a has DeadTimeout = 3, so when its underlay link is
# cut, t-a must lose carrier between 2 s (the last keepalive may predate the cut
# by up to 1 s) and 5 s (3 s, plus 1 s between checks, plus up to 1 s for the
# kernel to publish it), with 0.5 s of slack for scheduling, and get it back
# when the link returns.
#
# Endpoints given by host name are resolved by the hub and re-resolved when
# the name changes: /etc/hosts and /etc/resolv.conf are replaced for that,
# so this part only runs in the script's own user and mount namespace.
#
# Any source address is accepted from a peer. The anti-spoofing recipe of
# docs/operations.md (nftables) is then tested on t-b, if nft is installed.
#
# Security section: modes and owners of the UAPI socket and of
# /run/interguard, a non-root user refused by the socket (as root, or with
# subordinate IDs in /etc/subuid), and the anti-spoofing recipe, loaded from
# docs/operations.md as it is written.
#
# Usage: tests/hub-netns.sh [INTERGUARD [WIREGUARD-GO [IGCTL]]]
#
# IG_TEST_LOGS=DIR keeps the logs (hub, peers, exporter) and the state of the
# namespaces in DIR, for CI to keep them when a check fails.
#
# Without arguments, interguard and igctl are built from this tree and wireguard-go from
# the upstream/master branch (git remote "upstream"). Needs Go, wg (from
# wireguard-tools), ip, ping, and socat or python3 (to talk to the UAPI
# socket), curl or python3 (to scrape the exporter); nft (nftables) is optional. Run as root, or as a normal user if user
# namespaces are enabled: the script then re-executes itself with
# `unshare -Urnm`, so nothing on the host is touched.

set -eu
umask 077 # keys are written to the temporary directory

if [[ $(id -u) != 0 ]]; then
	# With subordinate IDs (/etc/subuid), map them too: the security checks
	# then have a non-root user to try the UAPI socket with.
	map=()
	if command -v newuidmap >/dev/null && grep -q "^$(id -un):" /etc/subuid 2>/dev/null; then
		map=(--map-auto)
	fi
	IG_TEST_UNSHARED=1 exec unshare -Urnm "${map[@]}" --propagation private "$0" "$@"
fi

repo=$(cd "$(dirname "$0")/.." && pwd)
tmp=$(mktemp -d)
pids=()
suffix=$$
nsh=ig-hub-$suffix
nsa=ig-a-$suffix
nsb=ig-b-$suffix
nsd=ig-d-$suffix
hub=ighub$suffix
ok=0
failed=0

cleanup() {
	set +e
	if [[ -n ${IG_TEST_LOGS:-} ]]; then
		mkdir -p "$IG_TEST_LOGS"
		for ns in "$nsh" "$nsa" "$nsb" "$nsd"; do
			echo "=== $ns"
			ip -n "$ns" -d link show
			ip -n "$ns" addr show
			ip -n "$ns" route show table all
		done >"$IG_TEST_LOGS/ip-state.txt" 2>&1
	fi
	for pid in "${pids[@]}"; do
		kill "$pid" 2>/dev/null
	done
	wait 2>/dev/null
	if [[ -n ${IG_TEST_LOGS:-} ]]; then
		# get=1 replies hold the private and preshared keys: blank them. Then
		# make sure no key of the test is left anywhere (base64 or hex).
		local f k b64 hex
		for f in "$tmp"/*.log "$tmp"/*.out; do
			[[ -f $f ]] || continue
			sed -E 's/^(private_key|preshared_key)=.*/\1=(removed)/' "$f" >"$IG_TEST_LOGS/${f##*/}"
		done
		for k in "$tmp"/*.key "$tmp"/*.psk; do
			[[ -s $k ]] || continue
			b64=$(tr -d ' \n' <"$k")
			hex=$(base64 -d <"$k" 2>/dev/null | od -An -tx1 | tr -d ' \n')
			for f in $(grep -rlF -e "$b64" ${hex:+-e "$hex"} "$IG_TEST_LOGS" 2>/dev/null); do
				echo "error: removed $f from the kept logs: it holds the key of ${k##*/}" >&2
				rm -f "$f"
			done
		done
	fi
	for ns in "$nsh" "$nsa" "$nsb" "$nsd"; do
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
nd() { ip netns exec "$nsd" "$@"; }
# Programs, not functions: ip netns exec cannot run shell functions.
ping4="ping -4 -c 3 -i 0.2 -W 2"
ping6="ping -6 -c 3 -i 0.2 -W 2"
link_exists() { nh ip link show "$1" >/dev/null 2>&1; }
# scrape: /metrics of the exporter in the hub's namespace, with curl or python3.
scrape() {
	if command -v curl >/dev/null; then
		nh curl -sf http://127.0.0.1:10064/metrics
	else
		nh python3 -I -c 'import sys, urllib.request; sys.stdout.write(urllib.request.urlopen(sys.argv[1], timeout=10).read().decode())' \
			http://127.0.0.1:10064/metrics
	fi
}
# metric FILE NAME [INTERFACE]: the value of a metric of the hub, or of one of
# its interfaces.
metric() {
	local labels="hub=\"$hub\""
	[[ -n ${3:-} ]] && labels+=",interface=\"$3\","
	awk -v p="$2{$labels" 'index($0, p) == 1 { print $2 }' "$1"
}
carrier_logs() { grep -cE "^INFO: carrier (up|down) hub=[^ ]+ interface=$1 " "$tmp/hub.log"; }
# uapi HUB: sends stdin, a UAPI request ending with a blank line, to the
# hub's socket and prints the reply.
uapi() {
	local sock=/run/wireguard/$1.sock
	if command -v socat >/dev/null; then
		socat - "UNIX-CONNECT:$sock"
	else
		python3 -c '
import socket, sys
s = socket.socket(socket.AF_UNIX)
s.connect(sys.argv[1])
s.sendall(sys.stdin.buffer.read())
reply = b""
while not reply.endswith(b"\n\n"):
    chunk = s.recv(65536)
    if not chunk:
        break
    reply += chunk
sys.stdout.buffer.write(reply)
' "$sock"
	fi
}
# uapi_set HUB LINE...: one set=1 transaction; fails unless errno=0.
uapi_set() {
	local hub=$1
	shift
	{ echo set=1; printf '%s\n' "$@"; echo; } | uapi "$hub" | grep -qx 'errno=0'
}
key_hex() { base64 -d <"$1" | od -An -tx1 | tr -d ' \n'; }
# LOWER_UP is the carrier flag; NO-CARRIER is shown when it is off.
has_carrier() { ip -n "$nsh" link show "$1" | grep -q LOWER_UP; }
wait_secs() { # wait_secs SECONDS COMMAND...
	local n=$(($1 * 10))
	shift
	for _ in $(seq "$n"); do
		"$@" && return 0
		sleep 0.1
	done
	return 1
}
wait_for() { wait_secs 5 "$@"; }
now() { date +%s.%N; }
elapsed() { awk -v a="$1" -v b="$(now)" 'BEGIN { printf "%.1f", b - a }'; }

# In a user namespace, /run belongs to the real root: use a private one
# (the mount namespace is private, so the host does not see it).
if [[ ${IG_TEST_UNSHARED:-} == 1 ]]; then
	mount -t tmpfs none /run
fi
mkdir -p -m 755 /run/netns /run/wireguard

# --- binaries -----------------------------------------------------------------

interguard=${1:-}
wggo=${2:-}
igctl=${3:-}
if [[ -z $interguard || -z $igctl ]]; then
	echo "Building interguard and igctl..."
	# Static, as releases (make build): what the AppArmor profile allows.
	make -s -C "$repo" build BINDIR="$tmp"
	interguard=${interguard:-$tmp/interguard}
	igctl=${igctl:-$tmp/igctl}
fi
if [[ -z $wggo ]]; then
	echo "Building upstream wireguard-go..."
	mkdir "$tmp/upstream"
	git -C "$repo" archive upstream/master | tar -x -C "$tmp/upstream"
	(cd "$tmp/upstream" && CGO_ENABLED=0 go build -o "$tmp/wireguard-go" .)
	wggo=$tmp/wireguard-go
fi

# --- name resolution -------------------------------------------------------------

# In our own mount namespace, the hub sees our hosts file, and a resolv.conf
# whose server (127.0.0.1 in the hub's namespace) refuses every query. Done
# before the hub starts: ip netns exec copies the mounts at that time. Later
# changes rewrite the files in place.
dns_test=false
if [[ ${IG_TEST_UNSHARED:-} == 1 ]]; then
	bind_file() { # bind_file CONTENT-FILE PATH: PATH shows CONTENT-FILE
		local target
		target=$(readlink -f "$2") # resolv.conf may be a link into /run (our tmpfs)
		if [[ ! -e $target ]]; then
			mkdir -p "$(dirname "$target")"
			: >"$target"
		fi
		mount --bind "$1" "$target"
	}
	printf '127.0.0.1 localhost\n::1 localhost\n' >"$tmp/hosts"
	printf 'nameserver 127.0.0.1\noptions timeout:1 attempts:1\n' >"$tmp/resolv.conf"
	chmod 644 "$tmp/hosts" "$tmp/resolv.conf"
	bind_file "$tmp/hosts" /etc/hosts && bind_file "$tmp/resolv.conf" /etc/resolv.conf && dns_test=true
fi

# --- underlay -----------------------------------------------------------------

for ns in "$nsh" "$nsa" "$nsb" "$nsd"; do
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
ip -n "$nsh" link add ul-d type veth peer name ul netns "$nsd"
ip -n "$nsh" addr add 10.0.4.1/24 dev ul-d
ip -n "$nsd" addr add 10.0.4.2/24 dev ul
ip -n "$nsh" link set ul-d up
ip -n "$nsd" link set ul up
ip -n "$nsa" link set ul up
ip -n "$nsb" link set ul up
ip -n "$nsh" link add vrf-core type vrf table 100
ip -n "$nsh" link set vrf-core up

# --- keys ---------------------------------------------------------------------

# The hub's keys with igctl, the sites' (standard WireGuard) with wg.
"$igctl" genkey >"$tmp/hub.key"
"$igctl" pubkey <"$tmp/hub.key" >"$tmp/hub.pub"
for k in a b d; do
	wg genkey >"$tmp/$k.key"
	wg pubkey <"$tmp/$k.key" >"$tmp/$k.pub"
done
"$igctl" genpsk >"$tmp/a.psk"

# --- InterGuard hub -------------------------------------------------------------

mkdir "$tmp/conf"
cat >"$tmp/conf/$hub.conf" <<EOF
[Hub]
PrivateKeyFile = ../hub.key
ListenPort = 51820
Prefix = t-
OverlayVRF = vrf-core

[Peer]
PublicKey = $(cat "$tmp/a.pub")
PresharedKeyFile = $tmp/a.psk
VRF = off
Endpoint = 10.0.1.2:51820
PersistentKeepalive = 1
DeadTimeout = 3
Interface = a
Address = 192.168.10.1/30, fe80::1/64

[Peer]
PublicKey = $(cat "$tmp/b.pub")
Endpoint = 10.0.2.2:51820
PersistentKeepalive = 1
Interface = b
Address = 192.168.20.1/30, fe80::1/64
EOF
"$interguard" check "$tmp/conf/$hub.conf" >"$tmp/check.out" 2>"$tmp/check.err"

# umask 077, the UMask of interguard@.service: the security checks expect the
# modes the hub's files have in production.
(umask 077 && INTERGUARD_CONFIG_DIR=$tmp/conf LOG_LEVEL=verbose \
	exec ip netns exec "$nsh" "$interguard" -f "$hub") >"$tmp/hub.log" 2>&1 &
pids+=($!)
hub_pid=$!

# The exporter, in the hub's namespace, for the hub by name: it reads the hub
# at each scrape.
ip netns exec "$nsh" "$igctl" exporter --listen 127.0.0.1:10064 "$hub" >"$tmp/exporter.log" 2>&1 &
pids+=($!)

echo
check "check: t-b in vrf-core from OverlayVRF" grep -q "vrf            vrf-core (from OverlayVRF)" "$tmp/check.out"
check "check: t-a in no VRF (VRF = off)" grep -q "vrf            (none: VRF = off)" "$tmp/check.out"
check "check: warns about a key file outside /etc/interguard" grep -q "$tmp/hub.key: warning: key file outside /etc/interguard/" "$tmp/check.err"
check "hub created t-a and t-b" wait_for eval 'link_exists t-a && link_exists t-b'
check_not "t-a has no carrier before any peer runs" has_carrier t-a
check "igctl pubkey = wg pubkey (hub key from igctl genkey)" test "$(wg pubkey <"$tmp/hub.key")" = "$(cat "$tmp/hub.pub")"
check "igctl pubkey = wg pubkey (site key from wg genkey)" test "$("$igctl" pubkey <"$tmp/a.key")" = "$(cat "$tmp/a.pub")"
check "igctl pubkey: known key" test "$(echo rjjnSCfLT/Gz6k1y+hfF1uPCh4PP66c/wcEmsYl8/P8= | "$igctl" pubkey)" = \
	"$(echo rjjnSCfLT/Gz6k1y+hfF1uPCh4PP66c/wcEmsYl8/P8= | wg pubkey)"
check "igctl genpsk: a key wg accepts" sh -c "wg pubkey <'$tmp/a.psk' >/dev/null"
check "t-a carrier down logged" grep -qF "INFO: carrier down hub=$hub interface=t-a reason=\"waiting for a handshake\"" "$tmp/hub.log"

# --- standard wireguard-go peers ----------------------------------------------

start_peer() { # start_peer NS NAME KEY ADDR4 HUB-ENDPOINT [PSK-FILE]
	local ns=$1 name=$2 key=$3 addr=$4 endpoint=$5 psk=(${6:+preshared-key "$6"})
	LOG_LEVEL=verbose ip netns exec "$ns" "$wggo" -f "$name" >"$tmp/$name.log" 2>&1 &
	pids+=($!)
	wait_for test -S "/run/wireguard/$name.sock"
	wg set "$name" private-key "$key" listen-port 51820 \
		peer "$(cat "$tmp/hub.pub")" endpoint "$endpoint" allowed-ips 0.0.0.0/0,::/0 \
		persistent-keepalive 1 "${psk[@]}"
	ip -n "$ns" addr add "$addr" dev "$name"
	ip -n "$ns" addr add fe80::2/64 dev "$name" nodad
	ip -n "$ns" link set "$name" up
}
start_peer "$nsa" wga "$tmp/a.key" 192.168.10.2/30 10.0.1.1:51820 "$tmp/a.psk"
start_peer "$nsb" wgb "$tmp/b.key" 192.168.20.2/30 10.0.2.1:51820

# --- tests ----------------------------------------------------------------------

check "t-a gets carrier after the handshake" wait_for has_carrier t-a
check "t-b gets carrier after the handshake" wait_for has_carrier t-b
check "t-a carrier up logged" grep -qF "INFO: carrier up hub=$hub interface=t-a reason=\"handshake completed\"" "$tmp/hub.log"
check "t-b is in VRF vrf-core" sh -c "ip -n $nsh -d link show t-b | grep -q 'vrf_slave table 100'"
check_not "t-a is in no VRF" sh -c "ip -n $nsh -d link show t-a | grep -q vrf_slave"
check "t-a has MTU 1420" sh -c "ip -n $nsh link show t-a | grep -q 'mtu 1420'"

check "IPv4 hub -> a over t-a" nh $ping4 192.168.10.2
check "IPv4 hub -> b over t-b (VRF)" nh $ping4 -I vrf-core 192.168.20.2
check "IPv4 a -> hub" na $ping4 192.168.10.1
check "IPv4 b -> hub" nb $ping4 192.168.20.1
check "IPv6 link-local hub -> a (fe80::2%t-a)" nh $ping6 fe80::2%t-a
check "IPv6 link-local hub -> b (fe80::2%t-b, same address)" nh $ping6 fe80::2%t-b
check "IPv6 link-local a -> hub" na $ping6 fe80::1%wga
check "IPv6 link-local b -> hub" nb $ping6 fe80::1%wgb

# Status and wg show (wg ignores the InterGuard UAPI keys).
check "interguard status shows t-a up" sh -c "'$interguard' status $hub | grep -E '^  t-a +up '"
check "interguard status lists every hub" sh -c "'$interguard' status | grep -q 'hub $hub'"
check "wg show still works" wg show "$hub"
"$interguard" status --json "$hub" >"$tmp/status.json"
check "status --json: schema 1, both interfaces, carriers up" python3 -I -c '
import json, sys
d = json.load(open(sys.argv[1]))
assert d["schema"] == 1, d
h = d["hubs"][0]
assert h["name"] == sys.argv[2] and h["prefix"] == "t-" and h["overlay_vrf"] == "vrf-core", h
peers = {p["interface"]: p for p in h["peers"]}
assert peers["t-a"]["carrier"] == "up" and peers["t-a"]["vrf"] is None and peers["t-a"]["vrf_inherited"] is False, peers["t-a"]
assert peers["t-b"]["vrf"] == "vrf-core" and peers["t-b"]["vrf_inherited"] is True, peers["t-b"]
assert peers["t-a"]["has_preshared_key"] is True and peers["t-a"]["last_handshake_seconds_ago"] >= 0, peers["t-a"]
' "$tmp/status.json" "$hub"
check "status --json holds no key material" sh -c "! grep -qF -e '$(cat "$tmp/hub.key")' -e '$(cat "$tmp/a.psk")' '$tmp/status.json'"
check "igctl show: t-a up, no VRF" sh -c "'$igctl' show $hub | grep -A3 '^  interface: t-a$' | grep -qx '  carrier: up'"
check "igctl show: t-b inherits vrf-core" sh -c "'$igctl' show $hub | grep -A3 '^  interface: t-b$' | grep -qx '  vrf: vrf-core (inherited)'"
check "igctl show: no key material" sh -c "! '$igctl' show $hub | grep -qF -e '$(cat "$tmp/hub.key")' -e '$(cat "$tmp/a.psk")'"
"$igctl" show --json "$hub" >"$tmp/show.json"
check "igctl show --json is the status --json document" python3 -I -c '
import json, sys
def norm(path):
    d = json.load(open(path))
    del d["time"]
    for h in d["hubs"]:
        for p in h["peers"]:
            for k in ("last_handshake", "last_handshake_seconds_ago", "rx_bytes", "tx_bytes"):
                p[k] = type(p[k]).__name__  # changes from one call to the next
    return d
a, b = norm(sys.argv[1]), norm(sys.argv[2])
assert a == b, (a, b)
' "$tmp/status.json" "$tmp/show.json"
check_not "igctl show: a hub that is not running" "$igctl" show nohub$suffix
check "igctl: the error names the socket" sh -c "'$igctl' show nohub$suffix 2>&1 | grep -q 'hub nohub$suffix is not running (no socket /var/run/wireguard/nohub$suffix.sock)'"
check "logs filter on keys (interface=t-a)" grep -q " interface=t-a " "$tmp/hub.log"

# --- security: permissions ------------------------------------------------------
sock=/run/wireguard/$hub.sock
mode() { stat -c '%u %a %F' "$1"; }
check "security: UAPI socket owned by root, mode 700" test "$(mode "$sock")" = "0 700 socket"
# /run/wireguard is shared with wg: created by whoever comes first (here the
# script, 755); never writable by others.
check "security: /run/wireguard owned by root, not writable by others" sh -c "stat -c '%u %a' /run/wireguard | grep -qE '^0 7[0-5][0-5]\$'"
check "security: /run/interguard owned by root, mode 700" test "$(mode /run/interguard)" = "0 700 directory"
check "security: lock file owned by root, mode 600, holds the hub's PID" eval \
	'test "$(mode /run/interguard/$hub.lock)" = "0 600 regular file" && test "$(cat /run/interguard/$hub.lock)" = "$hub_pid"'
check_not "security: nothing else in /run/interguard" sh -c "ls -A /run/interguard | grep -v '^$hub\.lock\$'"
# A non-root user: nobody (65534), if this namespace has it.
as_nobody() { setpriv --reuid=65534 --regid=65534 --clear-groups "$@"; }
if as_nobody true 2>/dev/null; then
	connect='import socket, sys; s = socket.socket(socket.AF_UNIX); s.connect(sys.argv[1]); s.sendall(b"get=1\n\n"); print(s.recv(100))'
	check_not "security: a non-root user cannot connect to the UAPI socket" as_nobody python3 -I -c "$connect" "$sock"
	check "security: refused with permission denied" sh -c \
		"setpriv --reuid=65534 --regid=65534 --clear-groups python3 -I -c '$connect' '$sock' 2>&1 | grep -q PermissionError"
	check "security: root can (same command)" python3 -I -c "$connect" "$sock"
	check_not "security: igctl show as a non-root user fails" as_nobody "$igctl" show "$hub"
else
	echo "SKIP: security: non-root access to the UAPI socket (no uid 65534 here: run as root, or add $(id -un) to /etc/subuid)"
fi
check "wg show lists both peers" sh -c "wg show '$hub' peers | wc -l | grep -qx 2"
check "wg showconf still works" sh -c "wg showconf '$hub' | grep -q '^ListenPort = 51820'"
printf 'get=1\n\n' | uapi "$hub" >"$tmp/get.out"
check "get=1 shows prefix and overlay_vrf" sh -c "grep -qx 'prefix=t-' '$tmp/get.out' && grep -qx 'overlay_vrf=vrf-core' '$tmp/get.out'"
check "get=1 shows t-b's VRF as inherited" sh -c "grep -A8 '^interface_name=t-b' '$tmp/get.out' | grep -qx 'vrf_inherited=true'"

# Cut a's underlay: t-a loses carrier within its dead timeout, t-b keeps it.
start=$(now)
ip -n "$nsa" link set ul down
if wait_secs 10 eval '! has_carrier t-a'; then
	took=$(elapsed "$start")
	check "t-a loses carrier within 5.5 s after the cut (took ${took} s)" awk -v t="$took" 'BEGIN { exit !(t <= 5.5) }'
	check "t-a does not lose carrier too early (took ${took} s, at least 1.9 s)" awk -v t="$took" 'BEGIN { exit !(t >= 1.9) }'
else
	fail "t-a loses carrier after the cut"
fi
check "t-a carrier down logged with the reason" grep -qF "interface=t-a reason=\"nothing received for 3s\"" "$tmp/hub.log"
check "status shows the reason" sh -c "'$interguard' status $hub | grep -q 'down (nothing received for 3s)'"
check "t-b keeps its carrier" has_carrier t-b

# Restore it: carrier back, traffic flows again.
start=$(now)
ip -n "$nsa" link set ul up
if wait_secs 10 has_carrier t-a; then
	pass "t-a gets carrier back after $(elapsed "$start") s"
else
	fail "t-a gets carrier back"
fi
check "IPv4 hub -> a after recovery" nh $ping4 192.168.10.2

# Metrics, scraped from igctl exporter: they move with traffic and events.
check "exporter: /metrics answers" wait_for eval 'scrape >"$tmp/m1"'
check "exporter: interguard_hub_up 1" grep -qx "interguard_hub_up{hub=\"$hub\"} 1" "$tmp/m1"
check "metrics: t-a carrier went up twice, down once" eval \
	'[[ $(metric "$tmp/m1" interguard_peer_carrier_up_changes_total t-a) == 2 && $(metric "$tmp/m1" interguard_peer_carrier_down_changes_total t-a) == 1 ]]'
check "metrics: t-a carrier up" test "$(metric "$tmp/m1" interguard_peer_carrier_up t-a)" = 1
check "metrics: t-a had a handshake" awk -v t="$(metric "$tmp/m1" interguard_peer_last_handshake_timestamp_seconds t-a)" 'BEGIN { exit !(t > 1700000000) }'
nh ping -c 5 -i 0.2 -s 1000 -q 192.168.10.2 >/dev/null
# Handshake initiations of random content: not made for the hub's key.
for _ in 1 2 3; do
	# One write, one datagram of 148 bytes: type 1, then random bytes.
	na bash -c '{ printf "\001\000\000\000"; head -c 144 /dev/urandom; } | dd bs=148 count=1 iflag=fullblock status=none >/dev/udp/10.0.1.1/51820'
done
check "exporter: second scrape" eval 'scrape >"$tmp/m2"'
check "metrics: t-a transmit bytes moved with traffic (5 x 1000 bytes)" eval \
	'(( $(metric "$tmp/m2" interguard_peer_transmit_bytes_total t-a) >= $(metric "$tmp/m1" interguard_peer_transmit_bytes_total t-a) + 5000 ))'
check "metrics: t-a receive bytes moved" eval \
	'(( $(metric "$tmp/m2" interguard_peer_receive_bytes_total t-a) > $(metric "$tmp/m1" interguard_peer_receive_bytes_total t-a) ))'
check "metrics: 3 more invalid mac1 packets" wait_for eval \
	'scrape >"$tmp/m3" && (( $(metric "$tmp/m3" interguard_hub_invalid_mac1_packets_total) == $(metric "$tmp/m1" interguard_hub_invalid_mac1_packets_total) + 3 ))'
check "igctl metrics: the same families as the exporter" bash -c "diff <('$igctl' metrics $hub | grep '^# TYPE') <(grep '^# TYPE' '$tmp/m2')"
check "metrics: no key material" sh -c "! grep -qF -e '$(cat "$tmp/hub.key")' -e '$(cat "$tmp/a.psk")' '$tmp/m2'"

# Any source: both peers send from an extra address that the hub routes back
# through their interface. The hub delivers it, as designed.
na ip addr add 10.99.0.1/32 dev wga
nb ip addr add 10.99.0.2/32 dev wgb
nh ip route add 10.99.0.1/32 dev t-a
nh ip route add 10.99.0.2/32 dev t-b vrf vrf-core
check "any source accepted from a" na $ping4 -I 10.99.0.1 192.168.10.1
check "any source accepted from b" nb $ping4 -I 10.99.0.2 192.168.20.1

# --- security: anti-spoofing ---------------------------------------------------
# The nftables recipe of docs/operations.md, taken from the doc as it is
# written, on t-b (in a VRF, as on a real router): only sources in the sets
# get through, IPv4 and IPv6.
nft=$(PATH=$PATH:/usr/sbin:/sbin command -v nft || true)
if [[ -n $nft ]]; then
	recipe=$tmp/interguard-antispoof.nft
	awk '/^# \/etc\/nftables.d\/interguard-antispoof.nft/ { f = 1 } f && /^```/ { exit } f' "$repo/docs/operations.md" |
		sed -e 's/w1-paris/t-b/g' -e 's|10.255.1.1, 10.20.0.0/16|192.168.20.2|' >"$recipe"
	check "security: recipe found in docs/operations.md" grep -q 'iifname "t-b" ip6 saddr != @paris_v6 counter drop' "$recipe"
	# IPv6 in the recipe's set: an address for t-b (live, through igctl, so
	# the hub does not remove it) and two for b, one outside the set.
	"$igctl" peer set "$hub" --interface b --address 2001:db8:20::1/64 >/dev/null 2>&1
	nb ip addr add 2001:db8:20::2/64 dev wgb nodad
	nb ip addr add 2001:db8:99::2/64 dev wgb nodad
	check "security: nft -f the recipe" nh "$nft" -f "$recipe"
	check "nftables: source in the set accepted from b" nb $ping4 192.168.20.1
	check "nftables: IPv6 link-local accepted from b" nb $ping6 fe80::1%wgb
	check "nftables: IPv6 source in the set accepted from b" nb $ping6 -I 2001:db8:20::2 2001:db8:20::1
	check_not "nftables: source 10.99.0.2 dropped from b" nb $ping4 -I 10.99.0.2 192.168.20.1
	check_not "nftables: IPv6 source 2001:db8:99::2 dropped from b" nb $ping6 -I 2001:db8:99::2 2001:db8:20::1
	check "nftables: drops counted, IPv4 and IPv6 (nft list chain, as documented)" sh -c \
		"ip netns exec $nsh '$nft' list chain inet antispoof prerouting >'$tmp/chain' &&
		grep -qE 'ip saddr != @paris_v4 counter packets [1-9]' '$tmp/chain' &&
		grep -qE 'ip6 saddr != @paris_v6 counter packets [1-9]' '$tmp/chain'"
	check "nftables: a not affected" na $ping4 -I 10.99.0.1 192.168.10.1
	nh "$nft" add element inet antispoof paris_v4 '{ 10.99.0.2 }'
	check "nftables: source accepted once added to the set (nft add element, as documented)" nb $ping4 -I 10.99.0.2 192.168.20.1
	nh "$nft" delete table inet antispoof
	nb ip addr del 2001:db8:20::2/64 dev wgb
	nb ip addr del 2001:db8:99::2/64 dev wgb
	"$igctl" peer set "$hub" --interface b --replace-addresses --address 192.168.20.1/30 --address fe80::1/64 >/dev/null 2>&1
else
	echo "SKIP: nftables anti-spoofing recipe (nft not found)"
fi

# Live reload: change only b in the config file. a keeps its interface,
# session (same handshake), carrier and traffic.
conf=$tmp/conf/$hub.conf
cp "$conf" "$tmp/conf.orig"
a_hs=$(wg show "$hub" latest-handshakes | awk -v k="$(cat "$tmp/a.pub")" '$1 == k { print $2 }')
a_index=$(nh cat /sys/class/net/t-a/ifindex)
a_carrier_logs=$(carrier_logs t-a)
reload() { "$interguard" reload "$hub" >"$tmp/reload.out" 2>&1; }

sed -i 's|^Address = 192.168.20.1/30, fe80::1/64|Address = 192.168.21.1/30, fe80::1/64|' "$conf"
check "reload: b's address" reload
check "reload: summary" grep -qx "hub $hub reloaded: 1 changed; 1 peer untouched" "$tmp/reload.out"
check "security: reload result owned by root, mode 644" test "$(mode /run/interguard/$hub.reload)" = "0 644 regular file"
check "reload: change logged" grep -qE "^INFO: reload: peer changed hub=$hub interface=t-b peer=[^ ]+ changed=Address$" "$tmp/hub.log"
nb ip addr add 192.168.21.2/30 dev wgb
check "reload: hub -> b on the new address" nh $ping4 -I vrf-core 192.168.21.2

sed -i 's|^Address = 192.168.21.1/30, fe80::1/64|&\nMTU = 1380|' "$conf"
check "reload: b's MTU" reload
check "t-b has MTU 1380" sh -c "ip -n $nsh link show t-b | grep -q 'mtu 1380'"

# Remove b (the last [Peer]) from the file, then add it back.
awk '/^\[Peer\]/ { n++ } n < 2' "$tmp/conf.orig" >"$conf"
check "reload: b removed" reload
check "reload: t-b deleted" wait_for eval '! link_exists t-b'
cp "$tmp/conf.orig" "$conf"
check "reload: b added back" reload
check "reload: t-b gets carrier again" wait_for has_carrier t-b
check "reload: hub -> b again" nh $ping4 -I vrf-core 192.168.20.2

# Invalid file: nothing changes.
sed -i 's|^ListenPort = 51820|&\nPrefix = again|' "$conf"
check_not "reload: invalid file fails" reload
check "reload: error names the file and line" grep -q "$hub.conf:5: Prefix is set twice" "$tmp/reload.out"
check "reload: failure logged" grep -q "^ERROR: reload failed, the hub keeps running hub=$hub error=" "$tmp/hub.log"
check "reload: t-b untouched after the failure" has_carrier t-b

# ListenPort needs a restart.
sed -i 's|^ListenPort = 51820|ListenPort = 51821|; /^Prefix = again/d' "$conf"
check_not "reload: ListenPort change fails" reload
check "reload: restart message" grep -q "ListenPort changed: restart the hub (systemctl restart interguard@$hub)" "$tmp/reload.out"
cp "$tmp/conf.orig" "$conf"
check "reload: unchanged file, no change" sh -c "'$interguard' reload $hub | grep -q 'no change (2 peers untouched)'"

check "reload: a kept its handshake" test "$(wg show "$hub" latest-handshakes | awk -v k="$(cat "$tmp/a.pub")" '$1 == k { print $2 }')" = "$a_hs"
check "reload: t-a never recreated" test "$(nh cat /sys/class/net/t-a/ifindex)" = "$a_index"
check "reload: no carrier change on t-a" test "$(carrier_logs t-a)" = "$a_carrier_logs"
check "reload: a still answers" nh $ping4 192.168.10.2

# igctl peer: site d, not in the config file, added, changed and removed live.
start_peer "$nsd" wgd "$tmp/d.key" 192.168.50.2/30 10.0.4.1:51820
d_add() {
	INTERGUARD_CONFIG_DIR=$tmp/conf "$igctl" peer add "$hub" --public-key "$(cat "$tmp/d.pub")" --interface d --endpoint 10.0.4.2:51820 \
		--keepalive 1 --address 192.168.50.1/30 --vrf off >"$tmp/igctl.out" 2>"$tmp/igctl.err"
}
check "igctl peer add d" d_add
check "igctl peer add: says it is live only" sh -c 'cat "$1"; grep -qxF "$2" "$1"' _ "$tmp/igctl.err" \
	"Note: live change only: the next reload or restart of hub $hub undoes it, unless $tmp/conf/$hub.conf is changed too."
check "igctl peer add: t-d gets carrier" wait_for has_carrier t-d
check "igctl peer add: hub -> d" nh $ping4 192.168.50.2
check "igctl peer add: d -> hub" nd $ping4 192.168.50.1
d_index=$(nh cat /sys/class/net/t-d/ifindex)
check "igctl peer set: d's address" "$igctl" peer set "$hub" --interface d --replace-addresses --address 192.168.51.1/30
nd ip addr add 192.168.51.2/30 dev wgd
check "igctl peer set: hub -> d on the new address" nh $ping4 192.168.51.2
check_not "igctl peer set: old address removed" sh -c "ip -n $nsh addr show t-d | grep -q 192.168.50.1"
check "igctl peer set: t-d not recreated, carrier kept" eval 'test "$(nh cat /sys/class/net/t-d/ifindex)" = "$d_index" && has_carrier t-d'
check_not "igctl peer add: a taken interface name is refused" "$igctl" peer add "$hub" --public-key "$(wg genkey | wg pubkey)" --interface b
check_not "igctl peer set: a value refused with the config file's rules" sh -c "'$igctl' peer set $hub --interface d --mtu 20 2>'$tmp/igctl.err'"
check "igctl peer set: the error names the hub and the peer" grep -q "^hub $hub, peer t-d: MTU \"20\": expected a number" "$tmp/igctl.err"
check "igctl peer remove d (full name)" "$igctl" peer remove "$hub" --interface t-d
check "igctl peer remove: t-d deleted" wait_for eval '! link_exists t-d'
check "igctl peer: t-b still works" nh $ping4 -I vrf-core 192.168.20.2
# Live changes again, then a reload brings the hub back to the file.
check "igctl peer add d again" d_add
check "igctl peer set: b's MTU" "$igctl" peer set "$hub" --public-key "$(cat "$tmp/b.pub")" --mtu 1300
check "t-b has MTU 1300" sh -c "ip -n $nsh link show t-b | grep -q 'mtu 1300'"
check "igctl reload" sh -c "'$igctl' reload $hub >'$tmp/reload.out'"
check "igctl reload: d removed, b restored" grep -qx "hub $hub reloaded: 1 removed, 1 changed; 1 peer untouched" "$tmp/reload.out"
check "igctl reload: t-d deleted" wait_for eval '! link_exists t-d'
check "igctl reload: t-b back to MTU 1420" sh -c "ip -n $nsh link show t-b | grep -q 'mtu 1420'"
check "igctl reload: logged as outside the config file" grep -qE "^INFO: reload: peer removed hub=$hub interface=t-d peer=[^ ]+ reason=\"added outside the config file\"$" "$tmp/hub.log"
check "igctl reload: a untouched" test "$(nh cat /sys/class/net/t-a/ifindex)" = "$a_index"

# Outside changes (docs/operations.md, "What the hub restores"): a deleted
# interface is created again, its session kept; one set down by hand is left
# down until igctl peer set --up; a deleted overlay VRF keeps its interfaces
# down, without addresses, until it exists again.
a_hs=$(wg show "$hub" latest-handshakes | awk -v k="$(cat "$tmp/a.pub")" '$1 == k { print $2 }')
nh ip link del t-a
check "restore: t-a deleted by hand is created again" wait_for eval \
	'link_exists t-a && test "$(nh cat /sys/class/net/t-a/ifindex)" != "$a_index"'
check "restore: logged" wait_for grep -qF "INFO: interface restored hub=$hub interface=t-a restored=interface found=\"interface deleted\"" "$tmp/hub.log"
check "restore: t-a gets carrier again" wait_for has_carrier t-a
check "restore: hub -> a again" nh $ping4 192.168.10.2
check "restore: IPv6 link-local hub -> a again" nh $ping6 fe80::2%t-a
check "restore: same session (no new handshake)" test \
	"$(wg show "$hub" latest-handshakes | awk -v k="$(cat "$tmp/a.pub")" '$1 == k { print $2 }')" = "$a_hs"
nh ip addr del 192.168.10.1/30 dev t-a
check "restore: address removed by hand is back" wait_for eval "ip -n $nsh addr show t-a | grep -q 192.168.10.1/30"
check "restore: metric counts 2 restores" eval \
	'scrape >"$tmp/m3" && test "$(metric "$tmp/m3" interguard_interface_restores_total t-a)" = 2'

nh ip link set t-a down
sleep 1
check_not "admin down: t-a left down" sh -c "ip -n $nsh link show t-a | grep -q ',UP'"
check "admin down: logged" grep -qF "WARNING: interface set down by hand: left down hub=$hub interface=t-a" "$tmp/hub.log"
check "admin down: interguard status" sh -c "'$interguard' status $hub | grep -E '^  t-a +admin down '"
check "admin down: igctl show" sh -c "'$igctl' show $hub | grep -A3 '^  interface: t-a$' | grep -q '^  link: admin down'"
check "admin down: igctl peer set --up" "$igctl" peer set "$hub" --interface a --up
check "admin down: t-a up again" wait_for eval "ip -n $nsh link show t-a | grep -q ',UP'"
check "admin down: hub -> a again" wait_for nh $ping4 192.168.10.2
check "admin down: IPv6 address restored" nh $ping6 fe80::2%t-a

nh ip link del vrf-core
check "VRF deleted: t-b kept down" wait_for eval "! ip -n $nsh link show t-b | grep -q ',UP'"
check "VRF deleted: t-b has no address" wait_for eval "! ip -n $nsh addr show t-b | grep -q inet"
check_not "VRF deleted: no route through t-b in any table" sh -c "ip -n $nsh route show table all | grep -q 'dev t-b'"
check "VRF deleted: logged" wait_for grep -qF "WARNING: VRF missing: interface kept down hub=$hub interface=t-b vrf=vrf-core" "$tmp/hub.log"
check "VRF deleted: status gives the reason" sh -c "'$interguard' status $hub | grep -q 'down (VRF vrf-core missing)'"
check "VRF deleted: t-a untouched" nh $ping4 192.168.10.2
ip -n "$nsh" link add vrf-core type vrf table 100
ip -n "$nsh" link set vrf-core up
check "VRF back: t-b in vrf-core again" wait_for eval "ip -n $nsh -d link show t-b | grep -q 'vrf_slave table 100'"
check "VRF back: logged" wait_for grep -qF "INFO: VRF present: interface enslaved and up hub=$hub interface=t-b vrf=vrf-core" "$tmp/hub.log"
check "VRF back: t-b gets carrier" wait_for has_carrier t-b
check "VRF back: hub -> b" wait_for nh $ping4 -I vrf-core 192.168.20.2
check "VRF back: IPv6 link-local hub -> b" nh $ping6 fe80::2%t-b
a_index=$(nh cat /sys/class/net/t-a/ifindex)

# A second hub whose VRF does not exist yet: it starts, its interface waits
# down, and comes up in the VRF once created.
hub2=${hub}v
cat >"$tmp/conf/$hub2.conf" <<EOF
[Hub]
PrivateKeyFile = ../hub.key
ListenPort = 51830
Prefix = v-

[Peer]
PublicKey = $(wg genkey | wg pubkey)
Interface = x
Address = 192.168.60.1/30
VRF = vrf-late
EOF
INTERGUARD_CONFIG_DIR=$tmp/conf ip netns exec "$nsh" "$interguard" -f "$hub2" >"$tmp/hub2.log" 2>&1 &
pids+=($!)
hub2_pid=$!
check "missing VRF at start: the hub starts, v-x exists" wait_for link_exists v-x
check "missing VRF at start: v-x down, no address" eval "! ip -n $nsh link show v-x | grep -q ',UP' && ! ip -n $nsh addr show v-x | grep -q inet"
check "missing VRF at start: logged" wait_for grep -qF "WARNING: VRF missing: interface kept down hub=$hub2 interface=v-x vrf=vrf-late" "$tmp/hub2.log"
check "missing VRF at start: carrier reason" sh -c "'$interguard' status $hub2 | grep -q 'down (VRF vrf-late missing)'"
ip -n "$nsh" link add vrf-late type vrf table 101
ip -n "$nsh" link set vrf-late up
check "VRF created: v-x up in vrf-late" wait_for eval "ip -n $nsh -d link show v-x | grep -q 'vrf_slave table 101' && ip -n $nsh link show v-x | grep -q ',UP'"
check "VRF created: v-x has its address" wait_for eval "ip -n $nsh addr show v-x | grep -q 192.168.60.1/30"
kill "$hub2_pid"
wait "$hub2_pid" || true
ip -n "$nsh" link del vrf-late

# Removing a peer deletes its interface only.
wg set "$hub" peer "$(cat "$tmp/a.pub")" remove
check "removing peer a deletes t-a" wait_for eval '! link_exists t-a'
check "t-b still works" nh $ping4 -I vrf-core 192.168.20.2

# Live changes through the UAPI socket: the interface, its session and its
# carrier stay; only what changed is applied.
b_key=$(key_hex "$tmp/b.pub")
b_index=$(nh cat /sys/class/net/t-b/ifindex)
b_carrier_logs=$(carrier_logs t-b)
check "UAPI: replace t-b's addresses" uapi_set "$hub" "public_key=$b_key" replace_addresses=true \
	address=192.168.30.1/30 address=fe80::1/64
nb ip addr add 192.168.30.2/30 dev wgb
check "new address: hub -> b" nh $ping4 -I vrf-core 192.168.30.2
check "new address: b -> hub" nb $ping4 192.168.30.1
check_not "old address removed" sh -c "ip -n $nsh addr show t-b | grep -q 192.168.20.1"
check "UAPI: take t-b out of any VRF" uapi_set "$hub" "public_key=$b_key" vrf=off
check "t-b in no VRF: ping from the main table" nh $ping4 192.168.30.2
check "t-b kept its IPv6 address" nh $ping6 fe80::2%t-b
check "UAPI: t-b inherits vrf-core again" uapi_set "$hub" "public_key=$b_key" vrf=
check "t-b back in vrf-core" sh -c "ip -n $nsh -d link show t-b | grep -q 'vrf_slave table 100'"
check "ping in vrf-core again" nh $ping4 -I vrf-core 192.168.30.2
check "UAPI: live MTU change" uapi_set "$hub" "public_key=$b_key" mtu=1380
check "t-b has MTU 1380" sh -c "ip -n $nsh link show t-b | grep -q 'mtu 1380'"
check "t-b was never recreated" test "$(nh cat /sys/class/net/t-b/ifindex)" = "$b_index"
check "t-b kept its carrier" has_carrier t-b
check "no carrier change logged for t-b" test "$(carrier_logs t-b)" = "$b_carrier_logs"
check_not "UAPI: renaming refused" uapi_set "$hub" "public_key=$b_key" interface_name=other
check "UAPI error names the peer and key" grep -q "interface_name=other: the interface is t-b: renaming is not supported" "$tmp/hub.log"

# A new peer with its interface, through UAPI only.
c_key=$(wg genkey | wg pubkey >"$tmp/c.pub" && key_hex "$tmp/c.pub")
check "UAPI: add a peer with its interface" uapi_set "$hub" "public_key=$c_key" address=192.168.40.1/30 \
	vrf=off interface_name=c
check "t-c created, up, without carrier" sh -c "ip -n $nsh link show t-c | grep -q 'NO-CARRIER.*UP'"
check "t-c has its address" sh -c "ip -n $nsh addr show t-c | grep -q 192.168.40.1/30"
check "UAPI: remove it" uapi_set "$hub" "public_key=$c_key" remove=true
check "removing the peer deletes t-c" wait_for eval '! link_exists t-c'

# Endpoints given by host name: peer c, which never answers, so its name is
# checked again every 30 s.
if $dns_test; then
	cp "$tmp/conf.orig" "$conf"
	wg genkey | wg pubkey >"$tmp/c2.pub"
	cat >>"$conf" <<EOF

[Peer]
PublicKey = $(cat "$tmp/c2.pub")
Endpoint = peer-c.test:51820
PersistentKeepalive = 1
Interface = c
EOF
	c_endpoint() { wg show "$hub" endpoints | awk -v k="$(cat "$tmp/c2.pub")" '$1 == k { print $2 }'; }
	check "DNS: reload with a name that does not resolve succeeds" reload
	check "DNS: t-c created anyway" link_exists t-c
	check "DNS: warning logged" wait_for grep -qE "^WARNING: endpoint does not resolve, .* hub=$hub interface=t-c peer=[^ ]+ endpoint=peer-c.test:51820 " "$tmp/hub.log"
	check "DNS: no endpoint yet" test "$(c_endpoint)" = "(none)"
	check "DNS: unreachable servers said once" wait_secs 15 grep -q "DNS servers in /etc/resolv.conf unreachable from the default VRF" "$tmp/hub.log"
	printf '10.0.3.3 peer-c.test\n' >>"$tmp/hosts"
	check "DNS: resolved at a retry" wait_secs 30 eval '[[ $(c_endpoint) == 10.0.3.3:51820 ]]'
	check "DNS: resolution logged" grep -qE "^INFO: endpoint resolved hub=$hub interface=t-c peer=[^ ]+ endpoint=peer-c.test:51820 to=10.0.3.3:51820$" "$tmp/hub.log"
	printf '127.0.0.1 localhost\n10.0.3.4 peer-c.test\n' >"$tmp/hosts"
	check "DNS: new address found (no handshake: checked every 30 s)" wait_secs 45 eval '[[ $(c_endpoint) == 10.0.3.4:51820 ]]'
	check "DNS: change logged" grep -qE "^INFO: endpoint changed hub=$hub interface=t-c .* from=10.0.3.3:51820 to=10.0.3.4:51820$" "$tmp/hub.log"
	check "DNS: said only once" test "$(grep -c "DNS servers in /etc/resolv.conf unreachable" "$tmp/hub.log")" = 1
	cp "$tmp/conf.orig" "$conf"
	check "DNS: reload without c" reload
	check "DNS: t-c deleted" wait_for eval '! link_exists t-c'
else
	echo "SKIP: endpoints given by host name (needs the script's own mount namespace, not real root)"
fi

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

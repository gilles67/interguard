# SPDX-License-Identifier: MIT
#
# Copyright (C) 2026 gilles67.
#
# Shared by setup.sh, teardown.sh and run.sh. Source it; do not run it.
#
# Topology (see docs/testing.md):
#
#   site1 (AS 65001)            wan ("Internet")            site2 (AS 65002)
#   wireguard-go wg1   eth0 --- bridge br0 100.64.0.0/24 --- eth0   wireguard-go wg2
#   10.255.0.1/31                       |                          10.255.0.3/31
#   lo0 192.168.1.1/24                eth0 100.64.0.1              lo0 192.168.2.1/24
#                                       |
#                                hub (AS 65000)
#                     InterGuard: ig-site1 10.255.0.0/31, ig-site2 10.255.0.2/31
#                     (in VRF vrf-core with setup.sh --vrf)

# Admin tools (sysctl...) live in sbin, often missing from a user's PATH.
PATH=$PATH:/usr/sbin:/sbin

BENCH_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
REPO_DIR=$(cd "$BENCH_DIR/../.." && pwd)

# Runtime state, in the bench's private /run (see env.sh).
STATE=/run/igbench
# Logs are copied there by teardown.sh, to survive the bench.
LOG_DIR=${IG_BENCH_LOGS:-${TMPDIR:-/tmp}/interguard-bgp-logs}
# Binaries, built once outside the bench (see build_binaries).
BIN_DIR=${IG_BENCH_BIN:-${TMPDIR:-/tmp}/interguard-bgp-bin}

NAMESPACES=(wan hub site1 site2)
FRR_DAEMONS=(mgmtd zebra bfdd bgpd)
FRR_LIB=${FRR_LIB:-/usr/lib/frr}

# Timing of the hub's liveness checks (InterGuard config).
KEEPALIVE=1
DEAD_TIMEOUT=3

die() {
	echo "error: $*" >&2
	exit 1
}

require_bench() {
	[[ ${IG_BENCH:-} == 1 ]] || die "run this inside the bench environment: tests/bgp/run.sh, or tests/bgp/env.sh $0"
}

# build_binaries builds interguard and igctl from this tree and upstream
# wireguard-go from the upstream/master branch into BIN_DIR, unless
# INTERGUARD, IGCTL and WIREGUARD_GO already point to binaries.
build_binaries() {
	mkdir -p "$BIN_DIR"
	if [[ -z ${INTERGUARD:-} ]]; then
		echo "Building interguard..."
		# interguard_bench: lets the multiwan scenario stand in for ip vrf exec
		# without root (see conn/bindtodevice_bench.go). Inert unless
		# INTERGUARD_BENCH_BIND_DEVICE is set.
		(cd "$REPO_DIR" && go build -tags interguard_bench -o "$BIN_DIR/interguard" .)
		INTERGUARD=$BIN_DIR/interguard
	fi
	if [[ -z ${IGCTL:-} ]]; then
		echo "Building igctl..."
		# interguard_bench: the exporter's socket can be bound to a VRF
		# without ip vrf exec (cmd/igctl/bindtodevice_bench.go).
		(cd "$REPO_DIR" && go build -tags interguard_bench -o "$BIN_DIR/igctl" ./cmd/igctl)
		IGCTL=$BIN_DIR/igctl
	fi
	if [[ -z ${FLOOD:-} ]]; then
		echo "Building flood..."
		(cd "$REPO_DIR" && go build -tags interguard_bench -o "$BIN_DIR/flood" ./tests/flood)
		FLOOD=$BIN_DIR/flood
	fi
	if [[ -z ${WIREGUARD_GO:-} ]]; then
		if [[ ! -x $BIN_DIR/wireguard-go ]]; then
			echo "Building upstream wireguard-go..."
			local src
			src=$(mktemp -d)
			git -C "$REPO_DIR" archive upstream/master | tar -x -C "$src"
			(cd "$src" && go build -o "$BIN_DIR/wireguard-go" .)
			rm -rf "$src"
		fi
		WIREGUARD_GO=$BIN_DIR/wireguard-go
	fi
	export INTERGUARD IGCTL WIREGUARD_GO FLOOD
}

in_ns() { # in_ns NS COMMAND...
	local ns=$1
	shift
	ip netns exec "$ns" "$@"
}

# --- FRR ----------------------------------------------------------------------

# frr_start NS CONFIG: starts FRR in network namespace NS, with pathspace NS
# (sockets in /run/frr/NS, config in /etc/frr/NS), and loads CONFIG: a file,
# or the name of a directory of tests/bgp/frr holding frr.conf.
frr_start() {
	local ns=$1 conf=$2
	[[ -f $conf ]] || conf=$BENCH_DIR/frr/$conf/frr.conf
	mkdir -p "/etc/frr/$ns" "/run/frr/$ns" "$STATE/logs"
	cp "$conf" "/etc/frr/$ns/frr.conf"
	cp "$BENCH_DIR/frr/vtysh.conf" "/etc/frr/$ns/vtysh.conf"
	cp "$BENCH_DIR/frr/vtysh.conf" /etc/frr/vtysh.conf
	local d
	for d in "${FRR_DAEMONS[@]}"; do
		in_ns "$ns" "$FRR_LIB/$d" -N "$ns" -d -u root -g root --limit-fds 1024 \
			--log "file:$STATE/logs/$ns-$d.log" \
			>>"$STATE/logs/$ns-frr-start.log" 2>&1 </dev/null ||
			die "$ns: $d failed to start, see $STATE/logs/$ns-frr-start.log"
	done
	in_ns "$ns" vtysh -N "$ns" -b >>"$STATE/logs/$ns-frr-start.log" 2>&1 ||
		die "$ns: unable to load frr.conf, see $STATE/logs/$ns-frr-start.log"
}

frr_stop() { # frr_stop NS
	local pid
	for pid in /run/frr/"$1"/*.pid; do
		[[ -f $pid ]] && kill "$(cat "$pid")" 2>/dev/null
	done
	return 0
}

vty() { # vty NS COMMAND: runs one vtysh command in NS
	in_ns "$1" vtysh -N "$1" -c "$2"
}

# json EXPRESSION: reads JSON on stdin and prints EXPRESSION, a Python
# expression over `j`; prints nothing if a key is missing.
json() {
	python3 -I -c '
import json, sys
try:
    j = json.load(sys.stdin)
    print(eval(sys.argv[1]))
except (ValueError, KeyError, IndexError, TypeError):
    pass
' "$1"
}

vrf_args() { # vrf_args VRF: "vrf VRF" or nothing
	[[ -n $1 ]] && echo "vrf $1"
}

bgp_state() { # bgp_state NS PEER [VRF]: Established, Active, Connect...
	vty "$1" "show bgp $(vrf_args "${3:-}") neighbors $2 json" 2>/dev/null | json "j['$2']['bgpState']"
}

# bgp_flaps NS PEER [VRF]: how many times the session was established and
# dropped, e.g. "1 0"; changes if the session flaps.
bgp_flaps() {
	vty "$1" "show bgp $(vrf_args "${3:-}") neighbors $2 json" 2>/dev/null |
		json "'%s %s' % (j['$2']['connectionsEstablished'], j['$2']['connectionsDropped'])"
}

bgp_uptime_ms() { # bgp_uptime_ms NS PEER [VRF]: how long the session has been up
	vty "$1" "show bgp $(vrf_args "${3:-}") neighbors $2 json" 2>/dev/null | json "j['$2']['bgpTimerUpMsec']"
}

bfd_state() { # bfd_state NS PEER [VRF]: up, down, init... or nothing
	vty "$1" "show bfd $(vrf_args "${3:-}") peer $2 json" 2>/dev/null | json "j['status']"
}

has_route() { # has_route NS PREFIX [VRF]: the kernel has a route for PREFIX
	local table=()
	[[ -n ${3:-} ]] && table=(vrf "$3")
	[[ -n $(ip -n "$1" route show "${table[@]}" "$2" 2>/dev/null) ]]
}

has_carrier() { # has_carrier NS IFACE
	ip -n "$1" link show "$2" 2>/dev/null | grep -q LOWER_UP
}

# --- wireguard-go sites -------------------------------------------------------

site_ip() { echo "10.255.0.$((2 * $1 - 1))"; } # site_ip N
hub_ip() { echo "10.255.0.$((2 * $1 - 2))"; }  # hub_ip N: hub side of site N's tunnel

# wg_start NS IFNAME KEY-FILE PORT HUB-PUB-FILE ENDPOINT ADDRESS: starts a
# standard wireguard-go interface IFNAME in NS towards a hub, with keepalives
# every KEEPALIVE seconds; its pid goes to $STATE/IFNAME.pid. IFNAME must be
# unique in the bench: UAPI sockets share /run/wireguard.
wg_start() {
	local ns=$1 ifname=$2 key=$3 port=$4 hubpub=$5 endpoint=$6 addr=$7
	rm -f "/run/wireguard/$ifname.sock" # stale socket of a killed instance
	# Not through in_ns: a backgrounded shell function would be a subshell, and
	# $! its pid. ip netns exec replaces itself with wireguard-go.
	ip netns exec "$ns" "$WIREGUARD_GO" -f "$ifname" >>"$STATE/logs/$ns-$ifname-wireguard-go.log" 2>&1 &
	echo $! >"$STATE/$ifname.pid"
	wait_until 5 eval 'test -S "/run/wireguard/$ifname.sock" && ip -n "$ns" link show "$ifname" >/dev/null 2>&1' ||
		die "$ns: wireguard-go $ifname did not start"
	wg set "$ifname" private-key "$key" listen-port "$port" \
		peer "$(cat "$hubpub")" endpoint "$endpoint" \
		allowed-ips 0.0.0.0/0 persistent-keepalive "$KEEPALIVE"
	ip -n "$ns" addr add "$addr" dev "$ifname"
	ip -n "$ns" link set "$ifname" up
}

wg_stop() { # wg_stop IFNAME: kills the wireguard-go of IFNAME and waits for it
	local pidfile=$STATE/$1.pid
	if [[ -f $pidfile ]]; then
		stop_pid "$(cat "$pidfile")"
		rm -f "$pidfile"
	fi
	return 0
}

# site_wg_start N: starts wgN in siteN towards the hub (scenarios default, vrf).
site_wg_start() {
	wg_start "site$1" "wg$1" "$STATE/site$1.key" 51820 "$STATE/hub.pub" 100.64.0.1:51820 "$(site_ip "$1")/31"
}
site_wg_stop() { wg_stop "wg$1"; }

stop_pid() { # stop_pid PID: SIGTERM, then wait up to 5 s for the process to go
	kill "$1" 2>/dev/null || return 0
	wait_until 5 eval '! kill -0 "$1" 2>/dev/null'
	return 0
}

# --- timing and results -------------------------------------------------------

now() { date +%s.%N; }
since() { awk -v a="$1" -v b="$(now)" 'BEGIN { printf "%.1f", b - a }'; } # since START: seconds
le() { awk -v a="$1" -v b="$2" 'BEGIN { exit !(a <= b) }'; }             # le A B: A <= B

wait_until() { # wait_until SECONDS COMMAND...: polls every 0.1 s
	local deadline
	deadline=$(awk -v n="$(now)" -v s="$1" 'BEGIN { printf "%.3f", n + s }')
	shift
	while true; do
		"$@" && return 0
		le "$deadline" "$(now)" && return 1
		sleep 0.1
	done
}

PASSED=0
FAILED=0
ok() {
	printf '  [OK]     %s\n' "$*"
	PASSED=$((PASSED + 1))
}
ko() {
	printf '  [ÉCHEC]  %s\n' "$*"
	FAILED=$((FAILED + 1))
}
check() { # check DESCRIPTION COMMAND...
	local what=$1
	shift
	if "$@"; then ok "$what"; else ko "$what"; fi
}

# --- mesh (setup-mesh.sh, examples/mesh) ----------------------------------------

MESH_ROUTERS=(paris lyon nantes)

# start_mesh_hub ROUTER W: starts hub ROUTER-wanW in namespace ROUTER, in the
# WAN VRF of examples/mesh/ROUTER/wanW.env: with ip vrf exec as real root,
# else bound to it by the bench build.
start_mesh_hub() {
	local r=$1 w=$2 hub=$1-wan$2 vrf vrf_exec=() bind_device=""
	vrf=$(sed -n 's/^WAN_VRF=//p' "$REPO_DIR/examples/mesh/$r/wan$w.env")
	if [[ ${IG_BENCH_REAL_ROOT:-} == 1 ]]; then
		vrf_exec=(ip vrf exec "$vrf")
	else
		bind_device=$vrf
	fi
	INTERGUARD_CONFIG_DIR=$STATE/interguard LOG_LEVEL=verbose INTERGUARD_BENCH_BIND_DEVICE=$bind_device \
		ip netns exec "$r" "${vrf_exec[@]}" "$INTERGUARD" -f "$hub" >>"$STATE/logs/$r-wan$w-interguard.log" 2>&1 &
	echo $! >"$STATE/$hub-interguard.pid"
}

# mesh_ifaces ROUTER: the tunnel interfaces of ROUTER (Prefix + Interface of
# its two hubs' peers).
mesh_ifaces() {
	awk '/^Prefix = / { p = $3 } /^Interface = / { print p $3 }' "$STATE/interguard/$1"-wan[12].conf
}

# mesh_sessions ROUTER: "NEIGHBOR INTERFACE" for each BGP session of ROUTER,
# from the FRR config it runs (descriptions end with "over INTERFACE").
mesh_sessions() {
	awk '$1 == "neighbor" && $3 == "description" { print $2, $NF }' "/etc/frr/$1/frr.conf"
}

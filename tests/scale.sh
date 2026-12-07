#!/bin/bash
# SPDX-License-Identifier: MIT
#
# Copyright (C) 2026 gilles67.
#
# Usage: tests/scale.sh [--peers 200] [--out DIR] [--check-only]
#
# Scale test: one hub with N peers (default 200). The peers are wireguard-go
# devices (the device package, upstream behaviour: one interface for all
# peers, AllowedIPs) run by one process, tests/scalepeers: N devices with
# their own keys and UDP ports, and in-memory TUNs. 200 wireguard-go
# processes would need 200 TUNs and routes on the sites' side, whose cost
# would mix with the hub's; one process keeps the peers cheap, so what is
# measured is the hub. Hub in namespace "hub", peers in "sites", one veth
# between them. Measured:
#
#   1. start: time until all N interfaces exist, and until all carriers are up;
#   2. at rest: RSS (/proc/PID/status), Go heap, goroutines and open file
#      descriptors (igctl metrics), total and per peer;
#   3. ping latency through one peer, all peers idle, then with traffic on
#      all of them (each sends 10 echo requests/s to the next one, through
#      the hub);
#   4. reload time with one peer changed (MTU), then with 10% of the peers
#      changed; no carrier may change during the reloads;
#   5. stop: time until all interfaces are gone.
#
# Fails if a step exceeds its limit (generous: they catch hangs, not speed;
# LIMIT_* below), a carrier flaps during the reloads, a ping gets no answer,
# or the hub logs an error.
#
# Results in DIR (default ./longrun-results/scale-<UTC date-time>/):
# summary.txt (PASS, FAIL or INCOMPLETE, per criterion, and the
# measurements), results.txt, progress.txt, hub.log, machine.txt,
# command.txt, then DIR.tar.gz. --check-only checks the machine and exits.
# See tests/LONGRUN.md.
#
# Needs Go, ip, ping, tar. Runs as root, or as a normal user in user, network
# and mount namespaces; either way in its own mount namespace, so it leaves
# nothing behind (tests/longrun/lib.sh).

set -euo pipefail
. "$(dirname "$0")/longrun/lib.sh"
lr_reexec "$@"

PEERS=200
OUT=""
CHECK_ONLY=0
while (($#)); do
	case $1 in
	--peers) PEERS=${2:?}; shift 2 ;;
	--out) OUT=${2:?}; shift 2 ;;
	--check-only) CHECK_ONLY=1; shift ;;
	*)
		echo "usage: $0 [--peers N] [--out DIR] [--check-only]" >&2
		exit 2
		;;
	esac
done

repo=$(cd "$(dirname "$0")/.." && pwd)
if ((CHECK_ONLY)); then
	echo "Scale test prerequisites ($PEERS peers):"
	# Measured with 200 peers: hub about 200 MiB, peers' process about
	# 400 MiB (docs/testing.md); 3 MiB per peer and 256 MiB leave room.
	lr_check_common $((256 + 3 * PEERS)) go make ip ping tar awk
	if (cd "$repo" && go list -tags interguard_bench ./tests/scalepeers >/dev/null 2>&1); then
		lr_check "go build" OK "$(go version | awk '{ print $3 }')"
	else
		lr_check "go build" FAIL "go list ./tests/scalepeers failed in $repo"
	fi
	exit $lr_check_failed
fi

# Limits, in seconds, for N peers.
LIMIT_IFACES=$((30 + PEERS / 5))
LIMIT_CARRIERS=$((60 + PEERS / 5))
LIMIT_RELOAD=$((20 + PEERS / 10))
LIMIT_STOP=$((20 + PEERS / 10))

lr_start scale
tmp=$(mktemp -d)
hub=scale
pids=()
lr_cleanup() {
	for pid in "${pids[@]}"; do kill "$pid" 2>/dev/null; done
	wait 2>/dev/null
	rm -rf "$tmp"
}
lr_private_run

now() { date +%s.%N; }
since() { awk -v a="$1" -v b="$(now)" 'BEGIN { printf "%.2f", b - a }'; }
# within LIMIT START COMMAND...: polls COMMAND every 0.1 s until LIMIT.
within() {
	local limit=$1 start=$2
	shift 2
	while ! "$@"; do
		if awk -v a="$start" -v b="$(now)" -v l="$limit" 'BEGIN { exit !(b - a > l) }'; then
			return 1
		fi
		sleep 0.1
	done
}
le() { awk -v a="$1" -v b="$2" 'BEGIN { exit !(a <= b) }'; }
verdict() { if "$@"; then echo PASS; else echo FAIL; fi; }

echo "Building interguard, igctl and scalepeers..."
make -s -C "$repo" build OUT="$tmp"
(cd "$repo" && CGO_ENABLED=0 go build -tags interguard_bench -o "$tmp/scalepeers" ./tests/scalepeers)
lr_info "interguard: $("$tmp/interguard" version | head -1)"
lr_info "scale: $PEERS peers"

ip netns add hub
ip netns add sites
ip -n hub link set lo up
ip -n sites link set lo up
ip link add eth0 netns hub type veth peer name eth0 netns sites
ip -n hub addr add 10.99.0.1/24 dev eth0
ip -n sites addr add 10.99.0.2/24 dev eth0
ip -n hub link set eth0 up
ip -n sites link set eth0 up
ip netns exec hub sysctl -qw net.ipv4.ip_forward=1

(umask 077 && "$tmp/igctl" genkey >"$tmp/hub.key")
hubpub=$("$tmp/igctl" pubkey <"$tmp/hub.key")
mkdir "$tmp/conf"

lr_progress "starting $PEERS peers (one process)"
ip netns exec sites "$tmp/scalepeers" -n "$PEERS" -hub 10.99.0.1:51820 -hub-key "$hubpub" \
	-listen 10.99.0.2 -peers-conf "$tmp/peers.conf" -traffic ring -rate 10 >"$OUT/peers.log" 2>&1 &
peers_pid=$!
pids+=("$peers_pid")
within 60 "$(now)" test -s "$tmp/peers.conf" || {
	echo "scalepeers did not start"
	cat "$OUT/peers.log"
	exit 1
}

{
	printf '[Hub]\nPrivateKeyFile = %s/hub.key\nListenPort = 51820\nPrefix = s-\n' "$tmp"
	cat "$tmp/peers.conf"
} >"$tmp/conf/$hub.conf"
chmod 600 "$tmp/conf/$hub.conf"

ifaces() { ip -n hub -o link show 2>/dev/null | grep -c ': s-p' || true; }
carriers() { ip -n hub -o link show 2>/dev/null | grep ': s-p' | grep -c LOWER_UP || true; }
metric() { "$tmp/igctl" metrics "$hub" | awk -v m="$1{hub=\"$hub\"}" '$1 == m { print $2 }'; }
carrier_downs() { # sum of the carrier down changes of every peer
	"$tmp/igctl" metrics "$hub" | awk '$1 ~ /^interguard_peer_carrier_down_changes_total/ { s += $2 } END { print s + 0 }'
}

echo
echo "Scale test: $PEERS peers, $(uname -r), $(go version | awk '{ print $3 }'), $(nproc) CPUs"
lr_progress "1. start"
start=$(now)
INTERGUARD_CONFIG_DIR=$tmp/conf ip netns exec hub "$tmp/interguard" -f "$hub" >"$OUT/hub.log" 2>&1 &
hub_pid=$!
pids+=("$hub_pid")
if within "$LIMIT_IFACES" "$start" eval '[[ $(ifaces) == "$PEERS" ]]'; then
	lr_criterion "start: all interfaces exist" PASS "$(since "$start") s" "at most $LIMIT_IFACES s"
else
	lr_criterion "start: all interfaces exist" FAIL "$(ifaces) of $PEERS after $LIMIT_IFACES s" "at most $LIMIT_IFACES s"
fi
if within "$LIMIT_CARRIERS" "$start" eval '[[ $(carriers) == "$PEERS" ]]'; then
	lr_criterion "start: all carriers up" PASS "$(since "$start") s" "at most $LIMIT_CARRIERS s"
else
	lr_criterion "start: all carriers up" FAIL "$(carriers) of $PEERS after $LIMIT_CARRIERS s" "at most $LIMIT_CARRIERS s"
fi

lr_progress "2. at rest (10 s after the last carrier)"
sleep 10
rss_kb=$(awk '/^VmRSS:/ { print $2 }' "/proc/$hub_pid/status")
peers_rss_kb=$(awk '/^VmRSS:/ { print $2 }' "/proc/$peers_pid/status")
goroutines=$(metric interguard_process_goroutines)
fds=$(metric interguard_process_open_fds)
heap=$(metric interguard_process_heap_bytes)
lr_result "$(awk -v r="$rss_kb" -v h="$heap" -v n="$PEERS" 'BEGIN {
	printf "at rest: RSS %.1f MiB (%.0f KiB per peer), Go heap in use %.1f MiB (%.1f MiB per peer)", r / 1024, r / n, h / 1048576, h / 1048576 / n }')"
lr_result "$(awk -v g="$goroutines" -v f="$fds" -v n="$PEERS" 'BEGIN {
	printf "at rest: goroutines %d (%.1f per peer), open fds %d (%.1f per peer)", g, g / n, f, f / n }')"
lr_result "$(awk -v r="$peers_rss_kb" 'BEGIN { printf "the peers process (not the hub): RSS %.1f MiB", r / 1024 }')"

lr_progress "3. ping through s-p0000 (20 pings, 50 ms apart)"
ping_avg() { ip netns exec hub ping -q -c 20 -i 0.05 -W 2 -I s-p0000 10.201.0.1 | awk -F/ '/^rtt|^round-trip/ { print $5 }'; }
idle=$(ping_avg) || true
lr_criterion "ping through one peer, all idle" "$(verdict test -n "$idle")" "${idle:-no answer}${idle:+ ms average}" "answers"
kill -USR1 "$peers_pid"
sleep 2
busy=$(ping_avg) || true
kill -USR2 "$peers_pid"
lr_criterion "ping through one peer, traffic on all ($((PEERS * 10)) requests/s)" "$(verdict test -n "$busy")" \
	"${busy:-no answer}${busy:+ ms average}" "answers"

lr_progress "4. reloads (MTU changed)"
downs=$(carrier_downs)
reload() { # reload FIRST LAST WHAT: MTU 1380 on peers FIRST..LAST too, then interguard reload
	awk -v a="$1" -v b="$2" '/^Interface = p[0-9]+$/ { i = substr($3, 2) + 0; print; if (i >= a && i <= b) print "MTU = 1380"; next } { print }' \
		"$tmp/conf/$hub.conf" >"$tmp/conf/$hub.conf.new"
	mv "$tmp/conf/$hub.conf.new" "$tmp/conf/$hub.conf"
	chmod 600 "$tmp/conf/$hub.conf"
	local start t
	start=$(now)
	if ! INTERGUARD_CONFIG_DIR=$tmp/conf ip netns exec hub "$tmp/interguard" reload "$hub" >"$tmp/reload.out" 2>&1; then
		lr_criterion "reload, $3" FAIL "failed: $(tr '\n' ' ' <"$tmp/reload.out" | sed 's/ *$//')" "at most $LIMIT_RELOAD s"
		return
	fi
	t=$(since "$start")
	lr_criterion "reload, $3" "$(verdict le "$t" "$LIMIT_RELOAD")" "$t s ($(tr '\n' ' ' <"$tmp/reload.out" | sed 's/ *$//'))" "at most $LIMIT_RELOAD s"
}
reload 0 0 "one peer changed"
tenth=$((PEERS / 10 > 0 ? PEERS / 10 : 1))
reload 1 "$tenth" "$tenth peers changed (10%)"
sleep 3
after=$(carrier_downs)
up=$(carriers)
lr_criterion "no carrier change during the reloads" "$(verdict test "$after" == "$downs" -a "$up" == "$PEERS")" \
	"$((after - downs)) carrier down, $up of $PEERS up" "0 down, all up"

lr_progress "5. stop"
start=$(now)
kill "$hub_pid"
if within "$LIMIT_STOP" "$start" eval '[[ $(ifaces) == 0 ]]'; then
	lr_criterion "stop: all interfaces gone" PASS "$(since "$start") s" "at most $LIMIT_STOP s"
else
	lr_criterion "stop: all interfaces gone" FAIL "$(ifaces) left after $LIMIT_STOP s" "at most $LIMIT_STOP s"
fi
wait "$hub_pid" 2>/dev/null || true

errors=$(grep -c '^ERROR' "$OUT/hub.log" || true)
lr_criterion "no error line in the hub's log" "$(verdict test "$errors" == 0)" "$errors line(s)" "0"
lr_done

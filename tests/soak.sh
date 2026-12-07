#!/bin/bash
# SPDX-License-Identifier: MIT
#
# Copyright (C) 2026 gilles67.
#
# Usage: tests/soak.sh [--duration 72h] [--out DIR] [--check-only]
#                      [--peers 10] [--events LIST] [--warmup SECONDS]
#
# Soak test: a hub with 10 peers (tests/scalepeers: wireguard-go devices in
# one process, see tests/scale.sh), traffic between the peers through the
# hub all the time (each sends 10 echo requests/s to the next one), and on a
# schedule (--events, comma-separated, default all of them):
#
#   (always)      rekeys, every 2 min, on their own (WireGuard)
#   reload        every 3 min, interguard reload, alternating two configs
#                 (the MTU of two peers)
#   flap          every 4 min, one peer's packets dropped by nftables for its
#                 dead timeout + 5 s, then let through again
#   peer          every 5 min, igctl peer add of a temporary peer, igctl
#                 peer remove 30 s later
#   delete        every 7 min, one peer interface deleted by hand (the hub
#                 restores it)
#
# Every minute, a row of soak.csv. The first sample is taken after a warm-up
# (--warmup, default 150 s): the hub has its sessions and traffic flows.
# After the duration, 60 s without disturbance, a last sample, then the
# criteria (docs/testing.md, "Soak test"):
#
#   - no unexpected error line in the hub's log (EXPECTED_ERRORS below);
#   - goroutines back to their first sample's level, at most 5% + 10 above;
#     open fds at most 5 above;
#   - no upward trend of RSS and Go heap: the median of the last tenth of
#     the samples at most 20% + 4 MiB above the median of the first tenth
#     (3 samples at least each);
#   - traffic still flows at the end.
#
# Results in DIR (default ./longrun-results/soak-<UTC date-time>/):
# summary.txt (PASS, FAIL or INCOMPLETE, per criterion), soak.csv,
# progress.txt (every minute), hub.log, events.log, machine.txt,
# command.txt, then DIR.tar.gz. SIGINT/SIGTERM stop it early: INCOMPLETE,
# with what was measured. --check-only checks the machine and exits. How to
# run it for days: tests/LONGRUN.md.
#
# Needs Go, ip, nft, python3, tar. Runs as root, or as a normal user in user,
# network and mount namespaces; either way in its own mount namespace, so it
# leaves nothing behind (tests/longrun/lib.sh).

set -euo pipefail
. "$(dirname "$0")/longrun/lib.sh"
lr_reexec "$@"

usage() {
	echo "usage: $0 [--duration 72h] [--out DIR] [--check-only] [--peers N] [--events LIST|none] [--warmup SECONDS]" >&2
	exit 2
}
DURATION=72h
OUT=""
CHECK_ONLY=0
PEERS=10
EVENTS=reload,flap,peer,delete
WARMUP=150
while (($#)); do
	case $1 in
	--duration) DURATION=${2:?}; shift 2 ;;
	--out) OUT=${2:?}; shift 2 ;;
	--check-only) CHECK_ONLY=1; shift ;;
	--peers) PEERS=${2:?}; shift 2 ;;
	--events) EVENTS=${2:?}; shift 2 ;;
	--warmup) WARMUP=${2:?}; shift 2 ;;
	*) usage ;;
	esac
done
case $DURATION in
*h) secs=$((${DURATION%h} * 3600)) ;;
*m) secs=$((${DURATION%m} * 60)) ;;
*s) secs=${DURATION%s} ;;
*[0-9]) secs=$DURATION ;;
*) usage ;;
esac
event() { [[ ,$EVENTS, == *,$1,* ]]; }

if ((CHECK_ONLY)); then
	echo "Soak test prerequisites ($PEERS peers, $DURATION):"
	# Measured: hub and peers together stay under 100 MiB with 10 peers.
	lr_check_common 512 go make ip nft python3 tar awk
	if nft add table inet lr_check 2>/dev/null && nft delete table inet lr_check; then
		lr_check "kernel: nf_tables" OK "table created and deleted (private namespace)"
	else
		lr_check "kernel: nf_tables" MISSING "modprobe nf_tables"
	fi
	repo=$(cd "$(dirname "$0")/.." && pwd)
	if (cd "$repo" && go list -tags interguard_bench ./tests/scalepeers >/dev/null 2>&1); then
		lr_check "go build" OK "$(go version | awk '{ print $3 }')"
	else
		lr_check "go build" FAIL "go list ./tests/scalepeers failed in $repo"
	fi
	exit $lr_check_failed
fi

# Error lines of the hub that the disturbances cause on purpose. Anything
# else fails the test.
EXPECTED_ERRORS=(
	# An interface deleted by hand: packets for it fail until it is restored.
	'Failed to write packets to TUN device'
	'Failed to read packet from TUN'
)
DEAD=3
GOROUTINES_PCT=5 GOROUTINES_ABS=10 FDS_ABS=5 TREND_PCT=20 TREND_ABS_MIB=4

repo=$(cd "$(dirname "$0")/.." && pwd)
lr_start soak
tmp=$(mktemp -d)
hub=soak
pids=()
hub_pid=""
reloads=0 flaps=0 deletes=0 adds=0
lr_cleanup() {
	for pid in "${pids[@]}"; do kill "$pid" 2>/dev/null; done
	wait 2>/dev/null
	lr_info "disturbances: $reloads reloads, $flaps flaps, $deletes interfaces deleted, $adds temporary peers added and removed"
	# Stopped early: the criteria on the samples taken so far.
	if [[ $LR_DONE != 1 && -s ${csv:-} ]]; then
		echo "Criteria on the samples so far:"
		evaluate
	fi
	rm -rf "$tmp"
}
lr_private_run

echo "Building interguard, igctl and scalepeers..."
make -s -C "$repo" build OUT="$tmp"
(cd "$repo" && CGO_ENABLED=0 go build -tags interguard_bench -o "$tmp/scalepeers" ./tests/scalepeers)
lr_info "interguard: $("$tmp/interguard" version | head -1)"
lr_info "soak: $DURATION, $PEERS peers, events ${EVENTS:-none}, warm-up $WARMUP s"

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
ip netns exec hub nft add table inet soak
ip netns exec hub nft add chain inet soak input '{ type filter hook input priority 0; }'

(umask 077 && "$tmp/igctl" genkey >"$tmp/hub.key")
hubpub=$("$tmp/igctl" pubkey <"$tmp/hub.key")
mkdir "$tmp/conf"

ip netns exec sites "$tmp/scalepeers" -n "$PEERS" -hub 10.99.0.1:51820 -hub-key "$hubpub" -listen 10.99.0.2 \
	-dead-timeout "$DEAD" -peers-conf "$tmp/peers.conf" -traffic ring -rate 10 >"$OUT/peers.log" 2>&1 &
peers_pid=$!
pids+=("$peers_pid")
for _ in $(seq 100); do [[ -s $tmp/peers.conf ]] && break; sleep 0.1; done
[[ -s $tmp/peers.conf ]] || { echo "scalepeers did not start"; exit 1; }

# Config A, and config B: peers 1 and 2 with another MTU.
{
	printf '[Hub]\nPrivateKeyFile = %s/hub.key\nListenPort = 51820\nPrefix = s-\n' "$tmp"
	cat "$tmp/peers.conf"
} >"$tmp/a.conf"
awk '/^Interface = p000[12]$/ { print; print "MTU = 1380"; next } { print }' "$tmp/a.conf" >"$tmp/b.conf"
cp "$tmp/a.conf" "$tmp/conf/$hub.conf"
chmod 600 "$tmp"/*.conf "$tmp/conf/$hub.conf"

INTERGUARD_CONFIG_DIR=$tmp/conf LOG_LEVEL=error ip netns exec hub "$tmp/interguard" -f "$hub" >"$OUT/hub.log" 2>&1 &
hub_pid=$!
pids+=("$hub_pid")
kill -USR1 "$peers_pid" # traffic on

metrics() { "$tmp/igctl" metrics "$hub" 2>/dev/null || true; }
value() { awk -v m="$1{hub=\"$hub\"}" '$1 == m { print $2 }'; }
unexpected_errors() {
	{ grep '^ERROR' "$OUT/hub.log" || true; } | { grep -v -F -f <(printf '%s\n' "${EXPECTED_ERRORS[@]}") || true; } | wc -l
}
handshakes=0
declare -A last_hs
start=$SECONDS
csv=$OUT/soak.csv
echo "utc,seconds,rss_kib,heap_bytes,goroutines,open_fds,carrier_changes,handshakes,unexpected_errors" >"$csv"
last_row=""
sample() { # one row of soak.csv
	local m rss
	m=$(metrics)
	rss=$(awk '/^VmRSS:/ { print $2 }' "/proc/$hub_pid/status" 2>/dev/null || echo 0)
	# Handshakes: a peer's last handshake time that changed since the last
	# sample (one per peer and minute at most; rekeys are every 2 min).
	while read -r key ts; do
		[[ ${last_hs[$key]:-} != "$ts" && $ts != 0 ]] && handshakes=$((handshakes + 1))
		last_hs[$key]=$ts
	done < <(awk '$1 ~ /^interguard_peer_last_handshake_timestamp_seconds/ { print $1, $2 }' <<<"$m")
	last_row=$(printf '%s,%d,%d,%s,%s,%s,%s,%d,%d' "$(date -u +%FT%TZ)" $((SECONDS - start)) "$rss" \
		"$(value interguard_process_heap_bytes <<<"$m")" "$(value interguard_process_goroutines <<<"$m")" \
		"$(value interguard_process_open_fds <<<"$m")" \
		"$(awk '$1 ~ /^interguard_peer_carrier_(up|down)_changes_total/ { s += $2 } END { print s + 0 }' <<<"$m")" \
		"$handshakes" "$(unexpected_errors)")
	echo "$last_row" >>"$csv"
}
# evaluate [REPLIES_BEFORE REPLIES_AFTER]: the criteria on soak.csv.
evaluate() {
	python3 -I - "$csv" "$OUT/.criteria" "$GOROUTINES_PCT" "$GOROUTINES_ABS" "$FDS_ABS" "$TREND_PCT" "$TREND_ABS_MIB" "$@" <<'EOF'
import csv, statistics, sys
path, crit = sys.argv[1], sys.argv[2]
g_pct, g_abs, f_abs, t_pct, t_abs = (float(x) for x in sys.argv[3:8])
traffic = sys.argv[8:]
rows = list(csv.DictReader(open(path)))
out = open(crit, "a")
def criterion(name, ok, measured, threshold):
    line = f"{'PASS' if ok else 'FAIL'}\t{name}\t{measured}\t{threshold}"
    out.write(line + "\n")
    print("  " + line.replace("\t", "  "))
if len(rows) < 2:
    criterion("samples", False, f"{len(rows)} sample(s)", "at least 2 to compare")
    sys.exit(0)
first, last = rows[0], rows[-1]
g0, g1 = int(first["goroutines"]), int(last["goroutines"])
limit = int(g0 * (1 + g_pct / 100) + g_abs)
criterion("goroutines back to the start level", g1 <= limit, f"{g0} at start, {g1} at the end", f"at most {limit}")
f0, f1 = int(first["open_fds"]), int(last["open_fds"])
criterion("open fds back to the start level", f1 <= f0 + f_abs, f"{f0} at start, {f1} at the end", f"at most {f0 + int(f_abs)}")
k = max(3, len(rows) // 10)
if len(rows) < 2 * k:
    k = max(1, len(rows) // 2)
for key, name, scale in (("rss_kib", "RSS", 1024), ("heap_bytes", "Go heap", 1048576)):
    a = statistics.median(float(r[key]) for r in rows[:k])
    b = statistics.median(float(r[key]) for r in rows[-k:])
    limit = a * (1 + t_pct / 100) + t_abs * (1024 if key == "rss_kib" else 1048576)
    criterion(f"{name}: no upward trend", b <= limit,
              f"median of the first {k} samples {a / scale:.1f} MiB, of the last {k} {b / scale:.1f} MiB",
              f"at most {limit / scale:.1f} MiB (+{t_pct:.0f}% +{t_abs:.0f} MiB)")
errors = int(last["unexpected_errors"])
criterion("no unexpected error line in the hub's log", errors == 0, f"{errors} line(s)", "0")
if traffic:
    r0, r1 = (float(x) for x in traffic)
    criterion("traffic flows at the end", r1 > r0, f"{r1 - r0:.0f} bytes received in 5 s", "more than 0")
note = f"{len(rows)} samples, {last['handshakes']} handshakes, {last['carrier_changes']} carrier changes"
print("  " + note)
open(crit.replace(".criteria", "results.txt"), "a").write(note + "\n")
EOF
}

echo "Soak test: $DURATION, $PEERS peers, events ${EVENTS:-none}; warm-up $WARMUP s"
# Warm-up, before the first sample: sessions up, traffic flowing.
while ((SECONDS - start < WARMUP)); do
	sleep 1
	kill -0 "$hub_pid" 2>/dev/null || { echo "the hub died during the warm-up"; exit 1; }
	(((SECONDS - start) % 60 == 0)) && lr_progress "warm-up, $((SECONDS - start)) of $WARMUP s"
done
start=$SECONDS
sample
lr_progress "0 of $secs s; $last_row"
config=a
flapped=""
tmp_peer=""
tmp_added=0
log_event() { echo "$(date -u +%FT%TZ) $((SECONDS - start)) $*" >>"$OUT/events.log"; }
t=0
while ((t < secs)); do
	sleep 1
	t=$((SECONDS - start))
	if ((t % 60 == 0)); then
		sample
		lr_progress "$t of $secs s; reloads $reloads, flaps $flaps, deletes $deletes, temporary peers $adds; $last_row"
	fi
	if event reload && ((t % 180 == 90)); then
		config=$([[ $config == a ]] && echo b || echo a)
		cp "$tmp/$config.conf" "$tmp/conf/$hub.conf"
		log_event "reload to config $config: $(INTERGUARD_CONFIG_DIR=$tmp/conf ip netns exec hub "$tmp/interguard" reload "$hub" 2>&1 || echo FAILED)"
		reloads=$((reloads + 1))
	fi
	if event flap && ((t % 240 == 120)); then
		i=$(((t / 240) % PEERS))
		ip netns exec hub nft add rule inet soak input udp sport $((52000 + i)) drop
		log_event "flap: peer p$(printf %04d "$i") dropped for $((DEAD + 5)) s"
		flapped=$i
		flaps=$((flaps + 1))
	fi
	if [[ -n $flapped ]] && ((t % 240 >= 120 + DEAD + 5)); then
		ip netns exec hub nft flush chain inet soak input
		flapped=""
	fi
	if event delete && ((t % 420 == 200)); then
		i=$(((t / 420 + 5) % PEERS))
		ip -n hub link del "s-p$(printf %04d "$i")" 2>/dev/null || true
		log_event "interface s-p$(printf %04d "$i") deleted by hand"
		deletes=$((deletes + 1))
	fi
	if event peer && ((t % 300 == 150)); then
		tmp_peer=$("$tmp/igctl" genkey | "$tmp/igctl" pubkey)
		log_event "peer add: $(ip netns exec hub "$tmp/igctl" peer add "$hub" --public-key "$tmp_peer" --interface tmp \
			--address 10.202.0.0/31 2>&1 || echo FAILED)"
		tmp_added=$t
		adds=$((adds + 1))
	fi
	if [[ -n $tmp_peer ]] && ((t >= tmp_added + 30)); then
		log_event "peer remove: $(ip netns exec hub "$tmp/igctl" peer remove "$hub" --public-key "$tmp_peer" 2>&1 || echo FAILED)"
		tmp_peer=""
	fi
	kill -0 "$hub_pid" 2>/dev/null || { echo "the hub died"; exit 1; }
done

# Settle: no disturbance for 60 s, then the last sample.
ip netns exec hub nft flush chain inet soak input
if [[ -n $tmp_peer ]]; then
	ip netns exec hub "$tmp/igctl" peer remove "$hub" --public-key "$tmp_peer" >/dev/null 2>&1 || true
fi
lr_progress "settling, 60 s without disturbance"
for _ in $(seq 60); do sleep 1; done
sample
received() { metrics | awk '$1 ~ /^interguard_peer_receive_bytes_total/ { s += $2 } END { print s + 0 }'; }
r0=$(received)
sleep 5
r1=$(received)
echo "Criteria:"
evaluate "$r0" "$r1"
lr_done

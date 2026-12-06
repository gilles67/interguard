#!/bin/bash
# SPDX-License-Identifier: MIT
#
# Copyright (C) 2026 gilles67.
#
# Usage: tests/bgp/env.sh tests/bgp/teardown.sh
#
# Stops FRR, InterGuard and wireguard-go, deletes the bench namespaces (all of
# them: the bench has its own /run/netns) and
# copies the logs to $IG_BENCH_LOGS (default: $TMPDIR/interguard-bgp-logs).
# Leaving the bench environment also removes everything; teardown.sh lets
# run.sh run several scenarios in a row, and keeps the logs.

set -u
source "$(dirname "$0")/lib.sh"
require_bench

for dir in /run/frr/*/; do
	[[ -d $dir ]] && frr_stop "$(basename "$dir")"
done
# wireguard-go and InterGuard (which deletes its interfaces on exit).
for pidfile in "$STATE"/*.pid; do
	[[ -f $pidfile ]] && stop_pid "$(cat "$pidfile")"
done
sleep 0.5 # FRR daemons exit asynchronously

if [[ -d $STATE/logs ]]; then
	scenario=$(cat "$STATE/scenario" 2>/dev/null || echo unknown)
	rm -rf "${LOG_DIR:?}/$scenario"
	mkdir -p "$LOG_DIR/$scenario"
	cp "$STATE"/logs/* "$LOG_DIR/$scenario/" 2>/dev/null
	# The kept logs must hold no private key of the bench (base64 or hex).
	for key in "$STATE"/*.key "$STATE"/interguard/*.key; do
		[[ -s $key ]] || continue
		b64=$(tr -d ' \n' <"$key")
		hex=$(base64 -d <"$key" 2>/dev/null | od -An -tx1 | tr -d ' \n')
		if grep -rqF -e "$b64" ${hex:+-e "$hex"} "$LOG_DIR/$scenario"; then
			echo "error: the private key of $key is in $LOG_DIR/$scenario" >&2
			leak=1
		fi
	done
	# The state of every namespace, for a failed run.
	for ns in $(ip netns list | awk '{ print $1 }'); do
		echo "=== $ns"
		ip -n "$ns" -d link show
		ip -n "$ns" addr show
		ip -n "$ns" route show table all
		ip -n "$ns" rule show
	done >"$LOG_DIR/$scenario/ip-state.txt" 2>&1
fi

for ns in $(ip netns list | awk '{ print $1 }'); do
	ip netns del "$ns" 2>/dev/null
done
rm -rf "${STATE:?}"/* /etc/frr/* /run/frr/*
exit "${leak:-0}"

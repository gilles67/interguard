#!/bin/bash
# SPDX-License-Identifier: MIT
#
# Copyright (C) 2026 gilles67.
#
# Usage: tests/bgp/env.sh tests/bgp/teardown.sh
#
# Stops FRR, InterGuard and wireguard-go, deletes the bench namespaces and
# copies the logs to $IG_BENCH_LOGS (default: $TMPDIR/interguard-bgp-logs).
# Leaving the bench environment also removes everything; teardown.sh lets
# run.sh run several scenarios in a row, and keeps the logs.

set -u
source "$(dirname "$0")/lib.sh"
require_bench

for ns in hub site1 site2; do
	frr_stop "$ns"
done
site_wg_stop 1
site_wg_stop 2
if [[ -f $STATE/hub-interguard.pid ]]; then
	# InterGuard deletes its interfaces on exit.
	stop_pid "$(cat "$STATE/hub-interguard.pid")"
fi
sleep 0.5 # FRR daemons exit asynchronously

if [[ -d $STATE/logs ]]; then
	scenario=$(cat "$STATE/scenario" 2>/dev/null || echo unknown)
	rm -rf "${LOG_DIR:?}/$scenario"
	mkdir -p "$LOG_DIR/$scenario"
	cp "$STATE"/logs/* "$LOG_DIR/$scenario/" 2>/dev/null
fi

for ns in "${NAMESPACES[@]}"; do
	ip netns del "$ns" 2>/dev/null
done
rm -rf "${STATE:?}"/* /etc/frr/* /run/frr/*
exit 0

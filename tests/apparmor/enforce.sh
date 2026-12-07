#!/bin/bash
# SPDX-License-Identifier: MIT
#
# Copyright (C) 2026 gilles67.
#
# Usage, as root, on a host with AppArmor (the CI's Ubuntu runner):
#
#   tests/apparmor/enforce.sh load BINARY [hub-netns|bench|systemd]
#   ... run the tests with /usr/bin/interguard ...
#   tests/apparmor/enforce.sh check
#
# load installs BINARY as /usr/bin/interguard (the profile attaches by path)
# and loads contrib/apparmor/usr.bin.interguard in ENFORCE mode, with the
# test's own paths in the profile's local include: the tests keep configs,
# keys and logs where a real hub never does (systemd: none, the hubs run
# from /etc/interguard as in production). The production rules are not
# touched. BINARY must be static, as releases are (make build): a binary
# that loads libc is refused here, as the profile rightly refuses it.
#
# check fails on any apparmor="DENIED" line of the interguard profile in the
# kernel log since load, and prints them.
#
# Changes the host: run it on a throwaway machine (a CI runner) only.

set -eu
REPO_DIR=$(cd "$(dirname "$0")/../.." && pwd)
PROFILE=/etc/apparmor.d/usr.bin.interguard
LOCAL=/etc/apparmor.d/local/usr.bin.interguard
STAMP=/run/interguard-apparmor-since

case "${1:-}" in
load)
	binary=${2:?binary to install}
	test=${3:-}
	[[ -d /sys/kernel/security/apparmor ]] || {
		echo "AppArmor is not enabled here" >&2
		exit 1
	}
	# A dynamically linked binary has a PT_INTERP program header (the path
	# of ld.so). The profile allows no shared library: it would fail on
	# ld.so.cache and libc, the build's fault, not the profile's.
	command -v readelf >/dev/null || {
		echo "readelf (binutils) is needed to check that $binary is static" >&2
		exit 1
	}
	if readelf -lW "$binary" | grep -q 'Requesting program interpreter'; then
		echo "$binary is dynamically linked (it loads libc): build it with make build" >&2
		echo "(CGO_ENABLED=0, as releases are). The AppArmor profile allows no shared library." >&2
		exit 1
	fi
	install -m 755 "$binary" /usr/bin/interguard
	# Enforce mode: the shipped profile without its complain flag.
	sed 's/,complain)/)/' "$REPO_DIR/contrib/apparmor/usr.bin.interguard" >"$PROFILE"
	mkdir -p /etc/apparmor.d/local
	{
		echo "# Test paths only (tests/apparmor/enforce.sh), never in production."
		case $test in
		hub-netns)
			# Configs, keys, and the logs the hub's stdout goes to.
			echo "  /tmp/tmp.*/ r,"
			echo "  /tmp/tmp.*/** rw,"
			;;
		bench)
			# Configs and keys of the bench, and its logs.
			echo "  @{run}/igbench/ r,"
			echo "  @{run}/igbench/** rw,"
			# The bench build (tag interguard_bench) finds the WAN VRF of a
			# hub bound with INTERGUARD_BENCH_BIND_DEVICE in its environment
			# (hubstate/vrf_bench.go); production builds never read it. Only
			# of interguard processes, known by their comm.
			echo "  @{PROC}/[0-9]*/comm r,"
			echo "  @{PROC}/[0-9]*/environ r,"
			echo "  ptrace (read) peer=interguard,"
			;;
		systemd)
			# Nothing: hubs under interguard@.service, as in production.
			;;
		esac
	} >"$LOCAL"
	apparmor_parser -r -T "$PROFILE"
	grep -x "interguard (enforce)" /sys/kernel/security/apparmor/profiles
	date '+%Y-%m-%d %H:%M:%S' >"$STAMP"
	;;
check)
	[[ -f $STAMP ]] || {
		echo "The profile was never loaded in this job (an earlier step failed):" >&2
		echo "nothing to check, and nothing was tested confined." >&2
		exit 1
	}
	since=$(cat "$STAMP")
	denials=$(journalctl -k --no-pager --since "$since" 2>/dev/null | grep 'apparmor="DENIED"' | grep 'profile="interguard' || true)
	if [[ -n $denials ]]; then
		echo "AppArmor denied, in enforce mode, what the tests needed:"
		echo "$denials"
		exit 1
	fi
	echo "No AppArmor denial for the interguard profile since $since."
	;;
*)
	echo "usage: $0 load BINARY [hub-netns|bench|systemd] | check" >&2
	exit 2
	;;
esac

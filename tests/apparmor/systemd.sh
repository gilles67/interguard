#!/bin/bash
# SPDX-License-Identifier: MIT
#
# Copyright (C) 2026 gilles67.
#
# Usage, as root, on a host that runs systemd (the CI's Ubuntu runner):
#
#   tests/apparmor/enforce.sh load ./interguard systemd
#   tests/apparmor/systemd.sh ./igctl
#   tests/apparmor/enforce.sh check
#
# Hubs under the real unit, contrib/systemd/interguard@.service, with the
# AppArmor profile in enforce mode. The unit runs the hub in its own mount
# namespace (ProtectSystem, PrivateTmp, ProtectProc...), so the hub's UAPI
# socket is a "disconnected path" for the profile when interguard status,
# reload or check connect to it from the host: what the profile's
# attach_disconnected flag is for. The package test runs the same unit in a
# container, where the profile cannot be loaded; this runs it on the host.
#
# Two hubs, igsa and igsb, talk to each other over 127.0.0.1, each with its
# interface in its own overlay VRF; a third, igsw, runs in a WAN VRF
# (WAN_VRF, ip vrf exec under the unit). Checked: start, session, ping
# through the tunnel, interguard status, systemctl reload and interguard
# reload, igctl show, an interface deleted by hand and restored, stop.
#
# /usr/bin/interguard must be in place (enforce.sh load). IGCTL is the igctl
# to use, installed as /usr/bin/igctl. Changes the host: it installs the
# unit, writes /etc/interguard/igs*.conf and creates VRFs vrf-sa, vrf-sb and
# vrf-sw; all removed at the end. Run it on a throwaway machine only.

set -eu

REPO_DIR=$(cd "$(dirname "$0")/../.." && pwd)
IGCTL=${1:?usage: $0 IGCTL}
UNIT=/etc/systemd/system/interguard@.service
CONF=/etc/interguard

[[ $(id -u) == 0 ]] || { echo "error: run as root" >&2; exit 1; }
[[ -d /run/systemd/system ]] || { echo "error: systemd is not running here" >&2; exit 1; }
[[ -x /usr/bin/interguard ]] || { echo "error: no /usr/bin/interguard (tests/apparmor/enforce.sh load)" >&2; exit 1; }
[[ ! -e $UNIT && ! -e /lib/systemd/system/interguard@.service ]] ||
	{ echo "error: an interguard@ unit is installed already: not on this machine" >&2; exit 1; }

OUT=$(mktemp)
ok=0
failed=0
check() { # check DESCRIPTION COMMAND...
	local desc=$1
	shift
	if "$@" >"$OUT" 2>&1; then
		echo "  [OK]     $desc"
		ok=$((ok + 1))
	else
		echo "  [FAIL]   $desc"
		sed 's/^/           /' "$OUT"
		failed=$((failed + 1))
	fi
}
# wait_for SECONDS COMMAND...: until COMMAND succeeds.
wait_for() {
	local end=$((SECONDS + $1))
	shift
	until "$@"; do
		((SECONDS < end)) || return 1
		sleep 0.2
	done
}

cleanup() {
	set +e
	systemctl stop interguard@igsa interguard@igsb interguard@igsw 2>/dev/null
	if [[ $failed -gt 0 ]]; then
		for h in igsa igsb igsw; do
			echo "--- journal of interguard@$h"
			journalctl --no-pager -n 40 -u "interguard@$h"
		done
	fi
	rm -f "$UNIT" /usr/bin/igctl "$CONF"/igs* "$OUT"
	rmdir "$CONF" 2>/dev/null
	systemctl daemon-reload
	for v in vrf-sa vrf-sb vrf-sw; do ip link del "$v" 2>/dev/null; done
}
trap cleanup EXIT

echo "Hubs under interguard@.service, AppArmor profile in enforce mode:"
install -m 644 "$REPO_DIR/contrib/systemd/interguard@.service" "$UNIT"
install -m 755 "$IGCTL" /usr/bin/igctl
systemctl daemon-reload
modprobe vrf 2>/dev/null || true
mkdir -p -m 700 "$CONF"
for v in sa:111 sb:112 sw:113; do
	ip link add "vrf-${v%:*}" type vrf table "${v#*:}"
	ip link set "vrf-${v%:*}" up
done
(
	umask 077
	cd "$CONF"
	igctl genkey >igsa.key
	igctl genkey >igsb.key
	cat >igsa.conf <<EOT
[Hub]
PrivateKeyFile = igsa.key
ListenPort = 51851
Prefix = sa-
OverlayVRF = vrf-sa

[Peer]
PublicKey = $(igctl pubkey <igsb.key)
Endpoint = 127.0.0.1:51852
PersistentKeepalive = 1
Interface = b
Address = 10.255.19.0/31
EOT
	cat >igsb.conf <<EOT
[Hub]
PrivateKeyFile = igsb.key
ListenPort = 51852
Prefix = sb-
OverlayVRF = vrf-sb

[Peer]
PublicKey = $(igctl pubkey <igsa.key)
Endpoint = 127.0.0.1:51851
PersistentKeepalive = 1
Interface = a
Address = 10.255.19.1/31
EOT
	# igsw: igsa's config in the WAN VRF vrf-sw, its peer's endpoint a port
	# where nothing listens (same key as igsa: no session with igsb).
	sed -e 's/^ListenPort = 51851/ListenPort = 51853/' -e 's/^Prefix = sa-/Prefix = sw-/' \
		-e 's/^Endpoint = .*/Endpoint = 127.0.0.1:9/' igsa.conf >igsw.conf
	echo WAN_VRF=vrf-sw >igsw.env
)

check "systemctl start interguard@igsa interguard@igsb" systemctl start interguard@igsa interguard@igsb
check "handshake: sa-b gets carrier (igctl show)" wait_for 15 sh -c 'igctl show igsa | grep -qx "  carrier: up"'
check "ping through the tunnel (vrf-sa -> vrf-sb)" ping -c 3 -i 0.2 -W 2 -I vrf-sa 10.255.19.1
check "interguard status (both hubs, from outside the units' mount namespaces)" \
	sh -c 'interguard status igsa igsb | grep -c " up " | grep -qx 2'
check "interguard status --json" sh -c 'interguard status --json igsa | grep -Eq "\"schema\": *1"'
check "igctl show" sh -c 'igctl show igsb | grep -qx "  interface: sb-a"'
sed -i 's/^Address = 10.255.19.0\/31/&\nMTU = 1380/' "$CONF/igsa.conf"
check "systemctl reload interguard@igsa (ExecReload, inside the unit)" \
	sh -c 'systemctl reload interguard@igsa && ip link show sa-b | grep -q "mtu 1380"'
sed -i 's/^MTU = 1380/MTU = 1360/' "$CONF/igsa.conf"
check "interguard reload igsa (from the host)" \
	sh -c 'interguard reload igsa && ip link show sa-b | grep -q "mtu 1360"'
check "interguard check (a running hub's config)" interguard check "$CONF/igsb.conf"
check "an interface deleted by hand is restored" \
	sh -c 'ip link del sb-a && for i in $(seq 50); do ip link show sb-a 2>/dev/null | grep -q ",UP" && exit 0; sleep 0.1; done; exit 1'
check "ping again after the restore" \
	sh -c 'for i in $(seq 10); do ping -c 1 -W 1 -I vrf-sa 10.255.19.1 >/dev/null && exit 0; done; exit 1'

check "interguard@igsw starts with WAN_VRF (ip vrf exec under the unit)" \
	sh -c 'systemctl start interguard@igsw && sleep 1 && systemctl is-active interguard@igsw'
check "its socket is in vrf-sw" sh -c 'ss -uanp | grep -q "%vrf-sw:51853"'
check "interguard status shows the WAN VRF" sh -c 'interguard status igsw | grep -q "(WAN VRF vrf-sw)"'
check "igctl show igsw" sh -c 'igctl show igsw | grep -qx "  interface: sw-b"'
check "systemctl reload interguard@igsw" systemctl reload interguard@igsw

# Only the hubs carry the interguard label: every process labelled interguard
# is named interguard (the label attaches to /usr/bin/interguard only), and
# there is at least one.
check "only the hubs carry the interguard AppArmor label" sh -c 'for p in /proc/[0-9]*; do l=$(cat $p/attr/current 2>/dev/null) || continue; case $l in interguard*) n=$((n+1)); c=$(cat $p/comm); [ "$c" = interguard ] || { echo "${p#/proc/} ($c) is labelled $l"; bad=1; };; esac; done; [ ${n:-0} -gt 0 ] && [ -z "${bad:-}" ]'
check "no system call refused (no SIGSYS, no seccomp audit line)" \
	sh -c '! journalctl --no-pager -u "interguard@igs*" | grep -Ei "SIGSYS|status=31|bad system call|seccomp"'
# One unit at a time: is-active with several succeeds if any is active.
check "all three hubs still active" \
	sh -c 'for h in igsa igsb igsw; do systemctl is-active --quiet interguard@$h || { echo "interguard@$h not active"; exit 1; }; done'
check "systemctl stop (SIGTERM): the hubs stop" \
	sh -c 'systemctl stop interguard@igsa interguard@igsb interguard@igsw &&
		for h in igsa igsb igsw; do ! systemctl is-active --quiet interguard@$h || exit 1; done'
check "the interfaces are gone" sh -c '! ip link show sa-b && ! ip link show sb-a && ! ip link show sw-b'
check "stopped by SIGTERM, not killed" \
	sh -c '! journalctl --no-pager -u "interguard@igs*" | grep -E "Killing process|State .stop-sigterm. timed out"'

echo
echo "$ok OK, $failed FAIL."
[[ $failed -eq 0 ]]

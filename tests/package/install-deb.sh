#!/bin/bash
# SPDX-License-Identifier: MIT
#
# Copyright (C) 2026 gilles67.
#
# Usage: tests/package/install-deb.sh [PACKAGE.deb]
#
# Installs the InterGuard .deb in a Debian container that runs systemd, then
# checks what an administrator would see: the binary and its version, the
# unit (systemctl cat), the files in /etc/interguard, that nothing was
# started, that a hub starts and stops, and that removal and purge clean up.
#
# Needs podman (rootless is fine) or docker. Build the package first with
# `make package`; by default the amd64 .deb in dist/ is used. IG_TEST_LOGS=DIR
# keeps the container's journal and network state in DIR. The image is
# Debian 13 (trixie); set IMAGE to try another one, e.g. debian:bookworm-slim.

set -eu

REPO_DIR=$(cd "$(dirname "$0")/../.." && pwd)
DEB=${1:-$(ls "$REPO_DIR"/dist/interguard_*_amd64.deb 2>/dev/null | head -n1)}
IMAGE=${IMAGE:-docker.io/library/debian:trixie-slim}
ENGINE=${ENGINE:-$(command -v podman || command -v docker || true)}
TAG=interguard-pkgtest:$(basename "$IMAGE" | tr ':' '-')
NAME=interguard-pkgtest-$$

[[ -n $ENGINE ]] || { echo "error: podman or docker is needed" >&2; exit 1; }
[[ -f ${DEB:-} ]] || { echo "error: no .deb found; run make package first" >&2; exit 1; }
DEB=$(realpath "$DEB") # podman and docker take a relative path for a volume name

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
		echo "  [ÉCHEC]  $desc"
		sed 's/^/           /' "$OUT"
		failed=$((failed + 1))
	fi
}
in_ct() { "$ENGINE" exec "$NAME" "$@"; }
in_sh() { "$ENGINE" exec "$NAME" sh -c "$1"; }

echo "Building the test image from $IMAGE (systemd)..."
"$ENGINE" build -q -t "$TAG" -f - "$REPO_DIR/tests/package" >/dev/null <<EOT
FROM $IMAGE
ENV DEBIAN_FRONTEND=noninteractive
# Package lists are kept: apt must find the package's dependencies.
RUN apt-get update && apt-get install -y -q --no-install-recommends systemd systemd-sysv dbus iputils-ping iproute2 apparmor
CMD ["/sbin/init"]
EOT

echo "Starting a container with systemd..."
# NET_ADMIN and /dev/net/tun let the hub create its interfaces in the
# container's own network namespace.
# IG_PKG_PRIVILEGED=1 (CI, rootful podman): --privileged, so that ip vrf exec
# can load its cgroup BPF program and the WAN VRF checks run.
extra=()
[[ ${IG_PKG_PRIVILEGED:-} == 1 ]] && extra=(--privileged)
"$ENGINE" run -d --name "$NAME" --cap-add NET_ADMIN --device /dev/net/tun "${extra[@]}" \
	-v "$DEB:/tmp/interguard.deb:ro" "$TAG" >/dev/null
finish() {
	if [[ -n ${IG_TEST_LOGS:-} ]]; then
		mkdir -p "$IG_TEST_LOGS"
		in_ct journalctl --no-pager >"$IG_TEST_LOGS/journal.txt" 2>&1
		in_sh 'ip -d link show; ip addr show; ip route show table all; ls -la /run/interguard /run/wireguard' \
			>"$IG_TEST_LOGS/ip-state.txt" 2>&1
	fi
	"$ENGINE" rm -f "$NAME" >/dev/null 2>&1 || true
	rm -f "$OUT"
}
trap finish EXIT
# Privileged: AppArmor policy can be loaded from the container once
# securityfs is mounted there (it loads into the host's kernel).
if [[ ${IG_PKG_PRIVILEGED:-} == 1 ]]; then
	in_sh 'mountpoint -q /sys/kernel/security || mount -t securityfs securityfs /sys/kernel/security' 2>/dev/null || true
fi
for _ in $(seq 30); do
	state=$(in_ct systemctl is-system-running 2>/dev/null || true)
	[[ $state == running || $state == degraded ]] && break
	sleep 1
done

echo "Installing $(basename "$DEB")..."
had_iproute=$(in_sh 'dpkg -s iproute2 >/dev/null 2>&1 && echo yes || echo no')
in_ct apt-get install -y -q /tmp/interguard.deb >"$OUT" 2>&1 ||
	{ cat "$OUT"; exit 1; }
"$ENGINE" cp "$OUT" "$NAME:/tmp/install.log"

echo "Checks:"
check "iproute2 was pulled in as a dependency (before: $had_iproute)" in_ct dpkg -s iproute2
check "interguard version" in_ct interguard version
in_ct interguard version | sed 's/^/           /'
check "the binary is static" in_sh '! ldd /usr/bin/interguard'
check "igctl version" in_ct igctl version
check "igctl is static" in_sh '! ldd /usr/bin/igctl'
check "wireguard-tools is not installed" in_sh '! command -v wg'
check "systemctl cat interguard@" in_ct systemctl cat interguard@.service
in_ct systemctl cat interguard@.service | sed -n '1,3p' | sed 's/^/           /'
check "the unit passes systemd-analyze verify" in_ct systemd-analyze verify /usr/lib/systemd/system/interguard@.service
check "/etc/interguard is mode 700" in_sh '[ "$(stat -c %a /etc/interguard)" = 700 ]'
check "examples installed in /etc/interguard" in_sh 'ls /etc/interguard/hub.conf.example /etc/interguard/hub.env.example'
check "examples are conffiles" in_sh 'dpkg-query -W -f "\${Conffiles}" interguard | grep -q hub.conf.example'
# The slim images do not unpack /usr/share/doc (dpkg path-exclude) except
# copyright files: check the package's file list for the rest.
check "copyright installed, NOTICE in the package" in_sh \
	'ls /usr/share/doc/interguard/copyright && dpkg -L interguard | grep -qx /usr/share/doc/interguard/NOTICE'
check "no hub was started by the install" in_sh '[ -z "$(systemctl list-units --plain --no-legend "interguard@*")" ]'

# AppArmor: the profile is a conffile with its local include; it is loaded
# (complain mode) where the container may load policy (rootful, privileged,
# as in CI), and the install works without it elsewhere.
check "AppArmor profile installed as a conffile" in_sh \
	'[ -f /etc/apparmor.d/usr.bin.interguard ] && dpkg-query -W -f "\${Conffiles}" interguard | grep -q /etc/apparmor.d/usr.bin.interguard'
check "its local include exists (site additions)" in_ct test -f /etc/apparmor.d/local/usr.bin.interguard
check "it compiles (apparmor_parser)" in_ct apparmor_parser -Q -K -o /dev/null /etc/apparmor.d/usr.bin.interguard
if in_sh 'cat /sys/kernel/security/apparmor/profiles' >/dev/null 2>&1; then
	check "loaded in complain mode" in_sh 'grep -qx "interguard (complain)" /sys/kernel/security/apparmor/profiles'
	apparmor_loaded=1
else
	echo "  (AppArmor policy cannot be loaded in this container: the profile is installed, not loaded)"
	check "the install did not try and fail to load it" in_sh '[ -f /tmp/install.log ] && ! grep -q "unable to load the AppArmor profile" /tmp/install.log'
	apparmor_loaded=0
fi

# Exposure of the units (systemd-analyze security), at most the score kept in
# tests/package/exposure-max. The tables are printed for the log.
while read -r unit max; do
	[[ -z ${unit:-} || $unit == \#* ]] && continue
	in_ct systemd-analyze security --no-pager "$unit" >"$OUT.security" 2>&1 || true
	sed 's/^/           /' "$OUT.security"
	score=$(sed -n 's/.*Overall exposure level for .*: \([0-9.]*\).*/\1/p' "$OUT.security")
	check "exposure of $unit: ${score:-unknown} (at most $max)" \
		awk -v s="$score" -v m="$max" 'BEGIN { exit !(s != "" && s + 0 <= m + 0) }'
done <"$REPO_DIR/tests/package/exposure-max"
rm -f "$OUT.security"

# A real hub, from the packaged example with fresh keys, without a WAN VRF.
in_sh 'cd /etc/interguard && (umask 077; igctl genkey > wan1.key) &&
	sed -e "s|<public key of the paris site>|$(igctl genkey | igctl pubkey)|" hub.conf.example >test.conf && chmod 600 test.conf'
check "igctl genkey wrote a key only root can read" in_sh '[ "$(stat -c %a /etc/interguard/wan1.key)" = 600 ] && igctl pubkey < /etc/interguard/wan1.key'
check "interguard check on the example" in_ct interguard check /etc/interguard/test.conf
check "systemctl enable --now interguard@test" in_ct systemctl enable --now interguard@test
sleep 2
check "interguard@test is active" in_ct systemctl is-active interguard@test
check "interface w1-paris created" in_ct ip link show w1-paris
check "interguard status test" in_ct interguard status test
in_ct interguard status test | sed 's/^/           /'
check "igctl show test" in_sh 'igctl show test | grep -q "interface: w1-paris"'
in_ct igctl show test | sed 's/^/           /'
check "journalctl shows the hub's log" in_sh 'journalctl -u interguard@test --no-pager | grep -q "INFO: hub started hub=test "'

# The exporter: not enabled by the install, serves the hub's metrics, and
# igctl runs with no capability.
check "the exporter is not enabled by the install" in_sh '! systemctl is-enabled interguard-exporter'
check "the exporter unit passes systemd-analyze verify" in_ct systemd-analyze verify /usr/lib/systemd/system/interguard-exporter.service
check "systemctl enable --now interguard-exporter" in_ct systemctl enable --now interguard-exporter
scrape='exec 3<>/dev/tcp/127.0.0.1/10064 && printf "GET /metrics HTTP/1.0\r\n\r\n" >&3 && cat <&3'
check "the exporter serves interguard_hub_up 1 for test" in_sh "sleep 1; bash -c '$scrape' | grep -qx 'interguard_hub_up{hub=\"test\"} 1'"
check "the exporter runs igctl without any capability" in_sh \
	'grep -qx "CapEff:	0000000000000000" /proc/$(systemctl show -p MainPID --value interguard-exporter)/status'
check "igctl metrics" in_sh 'igctl metrics test | grep -q "^interguard_peer_carrier_up{hub=\"test\",interface=\"w1-paris\","'
check "systemctl stop removes the interface" in_sh 'systemctl stop interguard@test && ! ip link show w1-paris'

# The hub under its hardened unit (seccomp filter, MemoryDenyWriteExecute,
# device ACL...), doing real work: two hubs, ha and hb, each with its
# interface in its own overlay VRF, so that a ping crosses the tunnel; a live
# reload; an interface deleted by hand and restored; the exporter reading
# them. Any system call the filter misses kills the hub (SIGSYS).
echo "Hardened units at work (two hubs with a session):"
# Where the profile could be loaded, the hubs run confined by it in ENFORCE
# mode for this part (under their units, from /etc/interguard, with
# ip vrf exec when the container allows it), and the host's kernel log must
# hold no denial for it afterwards.
aa_since=""
if [[ ${apparmor_loaded:-0} == 1 ]]; then
	check "AppArmor profile switched to enforce mode for this part" in_sh \
		'sed "s/,complain)/)/" /etc/apparmor.d/usr.bin.interguard >/tmp/usr.bin.interguard &&
		 apparmor_parser -r -T /tmp/usr.bin.interguard && grep -qx "interguard (enforce)" /sys/kernel/security/apparmor/profiles'
	aa_since=$(date '+%Y-%m-%d %H:%M:%S')
fi
in_sh 'set -e; cd /etc/interguard; umask 077
	ip link set lo up
	for v in a:101 b:102; do ip link add vrf-${v%:*} type vrf table ${v#*:}; ip link set vrf-${v%:*} up; done
	igctl genkey >ha.key; igctl genkey >hb.key
	cat >ha.conf <<EOF
[Hub]
PrivateKeyFile = ha.key
ListenPort = 51831
Prefix = a-
OverlayVRF = vrf-a

[Peer]
PublicKey = $(igctl pubkey <hb.key)
Endpoint = 127.0.0.1:51832
PersistentKeepalive = 1
Interface = b
Address = 10.255.9.0/31
EOF
	cat >hb.conf <<EOF
[Hub]
PrivateKeyFile = hb.key
ListenPort = 51832
Prefix = b-
OverlayVRF = vrf-b

[Peer]
PublicKey = $(igctl pubkey <ha.key)
Endpoint = 127.0.0.1:51831
PersistentKeepalive = 1
Interface = a
Address = 10.255.9.1/31
EOF'
check "systemctl start interguard@ha interguard@hb" in_ct systemctl start interguard@ha interguard@hb
check "handshake: a-b gets carrier" in_sh 'for i in $(seq 50); do igctl show ha | grep -qx "  carrier: up" && exit 0; sleep 0.2; done; exit 1'
check "ping through the tunnel (vrf-a -> vrf-b)" in_ct ping -c 3 -i 0.2 -W 2 -I vrf-a 10.255.9.1
check "big packets too (1400 bytes)" in_ct ping -c 3 -i 0.2 -W 2 -s 1372 -I vrf-a 10.255.9.1
in_sh 'sed -i "s/^Address = 10.255.9.0\/31/&\nMTU = 1380/" /etc/interguard/ha.conf'
check "systemctl reload interguard@ha applies a change live" in_sh 'systemctl reload interguard@ha && ip link show a-b | grep -q "mtu 1380"'
check "an interface deleted by hand is restored" in_sh 'ip link del b-a && for i in $(seq 50); do ip link show b-a 2>/dev/null | grep -q ",UP" && exit 0; sleep 0.1; done; exit 1'
check "ping again after the restore" in_sh 'for i in $(seq 10); do ping -c 1 -W 1 -I vrf-a 10.255.9.1 >/dev/null && exit 0; done; exit 1'
check "interguard status (both hubs)" in_sh 'interguard status ha hb | grep -c " up " | grep -qx 2'
check "the exporter reads both hubs" in_sh "systemctl restart interguard-exporter; sleep 1; bash -c '$scrape' | grep -q 'interguard_peer_carrier_up{hub=\"hb\",interface=\"b-a\"'"

# A hub in a WAN VRF goes through ip vrf exec, which loads a cgroup BPF
# program: possible only where the container may (rootful, CAP_BPF and
# CAP_SYS_ADMIN, as in CI's tests.yml); skipped otherwise.
if in_sh 'ip link add vrf-w type vrf table 103 && ip link set vrf-w up && ip vrf exec vrf-w true' >/dev/null 2>&1; then
	in_sh 'cd /etc/interguard && sed -e "s/^ListenPort = 51831/ListenPort = 51833/" -e "s/^Prefix = a-/Prefix = w-/" ha.conf >hw.conf && echo WAN_VRF=vrf-w >hw.env'
	check "interguard@hw starts with WAN_VRF (ip vrf exec under the unit)" in_sh 'systemctl start interguard@hw && sleep 1 && systemctl is-active interguard@hw'
	check "its socket is in vrf-w" in_sh 'ss -uanp | grep -q "%vrf-w:51833"'
	check "interguard status shows the WAN VRF" in_sh 'interguard status hw | grep -q "(WAN VRF vrf-w)"'
	check "the exporter labels it" in_sh "bash -c '$scrape' | grep -q 'interguard_hub_info{hub=\"hw\",.*wan_vrf=\"vrf-w\"'"
	in_ct systemctl stop interguard@hw
else
	echo "  SKIP     ip vrf exec under the unit (this container may not load cgroup BPF programs)"
fi
if [[ -n $aa_since ]]; then
	# Only the hubs carry the interguard label: every process labelled interguard
	# is named interguard (the label attaches to /usr/bin/interguard only), and
	# there is at least one.
	check "only the hubs carry the interguard AppArmor label" in_sh 'for p in /proc/[0-9]*; do l=$(cat $p/attr/current 2>/dev/null) || continue; case $l in interguard*) n=$((n+1)); c=$(cat $p/comm); [ "$c" = interguard ] || { echo "${p#/proc/} ($c) is labelled $l"; bad=1; };; esac; done; [ ${n:-0} -gt 0 ] && [ -z "${bad:-}" ]'
	echo "  info     the container's init runs as: $(in_sh 'cat /proc/1/attr/current' 2>&1)"
fi
check "no system call refused (no SIGSYS, no seccomp audit line)" in_sh \
	'! journalctl --no-pager -u "interguard*" | grep -Ei "SIGSYS|status=31|bad system call|seccomp"'
# One unit at a time: is-active with several succeeds if any is active.
check "both hubs still active" in_sh 'systemctl is-active --quiet interguard@ha && systemctl is-active --quiet interguard@hb'
in_ct systemctl stop interguard@ha interguard@hb
if [[ -n $aa_since ]]; then
	if journalctl -k --no-pager -n 1 >/dev/null 2>&1; then
		check "no AppArmor denial for interguard in enforce mode (host kernel log)" \
			sh -c "! journalctl -k --no-pager --since '$aa_since' | grep 'apparmor=\"DENIED\"' | grep 'profile=\"interguard'"
	else
		echo "  SKIP     AppArmor denials (the host's kernel log is not readable here)"
	fi
	in_ct apparmor_parser -r -T /etc/apparmor.d/usr.bin.interguard # back to complain
fi

# Upgrade path: reinstalling the same package must not start anything.
in_ct systemctl start interguard@test
check "reinstall keeps the running hub, says to restart it" in_sh \
	'apt-get install -y -q --reinstall /tmp/interguard.deb 2>&1 | grep -q "systemctl restart interguard@test.service" && systemctl is-active interguard@test'

check "apt remove stops the hubs and the exporter" in_sh 'apt-get remove -y -q interguard >/dev/null 2>&1 && ! systemctl is-active interguard@test && ! ip link show w1-paris && ! systemctl is-active interguard-exporter'
check "apt remove keeps the config" in_sh 'ls /etc/interguard/test.conf /etc/interguard/hub.conf.example'
if [[ ${apparmor_loaded:-0} == 1 ]]; then
	check "apt remove unloads the AppArmor profile" in_sh '! grep -q "^interguard " /sys/kernel/security/apparmor/profiles'
fi
check "apt purge removes the enable links" in_sh 'apt-get purge -y -q interguard >/dev/null 2>&1 && ! ls /etc/systemd/system/multi-user.target.wants/interguard* 2>/dev/null'

echo
echo "$ok OK, $failed ÉCHEC."
[[ $failed -eq 0 ]]

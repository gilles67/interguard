#!/bin/bash
# SPDX-License-Identifier: MIT
#
# Copyright (C) 2026 gilles67.
#
# Usage: tests/package/upgrade-deb.sh OLD.deb [NEW.deb]
#
# Upgrade test, in a Debian container that runs systemd: installs the old
# .deb, starts a hub with a config file in the old version's format, upgrades
# to the new .deb, and checks the steps of the CHANGELOG's upgrading notes:
# the running hub is left alone and listed, the new unit is seen by systemd,
# the hub restarts on the new binary, and igctl and live reload work on it.
#
# OLD is, for example, the 0.1.0 .deb of the GitHub release, or one built by
# `make package` in a `git worktree` at the v0.1.0 tag. NEW defaults to the
# amd64 .deb in dist/ (build it with `make package VERSION=X.Y.Z`, so that it
# sorts above OLD). Needs podman (rootless is fine) or docker, and Go (keys
# are made with igctl from this tree, since 0.1.0 has no igctl).

set -eu

REPO_DIR=$(cd "$(dirname "$0")/../.." && pwd)
OLD=${1:-}
NEW=${2:-$(ls "$REPO_DIR"/dist/interguard_*_amd64.deb 2>/dev/null | head -n1)}
IMAGE=${IMAGE:-docker.io/library/debian:trixie-slim}
ENGINE=${ENGINE:-$(command -v podman || command -v docker || true)}
TAG=interguard-pkgtest:$(basename "$IMAGE" | tr ':' '-')
NAME=interguard-upgrade-$$

[[ -n $ENGINE ]] || { echo "error: podman or docker is needed" >&2; exit 1; }
[[ -f $OLD ]] || { echo "usage: $0 OLD.deb [NEW.deb]" >&2; exit 2; }
[[ -f ${NEW:-} ]] || { echo "error: no new .deb found; run make package first" >&2; exit 1; }
OLD=$(realpath "$OLD")
NEW=$(realpath "$NEW")

OUT=$(mktemp)
KEYS=$(mktemp -d)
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
in_ct() { "$ENGINE" exec "$NAME" "$@"; }
in_sh() { "$ENGINE" exec "$NAME" sh -c "$1"; }

# Keys, made here: the old version has no igctl.
(cd "$REPO_DIR" && CGO_ENABLED=0 go build -o "$KEYS/igctl" ./cmd/igctl)
(umask 077 && "$KEYS/igctl" genkey >"$KEYS/hub.key")
site_pub=$("$KEYS/igctl" genkey | "$KEYS/igctl" pubkey)

echo "Building the test image from $IMAGE (systemd)..."
"$ENGINE" build -q -t "$TAG" -f - "$REPO_DIR/tests/package" >/dev/null <<EOT
FROM $IMAGE
ENV DEBIAN_FRONTEND=noninteractive
RUN apt-get update && apt-get install -y -q --no-install-recommends systemd systemd-sysv dbus
CMD ["/sbin/init"]
EOT

echo "Starting a container with systemd..."
"$ENGINE" run -d --name "$NAME" --cap-add NET_ADMIN --device /dev/net/tun \
	-v "$OLD:/tmp/old.deb:ro" -v "$NEW:/tmp/new.deb:ro" "$TAG" >/dev/null
trap '"$ENGINE" rm -f "$NAME" >/dev/null 2>&1 || true; rm -rf "$OUT" "$KEYS"' EXIT
for _ in $(seq 30); do
	state=$(in_ct systemctl is-system-running 2>/dev/null || true)
	[[ $state == running || $state == degraded ]] && break
	sleep 1
done

echo "Installing $(basename "$OLD")..."
in_ct apt-get install -y -q /tmp/old.deb >"$OUT" 2>&1 || { cat "$OUT"; exit 1; }
old_version=$(in_ct interguard version | head -n1)

# A hub in the old format: the private key inline, no AllowedIPs (to be
# removed before upgrading, see CHANGELOG.md).
"$ENGINE" exec -i "$NAME" sh -c "umask 077 && cat >/etc/interguard/test.conf" <<EOF
[Hub]
PrivateKey = $(cat "$KEYS/hub.key")
ListenPort = 51820
Prefix = w1-

[Peer]
PublicKey = $site_pub
Endpoint = 203.0.113.10:51820
PersistentKeepalive = 25
Interface = paris
Address = 10.255.1.0/31
EOF

echo "Checks ($old_version, then the upgrade):"
check "old version: systemctl enable --now interguard@test" in_ct systemctl enable --now interguard@test
sleep 2
check "old version: interguard@test is active, w1-paris exists" in_sh 'systemctl is-active interguard@test && ip link show w1-paris'
old_pid=$(in_ct systemctl show -p MainPID --value interguard@test)

check "new version refuses AllowedIPs, pointing to the anti-spoofing recipe" in_sh \
	'printf "[Hub]\nPrivateKey = %s\n[Peer]\nPublicKey = %s\nAllowedIPs = 10.0.0.0/8\nInterface = x\n" \
	"$(sed -n "s/^PrivateKey = //p" /etc/interguard/test.conf)" "$(sed -n "s/^PublicKey = //p" /etc/interguard/test.conf)" >/tmp/allowedips.conf
	dpkg-deb -x /tmp/new.deb /tmp/new && ! /tmp/new/usr/bin/interguard check /tmp/allowedips.conf 2>/tmp/err; grep -q "AllowedIPs is no longer supported.*Anti-spoofing" /tmp/err'

check "upgrade to $(basename "$NEW") lists the hub to restart" in_sh \
	'apt-get install -y -q /tmp/new.deb 2>&1 | tee /tmp/upgrade.log | grep -q "systemctl restart interguard@test.service"'
check "the running hub was left alone (same process)" in_sh "[ \"\$(systemctl show -p MainPID --value interguard@test)\" = $old_pid ] && ip link show w1-paris"
check "systemd sees the new unit (ExecReload)" in_sh 'systemctl show -p ExecReload interguard@test | grep -q "interguard reload"'
check "igctl is installed" in_ct igctl version
check "systemctl restart interguard@test" in_ct systemctl restart interguard@test
sleep 2
check "the hub runs the new binary, w1-paris exists" in_sh \
	"systemctl is-active interguard@test && [ \"\$(systemctl show -p MainPID --value interguard@test)\" != $old_pid ] && ip link show w1-paris"
check "interguard version is the new one" in_sh "interguard version | head -n1 | grep -vqx '$old_version'"
check "igctl show test" in_sh 'igctl show test | grep -q "interface: w1-paris"'
in_ct igctl show test | sed 's/^/           /'
check "the old config needs no change (interguard check)" in_ct interguard check /etc/interguard/test.conf
in_sh 'sed -i "s/^Address = 10.255.1.0\/31/&\nMTU = 1380/" /etc/interguard/test.conf'
check "systemctl reload applies a change live" in_sh \
	'systemctl reload interguard@test && ip link show w1-paris | grep -q "mtu 1380"'
check "journal: reload logged in the new format" in_sh \
	'journalctl -u interguard@test --no-pager | grep -q "INFO: reload: peer changed hub=test interface=w1-paris .*changed=MTU"'

echo
echo "$ok OK, $failed failed."
[[ $failed -eq 0 ]]

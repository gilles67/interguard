#!/bin/sh
# Package script, run before removal and before upgrade (.deb and .rpm).
#
# On removal only (deb: "remove", rpm: 0), stops the running hubs and the
# exporter, since their binaries are about to go away. Upgrades leave them
# running.
set -e

case "$1" in
remove | 0)
	if [ -d /run/systemd/system ]; then
		systemctl stop 'interguard@*.service' interguard-exporter.service || true
	fi
	;;
esac
exit 0

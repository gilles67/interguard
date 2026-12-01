#!/bin/sh
# Package script, run before removal and before upgrade (.deb and .rpm).
#
# On removal only (deb: "remove", rpm: 0), stops the running hubs, since
# their binary is about to go away. Upgrades leave them running.
set -e

case "$1" in
remove | 0)
	if [ -d /run/systemd/system ]; then
		systemctl stop 'interguard@*.service' || true
	fi
	;;
esac
exit 0

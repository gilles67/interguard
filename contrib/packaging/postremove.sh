#!/bin/sh
# Package script, run after removal and after upgrade (.deb and .rpm).
#
# Reloads systemd once the unit is gone. On purge (deb only: apt purge),
# also removes the "enabled" links of every hub; /etc/interguard is removed
# by dpkg if it holds nothing but the packaged examples.
set -e

case "$1" in
purge)
	rm -f /etc/systemd/system/multi-user.target.wants/interguard@*.service \
		/etc/systemd/system/multi-user.target.wants/interguard-exporter.service
	;;
esac

if [ -d /run/systemd/system ]; then
	systemctl daemon-reload || true
fi
exit 0

#!/bin/sh
# Package script, run after removal and after upgrade (.deb and .rpm).
#
# Reloads systemd once the unit is gone. On purge (deb only: apt purge),
# also removes the "enabled" links of every hub; /etc/interguard is removed
# by dpkg if it holds nothing but the packaged examples.
set -e

profile=/etc/apparmor.d/usr.bin.interguard
case "$1" in
remove | purge)
	# Unload the AppArmor profile (.deb only). On remove, the profile stays
	# on disk as a conffile until purge.
	if [ -f "$profile" ] && command -v apparmor_parser >/dev/null 2>&1 &&
		[ -d /sys/kernel/security/apparmor ]; then
		apparmor_parser -R "$profile" >/dev/null 2>&1 || true
	fi
	;;
esac

case "$1" in
purge)
	rm -f /etc/systemd/system/multi-user.target.wants/interguard@*.service \
		/etc/systemd/system/multi-user.target.wants/interguard-exporter.service
	# The local include of the AppArmor profile is the administrator's, but
	# purge removes everything of the package.
	rm -f /etc/apparmor.d/local/usr.bin.interguard
	;;
esac

if [ -d /run/systemd/system ]; then
	systemctl daemon-reload || true
fi
exit 0

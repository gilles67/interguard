#!/bin/sh
# Package script, run after install and upgrade (.deb and .rpm).
#
# Reloads systemd so that it sees interguard@.service. Starts nothing: each
# hub is started by the administrator (systemctl enable --now interguard@wan1).
# Loads the AppArmor profile (.deb only, in complain mode) when AppArmor is
# enabled, and creates its local include for site additions.
set -e

# apparmor_enabled: AppArmor is enabled and its policy can be loaded here.
apparmor_enabled() {
	command -v apparmor_parser >/dev/null 2>&1 || return 1
	if command -v aa-enabled >/dev/null 2>&1; then
		aa-enabled --quiet 2>/dev/null
	else
		[ "$(cat /sys/module/apparmor/parameters/enabled 2>/dev/null)" = Y ] &&
			[ -d /sys/kernel/security/apparmor ]
	fi
}

profile=/etc/apparmor.d/usr.bin.interguard
if [ -f "$profile" ]; then
	# Site additions: a file of the administrator, never replaced.
	local_profile=/etc/apparmor.d/local/usr.bin.interguard
	if [ ! -e "$local_profile" ]; then
		mkdir -p /etc/apparmor.d/local
		printf '%s\n' "# Site-specific additions to the AppArmor profile of /usr/bin/interguard" \
			"# (/etc/apparmor.d/usr.bin.interguard), kept across upgrades. Then:" \
			"#   apparmor_parser -r /etc/apparmor.d/usr.bin.interguard" >"$local_profile"
	fi
	if apparmor_enabled; then
		apparmor_parser -r -T -W "$profile" ||
			echo "interguard: unable to load the AppArmor profile $profile (the hub runs unconfined)" >&2
	fi
fi

if [ -d /run/systemd/system ]; then
	systemctl daemon-reload || true

	# After an upgrade, running hubs still run the old binary: say so,
	# but do not restart them (that would cut the tunnels).
	running=$(systemctl list-units --plain --no-legend --state=running 'interguard@*.service' interguard-exporter.service 2>/dev/null | awk '{print $1}')
	if [ -n "$running" ]; then
		echo "interguard: these services still run the previous version; restart them when convenient:"
		for unit in $running; do
			echo "  systemctl restart $unit"
		done
	fi
fi
exit 0

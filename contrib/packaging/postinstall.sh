#!/bin/sh
# Package script, run after install and upgrade (.deb and .rpm).
#
# Reloads systemd so that it sees interguard@.service. Starts nothing: each
# hub is started by the administrator (systemctl enable --now interguard@wan1).
set -e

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

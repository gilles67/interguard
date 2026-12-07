# SPDX-License-Identifier: MIT
#
# Copyright (C) 2026 gilles67.
#
# Shared by tests/scale.sh and tests/soak.sh (sourced, never run): results
# directory, machine information, per-criterion verdicts, summary.txt and
# the tarball, written however the run ends (completed, failed, stopped by
# SIGINT/SIGTERM). See tests/LONGRUN.md.
#
#   lr_reexec "$@"          first thing: own mount namespace (and user and
#                           network namespaces when not root)
#   lr_start NAME           after the options: results directory, traps
#   lr_info TEXT            a line of machine.txt
#   lr_criterion NAME PASS|FAIL MEASURED THRESHOLD
#   lr_result TEXT          a measurement without threshold: results.txt
#   lr_progress TEXT        progress.txt (and stdout)
#   lr_done                 the run went to its end (not INCOMPLETE)
#   lr_cleanup              defined by the script: stops its processes
#                           (called once, before summary.txt is written)
#
# Variables: OUT (results directory, set by --out), LR_NAME.

PATH=$PATH:/usr/sbin:/sbin

# lr_reexec: runs the script again in its own mount namespace, so that its
# private /run (named network namespaces, UAPI sockets, locks) never touches
# the host's, and everything it creates goes away with it even if it is
# killed. As a normal user, also in a user and a network namespace: nothing
# on the host changes.
lr_reexec() {
	[[ -n ${IG_LONGRUN_NS:-} ]] && return
	export IG_LONGRUN_NS=1 IG_LONGRUN_UID
	IG_LONGRUN_UID=$(id -u)
	export IG_LONGRUN_CMD
	IG_LONGRUN_CMD=$(printf '%q ' "$0" "$@")
	if [[ $IG_LONGRUN_UID == 0 ]]; then
		exec unshare -m --propagation private "$0" "$@"
	fi
	exec unshare -Urnm --propagation private "$0" "$@"
}

# lr_private_run: a tmpfs on /run, in the script's own mount namespace only.
lr_private_run() {
	mount -t tmpfs none /run
	mkdir -p /run/netns
}

# lr_check NAME PASS|FAIL DETAIL: one line of --check-only.
lr_check_failed=0
lr_check() {
	printf '  %-7s  %-20s  %s\n' "$2" "$1" "$3"
	[[ $2 == OK ]] || lr_check_failed=1
}

# lr_check_common MIN_MEMORY_MIB TOOLS...: the checks of both scripts.
lr_check_common() {
	local need=$1 t avail
	shift
	if [[ $IG_LONGRUN_UID == 0 ]]; then
		lr_check root OK "running as root"
	else
		lr_check root OK "not root: runs in a user namespace (nothing on the host changes)"
	fi
	for t in "$@"; do
		if command -v "$t" >/dev/null; then
			lr_check "tool $t" OK "$(command -v "$t")"
		else
			lr_check "tool $t" MISSING "install it"
		fi
	done
	if [[ -c /dev/net/tun ]]; then
		lr_check "kernel: tun" OK "/dev/net/tun"
	else
		lr_check "kernel: tun" MISSING "modprobe tun"
	fi
	if ip link add lr-chk0 type veth peer name lr-chk1 2>/dev/null; then
		ip link del lr-chk0
		lr_check "kernel: veth" OK "veth pair created and deleted (private namespace)"
	else
		lr_check "kernel: veth" MISSING "modprobe veth"
	fi
	avail=$(awk '/^MemAvailable:/ { print int($2 / 1024) }' /proc/meminfo)
	if ((avail >= need)); then
		lr_check memory OK "$avail MiB available, $need MiB needed"
	else
		lr_check memory LOW "$avail MiB available, $need MiB needed"
	fi
}

lr_start() {
	LR_NAME=$1
	LR_START_UTC=$(date -u '+%Y-%m-%d %H:%M:%S UTC')
	LR_T0=$SECONDS
	LR_DONE=0
	LR_SIGNAL=""
	OUT=${OUT:-$PWD/longrun-results/$LR_NAME-$(date -u +%Y%m%dT%H%M%SZ)}
	mkdir -p "$OUT"
	OUT=$(cd "$OUT" && pwd)
	: >"$OUT/.criteria"
	echo "${IG_LONGRUN_CMD:-$0}" >"$OUT/command.txt"
	{
		echo "start: $LR_START_UTC"
		echo "uname -a: $(uname -a)"
		[[ -r /etc/os-release ]] && echo "os: $(. /etc/os-release && echo "$PRETTY_NAME")"
		echo "cpu: $(awk -F': ' '/^model name/ { print $2; exit }' /proc/cpuinfo), $(nproc) CPUs"
		echo "memory: $(awk '/^MemTotal:/ { t = $2 } /^MemAvailable:/ { a = $2 } END { printf "%.1f GiB total, %.1f GiB available at start", t / 1048576, a / 1048576 }' /proc/meminfo)"
		echo "go: $(go version 2>&1)"
		if [[ $IG_LONGRUN_UID == 0 ]]; then echo "run as: root"; else echo "run as: uid $IG_LONGRUN_UID, in a user namespace"; fi
	} >"$OUT/machine.txt"
	trap 'LR_SIGNAL=SIGINT; exit 130' INT
	trap 'LR_SIGNAL=SIGTERM; exit 143' TERM
	trap lr_finish EXIT
	echo "$LR_NAME: results in $OUT"
}

lr_info() { echo "$*" >>"$OUT/machine.txt"; }

lr_elapsed() { echo $((SECONDS - LR_T0)); }

lr_criterion() { # NAME PASS|FAIL MEASURED THRESHOLD
	printf '%s\t%s\t%s\t%s\n' "$2" "$1" "$3" "$4" >>"$OUT/.criteria"
	printf '  %-4s  %s: %s (%s)\n' "$2" "$1" "$3" "$4"
}

lr_result() {
	echo "$*" >>"$OUT/results.txt"
	echo "  $*"
}

lr_progress() {
	printf '%s  %s s  %s\n' "$(date -u '+%Y-%m-%d %H:%M:%S UTC')" "$(lr_elapsed)" "$*" >"$OUT/progress.txt"
	echo "$*"
}

lr_done() { LR_DONE=1; }

lr_finish() {
	local rc=$? verdict
	set +e
	trap - INT TERM EXIT
	if declare -F lr_cleanup >/dev/null; then lr_cleanup; fi
	if [[ $LR_DONE != 1 ]]; then
		verdict=INCOMPLETE
	elif grep -q '^FAIL' "$OUT/.criteria"; then
		verdict=FAIL
	else
		verdict=PASS
	fi
	{
		echo "$LR_NAME: $verdict"
		if [[ $verdict == INCOMPLETE ]]; then
			echo "stopped after $(lr_elapsed) s, by ${LR_SIGNAL:-an error (exit status $rc)}: the criteria below are those measured so far"
		fi
		echo
		echo "Criteria:"
		if [[ -s $OUT/.criteria ]]; then
			awk -F'\t' '{ printf "  %-5s %s\n        measured: %s; threshold: %s\n", $1, $2, $3, $4 }' "$OUT/.criteria"
		else
			echo "  (none measured)"
		fi
		echo
		if [[ -s $OUT/results.txt ]]; then
			echo "Measured:"
			sed 's/^/  /' "$OUT/results.txt"
			echo
		fi
		echo "start: $LR_START_UTC"
		echo "end:   $(date -u '+%Y-%m-%d %H:%M:%S UTC') ($(lr_elapsed) s)"
		echo "command: $(cat "$OUT/command.txt")"
		echo
		cat "$OUT/machine.txt"
	} >"$OUT/summary.txt"
	rm -f "$OUT/.criteria"
	echo
	cat "$OUT/summary.txt"
	tar -C "$(dirname "$OUT")" -czf "$OUT.tar.gz" "$(basename "$OUT")" &&
		echo "Results: $OUT.tar.gz"
	# Files written in a user namespace belong to the caller already; as
	# root under sudo, give them back to the user who ran sudo.
	if [[ -n ${SUDO_UID:-} ]]; then chown -R "$SUDO_UID:${SUDO_GID:-$SUDO_UID}" "$OUT" "$OUT.tar.gz" 2>/dev/null; fi
	[[ $verdict == PASS ]] && exit 0
	exit 1
}

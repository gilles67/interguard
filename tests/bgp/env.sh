#!/bin/bash
# SPDX-License-Identifier: MIT
#
# Copyright (C) 2026 gilles67.
#
# Usage: tests/bgp/env.sh COMMAND [ARG...]
#
# Runs COMMAND in the isolated environment of the BGP bench, so that the bench
# never touches the host:
#
# - a private mount namespace, with empty tmpfs on /run (network namespaces,
#   UAPI sockets, FRR sockets), /etc/frr, /var/lib/frr and /var/tmp/frr;
# - a PID namespace: when COMMAND exits, the kernel kills every process
#   started in the bench (daemons included), even after an error or Ctrl-C;
# - as a normal user, also a user namespace in which we are root (unshare -Ur),
#   so no sudo is needed;
# - FRR daemons run as root inside, and FRR insists that root belongs to the
#   frrvty group: a copy of /etc/group that says so is bind-mounted over
#   /etc/group, for this environment only.
#
# Everything (namespaces, daemons, mounts) disappears when COMMAND exits.

set -eu

if [[ ${IG_BENCH:-} == 1 ]]; then
	exec "$@" # already inside
fi

if [[ ${IG_BENCH_STAGE:-} != inside ]]; then
	opts=(--mount --propagation private --pid --fork --mount-proc)
	if [[ $(id -u) != 0 ]]; then
		opts+=(--user --map-root-user --net)
		export IG_BENCH_REAL_ROOT=0
	else
		# Real root: features such as ip vrf exec (cgroup BPF) work.
		export IG_BENCH_REAL_ROOT=1
	fi
	IG_BENCH_STAGE=inside exec unshare "${opts[@]}" "$0" "$@"
fi
unset IG_BENCH_STAGE

# Keep a modified /etc/group outside the tmpfs we are about to mount.
group=$(mktemp)
awk -F: -v OFS=: '$1 == "frrvty" { $4 = ($4 == "" ? "root" : $4 ",root") } { print }' /etc/group >"$group"

mount -t tmpfs -o mode=755 tmpfs /run
mkdir -p /run/netns /run/frr /run/wireguard
mv "$group" /run/igbench-group
mount --bind /run/igbench-group /etc/group

for dir in /etc/frr /var/lib/frr /var/tmp/frr; do
	[[ -d $dir ]] || mkdir -p "$dir"
	mount -t tmpfs -o mode=755 tmpfs "$dir"
done

export IG_BENCH=1
# Not exec: this shell is PID 1 of the bench, and PID 1 ignores Ctrl-C. As a
# child, COMMAND gets Ctrl-C normally; when it ends, this shell exits and the
# kernel kills whatever is left.
"$@"

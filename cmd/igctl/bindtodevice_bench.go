//go:build linux && interguard_bench

/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package main

// Test builds only (go build -tags interguard_bench), for the BGP bench when
// it cannot use ip vrf exec, whose cgroup BPF program needs real root: as
// conn/bindtodevice_bench.go does for the hubs' UDP sockets, the exporter's
// listening socket is bound to INTERGUARD_BENCH_BIND_DEVICE, as ip vrf exec
// would bind it to its VRF. Production builds do not contain this file.

import (
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

func init() {
	device := os.Getenv("INTERGUARD_BENCH_BIND_DEVICE")
	if device == "" {
		return
	}
	listenConfig.Control = func(network, address string, c syscall.RawConn) error {
		var err error
		if cerr := c.Control(func(fd uintptr) { err = unix.BindToDevice(int(fd), device) }); cerr != nil {
			return cerr
		}
		return err
	}
}

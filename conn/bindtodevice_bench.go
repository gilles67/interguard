//go:build linux && interguard_bench

/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package conn

// Test builds only (go build -tags interguard_bench), for the BGP bench when
// it cannot use ip vrf exec, whose cgroup BPF program needs real root.
//
// If INTERGUARD_BENCH_BIND_DEVICE is set, every UDP socket is bound to that
// device with SO_BINDTODEVICE, which is what the BPF program of ip vrf exec
// does (it sets sk_bound_dev_if when the socket is created). Production
// builds do not contain this file.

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
	controlFns = append(controlFns, func(network, address string, c syscall.RawConn) error {
		var err error
		c.Control(func(fd uintptr) {
			err = unix.BindToDevice(int(fd), device)
		})
		return err
	})
}

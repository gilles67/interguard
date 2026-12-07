//go:build linux && interguard_bench

/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package hubstate

// Test builds only (build tag interguard_bench), for the BGP bench when it
// cannot use ip vrf exec: its hubs are bound to their WAN VRF with
// INTERGUARD_BENCH_BIND_DEVICE (conn/bindtodevice_bench.go) instead of the
// cgroup of ip vrf exec, so the VRF is read from their environment.
// Production builds never read another process's environment (the AppArmor
// profile does not allow it). Only interguard processes are read: status
// also lists other UAPI sockets (wireguard-go), whose environment is none of
// its business and which the profile refuses to read (ptrace).

import (
	"bytes"
	"fmt"
	"os"
	"strings"
)

const envBenchBindDevice = "INTERGUARD_BENCH_BIND_DEVICE"

func init() {
	benchProcessVRF = func(pid int) string {
		comm, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", pid))
		if err != nil || strings.TrimSpace(string(comm)) != "interguard" {
			return ""
		}
		b, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", pid))
		if err != nil {
			return ""
		}
		for _, kv := range bytes.Split(b, []byte{0}) {
			if v, ok := strings.CutPrefix(string(kv), envBenchBindDevice+"="); ok {
				return v
			}
		}
		return ""
	}
}

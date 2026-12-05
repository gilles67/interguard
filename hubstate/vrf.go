//go:build !windows

/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package hubstate

import (
	"bytes"
	"fmt"
	"os"
	"strings"
)

// envBenchBindDevice is read by test builds of the conn package (build tag
// interguard_bench), which bind sockets to that device like ip vrf exec.
const envBenchBindDevice = "INTERGUARD_BENCH_BIND_DEVICE"

// ProcessVRF returns the VRF whose routing the sockets of process pid follow,
// or "" for the default VRF. ip vrf exec runs a process in the cgroup
// ".../vrf/NAME", which is how `ip vrf identify` finds it too.
func ProcessVRF(pid int) string {
	if b, err := os.ReadFile(fmt.Sprintf("/proc/%d/cgroup", pid)); err == nil {
		if vrf := vrfFromCgroup(string(b)); vrf != "" {
			return vrf
		}
	}
	// Test builds of the BGP bench emulate ip vrf exec with a variable.
	if b, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", pid)); err == nil {
		for _, kv := range bytes.Split(b, []byte{0}) {
			if v, ok := strings.CutPrefix(string(kv), envBenchBindDevice+"="); ok {
				return v
			}
		}
	}
	return ""
}

// vrfFromCgroup extracts NAME from a /proc/PID/cgroup line ending in /vrf/NAME.
func vrfFromCgroup(cgroup string) string {
	for _, line := range strings.Split(cgroup, "\n") {
		if i := strings.LastIndex(line, "/vrf/"); i >= 0 {
			if name := line[i+len("/vrf/"):]; name != "" && !strings.Contains(name, "/") {
				return name
			}
		}
	}
	return ""
}

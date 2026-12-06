//go:build !windows

/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package hubstate

import (
	"fmt"
	"os"
	"strings"
)

// benchProcessVRF is set in bench builds only (vrf_bench.go).
var benchProcessVRF func(pid int) string

// ProcessVRF returns the VRF whose routing the sockets of process pid follow,
// or "" for the default VRF. ip vrf exec runs a process in the cgroup
// ".../vrf/NAME", which is how `ip vrf identify` finds it too.
func ProcessVRF(pid int) string {
	if b, err := os.ReadFile(fmt.Sprintf("/proc/%d/cgroup", pid)); err == nil {
		if vrf := vrfFromCgroup(string(b)); vrf != "" {
			return vrf
		}
	}
	// Bench builds emulate ip vrf exec with a variable (vrf_bench.go).
	if benchProcessVRF != nil {
		return benchProcessVRF(pid)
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

//go:build linux && interguard_bench

/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package hubstate

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// TestBenchProcessVRFOnlyInterguard: the bench fallback reads the WAN VRF
// from the environment of interguard processes only. Other processes behind
// a UAPI socket (wireguard-go) are left alone: the AppArmor profile refuses
// to read their environment, and every refusal fails the root tests.
func TestBenchProcessVRFOnlyInterguard(t *testing.T) {
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("no sleep command")
	}
	// The kernel names a process (comm) after the file it executes.
	dir := t.TempDir()
	hub := filepath.Join(dir, "interguard")
	other := filepath.Join(dir, "wireguard-go")
	for _, link := range []string{hub, other} {
		if err := os.Symlink(sleep, link); err != nil {
			t.Fatal(err)
		}
	}
	start := func(path string) int {
		cmd := exec.Command(path, "30")
		cmd.Env = append(os.Environ(), envBenchBindDevice+"=vrf-bench")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
		return cmd.Process.Pid
	}
	hubPID, otherPID := start(hub), start(other)
	// Until exec is done, the child still has the test's name.
	deadline := time.Now().Add(5 * time.Second)
	for ProcessVRF(hubPID) == "" && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := ProcessVRF(hubPID); got != "vrf-bench" {
		t.Errorf("interguard process: VRF %q, want vrf-bench", got)
	}
	if got := ProcessVRF(otherPID); got != "" {
		t.Errorf("wireguard-go process: VRF %q read from its environment, want none", got)
	}
}

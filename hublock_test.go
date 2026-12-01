//go:build !windows

/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLockHub(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(ENV_RUN_DIR, filepath.Join(dir, "run"))

	first, err := lockHub("wan1")
	if err != nil {
		t.Fatal(err)
	}
	pid, _ := os.ReadFile(filepath.Join(dir, "run", "wan1.lock"))
	if strings.TrimSpace(string(pid)) != fmt.Sprint(os.Getpid()) {
		t.Errorf("lock file holds %q, want our pid", pid)
	}

	// A second instance of the same hub is refused, with the pid.
	if _, err := lockHub("wan1"); err == nil ||
		!strings.Contains(err.Error(), fmt.Sprintf("hub wan1 is already running (pid %d)", os.Getpid())) {
		t.Errorf("second lock: %v", err)
	}
	if err := checkHubNotRunning("wan1"); err == nil {
		t.Error("checkHubNotRunning should fail while wan1 runs")
	}

	// Another hub is independent.
	other, err := lockHub("wan2")
	if err != nil {
		t.Fatalf("wan2: %v", err)
	}
	other.Close()

	// Once released (the process exits), the leftover file does not block.
	first.Close()
	if err := checkHubNotRunning("wan1"); err != nil {
		t.Errorf("after release: %v", err)
	}
}

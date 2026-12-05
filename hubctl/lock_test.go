//go:build !windows

/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package hubctl

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLockHub(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(EnvRunDir, filepath.Join(dir, "run"))

	first, err := Lock("wan1")
	if err != nil {
		t.Fatal(err)
	}
	pid, _ := os.ReadFile(filepath.Join(dir, "run", "wan1.lock"))
	if strings.TrimSpace(string(pid)) != fmt.Sprint(os.Getpid()) {
		t.Errorf("lock file holds %q, want our pid", pid)
	}

	// A second instance of the same hub is refused, with the pid.
	if _, err := Lock("wan1"); err == nil ||
		!strings.Contains(err.Error(), fmt.Sprintf("hub wan1 is already running (pid %d)", os.Getpid())) {
		t.Errorf("second lock: %v", err)
	}
	if err := CheckNotRunning("wan1"); err == nil {
		t.Error("CheckNotRunning should fail while wan1 runs")
	}

	// Another hub is independent.
	other, err := Lock("wan2")
	if err != nil {
		t.Fatalf("wan2: %v", err)
	}
	other.Close()

	// Once released (the process exits), the leftover file does not block.
	first.Close()
	if err := CheckNotRunning("wan1"); err != nil {
		t.Errorf("after release: %v", err)
	}
}

func TestKnownNames(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(EnvRunDir, dir)
	if names, err := KnownNames(); err != nil || len(names) != 0 {
		t.Fatalf("empty dir: %v, %v", names, err)
	}
	for _, f := range []string{"wan2.lock", "wan1.lock", "wan1.reload", "other"} {
		os.WriteFile(filepath.Join(dir, f), nil, 0o644)
	}
	if names, _ := KnownNames(); strings.Join(names, ",") != "wan1,wan2" {
		t.Errorf("names %v", names)
	}
}

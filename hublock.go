//go:build !windows

/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

const (
	// ENV_RUN_DIR overrides the directory of hub lock files.
	ENV_RUN_DIR       = "INTERGUARD_RUN_DIR"
	defaultRunDir     = "/run/interguard"
	lockFileSuffix    = ".lock"
	errAlreadyRunning = "hub %s is already running"
)

func runDir() string {
	if dir := os.Getenv(ENV_RUN_DIR); dir != "" {
		return dir
	}
	return defaultRunDir
}

// lockHub takes the lock of a hub, /run/interguard/HUB.lock, and writes the
// process ID in it. The lock is an flock: the kernel releases it when the
// process exits, even on a crash, so a leftover file never blocks a restart.
// Keep the returned file open for as long as the hub runs.
func lockHub(hubName string) (*os.File, error) {
	dir := runDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, hubName+lockFileSuffix)
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, unix.EWOULDBLOCK) {
			msg := fmt.Sprintf(errAlreadyRunning, hubName)
			if pid, _ := os.ReadFile(path); len(pid) > 0 {
				msg += fmt.Sprintf(" (pid %s)", strings.TrimSpace(string(pid)))
			}
			return nil, fmt.Errorf("%s; lock %s", msg, path)
		}
		return nil, fmt.Errorf("unable to lock %s: %w", path, err)
	}
	if err := f.Truncate(0); err == nil {
		fmt.Fprintf(f, "%d\n", os.Getpid())
	}
	return f, nil
}

// checkHubNotRunning reports an error if the hub is running, without keeping
// the lock. The daemonizing parent uses it to fail early.
func checkHubNotRunning(hubName string) error {
	f, err := lockHub(hubName)
	if err != nil {
		return err
	}
	return f.Close()
}

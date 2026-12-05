//go:build !windows

/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

// Package hubctl holds what the commands that control running hubs share
// (interguard, igctl): hub names, the hub lock and PID in /run/interguard,
// and the reload client.
package hubctl

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

const (
	// EnvRunDir overrides the directory of hub lock and reload files.
	EnvRunDir         = "INTERGUARD_RUN_DIR"
	defaultRunDir     = "/run/interguard"
	lockFileSuffix    = ".lock"
	maxNameLen        = 64
	nameUnsupported   = "/ \t\n"
	errAlreadyRunning = "hub %s is already running"
)

// RunDir is the directory of hub lock and reload files.
func RunDir() string {
	if dir := os.Getenv(EnvRunDir); dir != "" {
		return dir
	}
	return defaultRunDir
}

// Lock takes the lock of a hub, /run/interguard/HUB.lock, and writes the
// process ID in it. The lock is an flock: the kernel releases it when the
// process exits, even on a crash, so a leftover file never blocks a restart.
// Keep the returned file open for as long as the hub runs.
func Lock(hubName string) (*os.File, error) {
	dir := RunDir()
	if err := os.MkdirAll(dir, 0o755); err != nil { // #nosec G301 -- /run/interguard holds no secret: locks with PIDs, reload results
		return nil, err
	}
	path := filepath.Join(dir, hubName+lockFileSuffix)
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644) // #nosec G302 G304 -- a PID, readable on purpose; path from a checked hub name
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, unix.EWOULDBLOCK) {
			msg := fmt.Sprintf(errAlreadyRunning, hubName)
			if pid, _ := os.ReadFile(path); len(pid) > 0 { // #nosec G304 -- the lock file just opened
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

// CheckNotRunning reports an error if the hub is running, without keeping
// the lock. The daemonizing parent uses it to fail early.
func CheckNotRunning(hubName string) error {
	f, err := Lock(hubName)
	if err != nil {
		return err
	}
	return f.Close()
}

// EnvConfigDir overrides the directory of hub config files.
const EnvConfigDir = "INTERGUARD_CONFIG_DIR"

// ConfigPath is the config file of a hub: /etc/interguard/HUB.conf.
func ConfigPath(hubName string) string {
	dir := os.Getenv(EnvConfigDir)
	if dir == "" {
		dir = "/etc/interguard"
	}
	return filepath.Join(dir, hubName+".conf")
}

// CheckName checks a hub name, which names its config file and UAPI socket.
func CheckName(hubName string) error {
	if hubName == "" || len(hubName) > maxNameLen || strings.ContainsAny(hubName, nameUnsupported) {
		return fmt.Errorf("invalid hub name %q: use a short name such as wan1", hubName)
	}
	return nil
}

// KnownNames lists the hubs that have a lock file in RunDir, sorted: those
// running now and those that ran since boot (a stopped hub leaves its lock
// file, unlocked).
func KnownNames() ([]string, error) {
	paths, err := filepath.Glob(filepath.Join(RunDir(), "*"+lockFileSuffix))
	if err != nil {
		return nil, err
	}
	var names []string
	for _, p := range paths {
		name := strings.TrimSuffix(filepath.Base(p), lockFileSuffix)
		if CheckName(name) == nil {
			names = append(names, name)
		}
	}
	return names, nil
}

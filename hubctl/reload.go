//go:build !windows

/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package hubctl

// Live reload: the hub reloads its config file on SIGHUP and writes the
// result to /run/interguard/HUB.reload; Reload (`interguard reload HUB`,
// `igctl reload HUB`) sends the signal and waits for a result newer than it.

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

const reloadFileSuffix = ".reload"

// ReloadWait is how long Reload waits for the result.
var ReloadWait = 30 * time.Second

// ReloadResult is the content of /run/interguard/HUB.reload.
type ReloadResult struct {
	Started  time.Time
	Finished time.Time
	OK       bool
	Summary  string   // on success
	Errors   []string // on failure, one line each
}

// ReloadPath is the file a hub writes its reload results to.
func ReloadPath(hubName string) string {
	return filepath.Join(RunDir(), hubName+reloadFileSuffix)
}

// WriteReloadResult replaces the hub's reload file atomically.
func WriteReloadResult(hubName string, r ReloadResult) error {
	var b strings.Builder
	fmt.Fprintf(&b, "started=%s\nfinished=%s\n", r.Started.UTC().Format(time.RFC3339Nano), r.Finished.UTC().Format(time.RFC3339Nano))
	if r.OK {
		fmt.Fprintf(&b, "result=ok\nsummary=%s\n", r.Summary)
	} else {
		b.WriteString("result=failed\n")
		for _, e := range r.Errors {
			fmt.Fprintf(&b, "error=%s\n", e)
		}
	}
	path := ReloadPath(hubName)
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+hubName+".reload-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // no-op after the rename
	if _, err := tmp.WriteString(b.String()); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// ReadReloadResult reads the hub's reload file. A missing file gives a zero
// result and no error.
func ReadReloadResult(hubName string) (ReloadResult, error) {
	var r ReloadResult
	data, err := os.ReadFile(ReloadPath(hubName))
	if errors.Is(err, fs.ErrNotExist) {
		return r, nil
	}
	if err != nil {
		return r, err
	}
	sc := bufio.NewScanner(strings.NewReader(string(data)))
	for sc.Scan() {
		k, v, _ := strings.Cut(sc.Text(), "=")
		switch k {
		case "started":
			r.Started, _ = time.Parse(time.RFC3339Nano, v)
		case "finished":
			r.Finished, _ = time.Parse(time.RFC3339Nano, v)
		case "result":
			r.OK = v == "ok"
		case "summary":
			r.Summary = v
		case "error":
			r.Errors = append(r.Errors, v)
		}
	}
	return r, nil
}

// Reload sends SIGHUP to the running hub and waits for the result, printed
// on stdout (success) or stderr. It returns the exit code: 0 on success, 1 on
// failure, 2 for an invalid hub name.
func Reload(hubName string, stdout, stderr io.Writer) int {
	if err := CheckName(hubName); err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	pid, err := RunningPID(hubName)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}

	sent := time.Now()
	if err := unix.Kill(pid, unix.SIGHUP); err != nil {
		fmt.Fprintf(stderr, "unable to signal hub %s (pid %d): %v\n", hubName, pid, err)
		return 1
	}
	deadline := sent.Add(ReloadWait)
	for {
		r, err := ReadReloadResult(hubName)
		if err != nil {
			fmt.Fprintf(stderr, "unable to read the reload result: %v\n", err)
			return 1
		}
		// A reload that started before the signal may miss the latest file:
		// the signal makes the hub reload once more after it.
		if r.Started.After(sent) {
			if r.OK {
				fmt.Fprintf(stdout, "hub %s reloaded: %s\n", hubName, r.Summary)
				return 0
			}
			fmt.Fprintf(stderr, "hub %s: reload failed, the hub keeps running:\n", hubName)
			for _, e := range r.Errors {
				fmt.Fprintf(stderr, "  %s\n", e)
			}
			return 1
		}
		if time.Now().After(deadline) {
			fmt.Fprintf(stderr, "hub %s: no reload result after %v (see the hub's log)\n", hubName, ReloadWait)
			return 1
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// RunningPID returns the PID of the running hub, read from its lock file.
// It fails if the hub is not running, that is if nobody holds the lock.
func RunningPID(hubName string) (int, error) {
	path := filepath.Join(RunDir(), hubName+lockFileSuffix)
	f, err := os.Open(path) // #nosec G304 -- the lock file of a checked hub name in RunDir
	if errors.Is(err, fs.ErrNotExist) {
		return 0, fmt.Errorf("hub %s is not running (no %s)", hubName, path)
	}
	if err != nil {
		return 0, err
	}
	defer f.Close()
	if err := unix.Flock(int(f.Fd()), unix.LOCK_SH|unix.LOCK_NB); err == nil {
		return 0, fmt.Errorf("hub %s is not running (%s is not locked)", hubName, path)
	} else if !errors.Is(err, unix.EWOULDBLOCK) {
		return 0, fmt.Errorf("unable to check %s: %w", path, err)
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return 0, err
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 {
		return 0, fmt.Errorf("hub %s: no PID in %s", hubName, path)
	}
	return pid, nil
}

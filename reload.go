//go:build !windows

/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package main

// Live reload: the hub reloads its config file on SIGHUP and writes the
// result to /run/interguard/HUB.reload; `interguard reload HUB` sends the
// signal and waits for a result newer than it.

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

	"github.com/gilles67/interguard/config"
	"github.com/gilles67/interguard/hub"
	"github.com/gilles67/interguard/iglog"
	"golang.org/x/sys/unix"
)

const reloadFileSuffix = ".reload"

// reloadWait is how long `interguard reload` waits for the result.
var reloadWait = 30 * time.Second

// reloadResult is the content of /run/interguard/HUB.reload.
type reloadResult struct {
	started  time.Time
	finished time.Time
	ok       bool
	summary  string   // on success
	errors   []string // on failure, one line each
}

func reloadPath(hubName string) string {
	return filepath.Join(runDir(), hubName+reloadFileSuffix)
}

// writeReloadResult replaces the hub's reload file atomically.
func writeReloadResult(hubName string, r reloadResult) error {
	var b strings.Builder
	fmt.Fprintf(&b, "started=%s\nfinished=%s\n", r.started.UTC().Format(time.RFC3339Nano), r.finished.UTC().Format(time.RFC3339Nano))
	if r.ok {
		fmt.Fprintf(&b, "result=ok\nsummary=%s\n", r.summary)
	} else {
		b.WriteString("result=failed\n")
		for _, e := range r.errors {
			fmt.Fprintf(&b, "error=%s\n", e)
		}
	}
	path := reloadPath(hubName)
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+hubName+".reload-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // no-op after the rename
	if _, err := tmp.WriteString(b.String()); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// readReloadResult reads the hub's reload file. A missing file gives a zero
// result and no error.
func readReloadResult(hubName string) (reloadResult, error) {
	var r reloadResult
	data, err := os.ReadFile(reloadPath(hubName))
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
			r.started, _ = time.Parse(time.RFC3339Nano, v)
		case "finished":
			r.finished, _ = time.Parse(time.RFC3339Nano, v)
		case "result":
			r.ok = v == "ok"
		case "summary":
			r.summary = v
		case "error":
			r.errors = append(r.errors, v)
		}
	}
	return r, nil
}

// reloadHub reloads the hub's config file and records the result. It runs
// in the hub's signal goroutine, so reloads never overlap.
func reloadHub(h *hub.Hub, hubName, path string, log *iglog.Logger) {
	r := reloadResult{started: time.Now()}
	log.Info("reload: reading the config file", "file", path)
	cfg, err := config.Load(path)
	if err == nil {
		for _, w := range cfg.Warnings {
			log.Warn("reload: config warning", "file", path, "line", w.Line, "warning", w.Msg)
		}
		r.summary, err = h.Reload(cfg)
	}
	r.finished = time.Now()
	if err != nil {
		r.errors = strings.Split(err.Error(), "\n")
		for _, line := range r.errors {
			log.Error("reload failed, the hub keeps running", "error", line)
		}
	} else {
		r.ok = true
		log.Info("reload: done", "summary", r.summary)
	}
	if err := writeReloadResult(hubName, r); err != nil {
		log.Error("unable to write the reload result", "file", reloadPath(hubName), "error", err)
	}
}

// runReload implements `interguard reload HUB-NAME`: it sends SIGHUP to the
// running hub and waits for the result. Exit code 0 on success, 1 on
// failure, 2 on wrong usage.
func runReload(args []string, stdout, stderr io.Writer) int {
	if len(args) != 1 {
		fmt.Fprintf(stderr, "Usage: %s reload HUB-NAME\n", os.Args[0])
		return 2
	}
	hubName := args[0]
	if err := checkHubName(hubName); err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	pid, err := runningHubPID(hubName)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}

	sent := time.Now()
	if err := unix.Kill(pid, unix.SIGHUP); err != nil {
		fmt.Fprintf(stderr, "unable to signal hub %s (pid %d): %v\n", hubName, pid, err)
		return 1
	}
	deadline := sent.Add(reloadWait)
	for {
		r, err := readReloadResult(hubName)
		if err != nil {
			fmt.Fprintf(stderr, "unable to read the reload result: %v\n", err)
			return 1
		}
		// A reload that started before the signal may miss the latest file:
		// the signal makes the hub reload once more after it.
		if r.started.After(sent) {
			if r.ok {
				fmt.Fprintf(stdout, "hub %s reloaded: %s\n", hubName, r.summary)
				return 0
			}
			fmt.Fprintf(stderr, "hub %s: reload failed, the hub keeps running:\n", hubName)
			for _, e := range r.errors {
				fmt.Fprintf(stderr, "  %s\n", e)
			}
			return 1
		}
		if time.Now().After(deadline) {
			fmt.Fprintf(stderr, "hub %s: no reload result after %v (see the hub's log)\n", hubName, reloadWait)
			return 1
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// runningHubPID returns the PID of the running hub, read from its lock file.
// It fails if the hub is not running, that is if nobody holds the lock.
func runningHubPID(hubName string) (int, error) {
	path := filepath.Join(runDir(), hubName+lockFileSuffix)
	f, err := os.Open(path)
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

//go:build !windows

/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package main

import (
	"bytes"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestReloadResultFile(t *testing.T) {
	t.Setenv(ENV_RUN_DIR, t.TempDir())
	if r, err := readReloadResult("wan1"); err != nil || !r.started.IsZero() {
		t.Fatalf("no file: %+v, %v", r, err)
	}
	start := time.Now()
	in := reloadResult{started: start, finished: start.Add(time.Second), errors: []string{"wan1.conf:3: bad", "second line"}}
	if err := writeReloadResult("wan1", in); err != nil {
		t.Fatal(err)
	}
	out, err := readReloadResult("wan1")
	if err != nil {
		t.Fatal(err)
	}
	if !out.started.Equal(start) || out.ok || strings.Join(out.errors, "|") != "wan1.conf:3: bad|second line" {
		t.Errorf("got %+v", out)
	}
	// Replaced, not appended; no temporary file left.
	if err := writeReloadResult("wan1", reloadResult{started: start, ok: true, summary: "no change"}); err != nil {
		t.Fatal(err)
	}
	if out, _ := readReloadResult("wan1"); !out.ok || out.summary != "no change" || len(out.errors) != 0 {
		t.Errorf("got %+v", out)
	}
	if entries, _ := os.ReadDir(runDir()); len(entries) != 1 {
		t.Errorf("files left: %v", entries)
	}
}

func TestReloadNotRunning(t *testing.T) {
	t.Setenv(ENV_RUN_DIR, t.TempDir())
	var stdout, stderr bytes.Buffer
	if code := runReload([]string{"wan1"}, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "hub wan1 is not running") {
		t.Errorf("code %d, stderr %q", code, stderr.String())
	}
	// A lock file left by a stopped hub is not held: still not running.
	if err := os.WriteFile(filepath.Join(runDir(), "wan1.lock"), []byte("1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	stderr.Reset()
	if code := runReload([]string{"wan1"}, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "is not locked") {
		t.Errorf("code %d, stderr %q", code, stderr.String())
	}
	if code := runReload(nil, &stdout, &stderr); code != 2 {
		t.Errorf("usage: code %d", code)
	}
	if code := runReload([]string{"a/b"}, &stdout, &stderr); code != 2 {
		t.Errorf("bad name: code %d", code)
	}
}

// TestReloadCommand runs `interguard reload` against this test process,
// which holds the hub lock and answers SIGHUP like a hub.
func TestReloadCommand(t *testing.T) {
	t.Setenv(ENV_RUN_DIR, t.TempDir())
	lock, err := lockHub("wan1")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()

	hup := make(chan os.Signal, 1)
	signal.Notify(hup, unix.SIGHUP)
	defer signal.Stop(hup)
	results := make(chan reloadResult, 3)
	go func() {
		for range hup {
			r := <-results
			r.started = time.Now()
			r.finished = r.started
			writeReloadResult("wan1", r)
		}
	}()

	// A result older than the signal is not taken for the answer.
	writeReloadResult("wan1", reloadResult{started: time.Now().Add(-time.Minute), ok: true, summary: "old"})

	results <- reloadResult{ok: true, summary: "1 changed; 2 peers untouched"}
	var stdout, stderr bytes.Buffer
	if code := runReload([]string{"wan1"}, &stdout, &stderr); code != 0 ||
		stdout.String() != "hub wan1 reloaded: 1 changed; 2 peers untouched\n" {
		t.Errorf("code %d, stdout %q, stderr %q", code, stdout.String(), stderr.String())
	}

	results <- reloadResult{errors: []string{"ListenPort changed: restart the hub (systemctl restart interguard@wan1)"}}
	stdout.Reset()
	if code := runReload([]string{"wan1"}, &stdout, &stderr); code != 1 ||
		!strings.Contains(stderr.String(), "reload failed, the hub keeps running:\n  ListenPort changed: restart the hub") {
		t.Errorf("code %d, stderr %q", code, stderr.String())
	}

	// No answer: give up after reloadWait.
	reloadWait = 300 * time.Millisecond
	defer func() { reloadWait = 30 * time.Second }()
	signal.Stop(hup)
	signal.Ignore(unix.SIGHUP)
	defer signal.Reset(unix.SIGHUP)
	stderr.Reset()
	if code := runReload([]string{"wan1"}, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "no reload result after 300ms") {
		t.Errorf("code %d, stderr %q", code, stderr.String())
	}
}

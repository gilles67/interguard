//go:build !windows

/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package hubctl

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
	t.Setenv(EnvRunDir, t.TempDir())
	if r, err := ReadReloadResult("wan1"); err != nil || !r.Started.IsZero() {
		t.Fatalf("no file: %+v, %v", r, err)
	}
	start := time.Now()
	in := ReloadResult{Started: start, Finished: start.Add(time.Second), Errors: []string{"wan1.conf:3: bad", "second line"}}
	if err := WriteReloadResult("wan1", in); err != nil {
		t.Fatal(err)
	}
	out, err := ReadReloadResult("wan1")
	if err != nil {
		t.Fatal(err)
	}
	if !out.Started.Equal(start) || out.OK || strings.Join(out.Errors, "|") != "wan1.conf:3: bad|second line" {
		t.Errorf("got %+v", out)
	}
	// Replaced, not appended; no temporary file left.
	if err := WriteReloadResult("wan1", ReloadResult{Started: start, OK: true, Summary: "no change"}); err != nil {
		t.Fatal(err)
	}
	if out, _ := ReadReloadResult("wan1"); !out.OK || out.Summary != "no change" || len(out.Errors) != 0 {
		t.Errorf("got %+v", out)
	}
	if entries, _ := os.ReadDir(RunDir()); len(entries) != 1 {
		t.Errorf("files left: %v", entries)
	}
}

func TestReloadNotRunning(t *testing.T) {
	t.Setenv(EnvRunDir, t.TempDir())
	var stdout, stderr bytes.Buffer
	if code := Reload("wan1", &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "hub wan1 is not running") {
		t.Errorf("code %d, stderr %q", code, stderr.String())
	}
	// A lock file left by a stopped hub is not held: still not running.
	if err := os.WriteFile(filepath.Join(RunDir(), "wan1.lock"), []byte("1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	stderr.Reset()
	if code := Reload("wan1", &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "is not locked") {
		t.Errorf("code %d, stderr %q", code, stderr.String())
	}
	if code := Reload("a/b", &stdout, &stderr); code != 2 {
		t.Errorf("bad name: code %d", code)
	}
}

// TestReloadCommand runs Reload against this test process,
// which holds the hub lock and answers SIGHUP like a hub.
func TestReloadCommand(t *testing.T) {
	t.Setenv(EnvRunDir, t.TempDir())
	lock, err := Lock("wan1")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()

	hup := make(chan os.Signal, 1)
	signal.Notify(hup, unix.SIGHUP)
	defer signal.Stop(hup)
	results := make(chan ReloadResult, 3)
	go func() {
		for range hup {
			r := <-results
			r.Started = time.Now()
			r.Finished = r.Started
			WriteReloadResult("wan1", r)
		}
	}()

	// A result older than the signal is not taken for the answer.
	WriteReloadResult("wan1", ReloadResult{Started: time.Now().Add(-time.Minute), OK: true, Summary: "old"})

	results <- ReloadResult{OK: true, Summary: "1 changed; 2 peers untouched"}
	var stdout, stderr bytes.Buffer
	if code := Reload("wan1", &stdout, &stderr); code != 0 ||
		stdout.String() != "hub wan1 reloaded: 1 changed; 2 peers untouched\n" {
		t.Errorf("code %d, stdout %q, stderr %q", code, stdout.String(), stderr.String())
	}

	results <- ReloadResult{Errors: []string{"ListenPort changed: restart the hub (systemctl restart interguard@wan1)"}}
	stdout.Reset()
	if code := Reload("wan1", &stdout, &stderr); code != 1 ||
		!strings.Contains(stderr.String(), "reload failed, the hub keeps running:\n  ListenPort changed: restart the hub") {
		t.Errorf("code %d, stderr %q", code, stderr.String())
	}

	// No answer: give up after ReloadWait.
	ReloadWait = 300 * time.Millisecond
	defer func() { ReloadWait = 30 * time.Second }()
	signal.Stop(hup)
	signal.Ignore(unix.SIGHUP)
	defer signal.Reset(unix.SIGHUP)
	stderr.Reset()
	if code := Reload("wan1", &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "no reload result after 300ms") {
		t.Errorf("code %d, stderr %q", code, stderr.String())
	}
}

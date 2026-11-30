//go:build !windows

/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckExample(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := runCheck([]string{"examples/wan1.conf"}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit code %d, stderr:\n%s", code, stderr.String())
	}
	out := stdout.String()
	for _, want := range []string{
		"examples/wan1.conf: OK",
		"public key     nBqa9pQZoo82OOXB8+0ZayeIEdcrgbJ1StyINQrVNT8=",
		"2 interfaces would be created:",
		"\nw1-paris\n",
		"address        169.254.10.1/30, fe80::1/64",
		"\nw1-lyon\n",
		"source filter  169.254.11.2/32, fe80::/64, 10.20.0.0/16",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "rjjnSCfLT") {
		t.Errorf("output leaks the private key:\n%s", out)
	}
}

func TestCheckInvalid(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bad.conf")
	if err := os.WriteFile(path, []byte("[Hub]\nPrivateKey = abc\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if code := runCheck([]string{path}, &stdout, &stderr); code != 1 {
		t.Errorf("exit code %d, want 1", code)
	}
	if stdout.Len() != 0 || !strings.Contains(stderr.String(), path+":2: PrivateKey") {
		t.Errorf("stdout:\n%s\nstderr:\n%s", stdout.String(), stderr.String())
	}
}

func TestCheckUsage(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := runCheck(nil, &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), "Usage:") {
		t.Errorf("exit code %d, stderr:\n%s", code, stderr.String())
	}
}

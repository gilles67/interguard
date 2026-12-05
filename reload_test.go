//go:build !windows

/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/gilles67/interguard/hubctl"
)

func TestReloadUsage(t *testing.T) {
	t.Setenv(hubctl.EnvRunDir, t.TempDir())
	var stdout, stderr bytes.Buffer
	if code := runReload(nil, &stdout, &stderr); code != 2 {
		t.Errorf("no hub: code %d", code)
	}
	if code := runReload([]string{"wan1", "wan2"}, &stdout, &stderr); code != 2 {
		t.Errorf("two hubs: code %d", code)
	}
	stderr.Reset()
	if code := runReload([]string{"wan1"}, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "hub wan1 is not running") {
		t.Errorf("code %d, stderr %q", code, stderr.String())
	}
}

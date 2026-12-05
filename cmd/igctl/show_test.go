//go:build !windows

/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package main

import (
	"bytes"
	"flag"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gilles67/interguard/hubstate"
)

var update = flag.Bool("update", false, "rewrite the golden files in testdata/")

// testHub is the hub of hubstate's golden test: three peers, one in a VRF
// of its own, one inheriting the overlay VRF, one without interface.
func testHub(t *testing.T) *hubstate.Hub {
	t.Helper()
	f, err := os.Open("../../hubstate/testdata/get.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	h, err := hubstate.Parse("wan1", f)
	if err != nil {
		t.Fatal(err)
	}
	h.PID, h.WANVRF = 4242, "vrf-wan1"
	return h
}

func TestShowGolden(t *testing.T) {
	h := testHub(t)
	var b bytes.Buffer
	printHub(&b, h, time.Unix(1764540000, 0).Add(3*time.Minute+12*time.Second))
	golden := "testdata/show.txt"
	if *update {
		if err := os.WriteFile(golden, b.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if b.String() != string(want) {
		t.Errorf("got:\n%s\nwant (%s, go test -update to rewrite):\n%s", b.String(), golden, want)
	}
	// No key material.
	for _, secret := range []string{"ae38e748", "6d0aa760", "rjjnSCfL"} {
		if strings.Contains(b.String(), secret) {
			t.Errorf("show prints key material %s", secret)
		}
	}
}

func TestShowFormats(t *testing.T) {
	for d, want := range map[time.Duration]string{
		0: "", time.Second: "1 second", 62 * time.Second: "1 minute, 2 seconds",
		25*time.Hour + 2*time.Second: "1 day, 1 hour, 2 seconds",
	} {
		if got := duration(d); got != want {
			t.Errorf("duration(%v) = %q, want %q", d, got, want)
		}
	}
	for n, want := range map[uint64]string{0: "0 B", 1023: "1023 B", 1024: "1.00 KiB", 1258291: "1.20 MiB", 5 << 40: "5.00 TiB"} {
		if got := byteCount(n); got != want {
			t.Errorf("byteCount(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestShowNotRunning(t *testing.T) {
	code, out, stderr := igctl("", "show", "ig-no-such-hub")
	if code != 1 || out != "" || !strings.Contains(stderr, "hub ig-no-such-hub is not running (no socket ") {
		t.Errorf("%d %q %q", code, out, stderr)
	}
	// --json: still the status --json document.
	code, out, _ = igctl("", "show", "--json", "ig-no-such-hub")
	if code != 1 || !strings.Contains(out, `"schema": 1`) || !strings.Contains(out, `"hubs": []`) {
		t.Errorf("%d %q", code, out)
	}
	if code, _, _ := igctl("", "show", "--jsn"); code != 2 {
		t.Errorf("unknown option: %d", code)
	}
	if code, _, _ := igctl("", "show", "a/b"); code != 2 {
		t.Errorf("bad hub name: %d", code)
	}
}

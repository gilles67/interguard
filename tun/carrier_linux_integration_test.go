//go:build integration

/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package tun

// Run as root in a throwaway netns, e.g.: unshare -Urn go test -tags integration ./tun

import (
	"net"
	"os"
	"os/exec"
	"testing"
	"time"
)

func TestSetCarrier(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root: run with unshare -Urn")
	}
	dev, err := CreateTUN("ig-carrier", 1420)
	if err != nil {
		t.Fatal(err)
	}
	defer dev.Close()
	native := dev.(*NativeTun)
	if out, err := exec.Command("ip", "link", "set", "ig-carrier", "up").CombinedOutput(); err != nil {
		t.Fatalf("ip link set up: %v: %s", err, out)
	}

	running := func() bool {
		iface, err := net.InterfaceByName("ig-carrier")
		if err != nil {
			t.Fatal(err)
		}
		return iface.Flags&net.FlagRunning != 0
	}
	// The kernel publishes carrier changes through linkwatch, which may
	// delay them by up to about a second.
	wait := func(want bool) {
		t.Helper()
		for i := 0; i < 300; i++ {
			if running() == want {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("running = %v, want %v", !want, want)
	}

	wait(true) // a new TUN has carrier
	if err := native.SetCarrier(false); err != nil {
		t.Fatal(err)
	}
	wait(false)
	if err := native.SetCarrier(true); err != nil {
		t.Fatal(err)
	}
	wait(true)
}

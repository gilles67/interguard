//go:build integration && linux

/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package tun

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// TestNetlinkOverflowKeepsTUN: when the netlink socket a TUN listens on
// overflows (ENOBUFS: with one TUN per peer, every link event of the
// namespace reaches every TUN), the TUN keeps working. It used to report
// the overflow as a read error, which stopped the peer's reader for good
// (found by tests/scale.sh with 200 peers).
func TestNetlinkOverflowKeepsTUN(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root: run with unshare -Urn")
	}
	dev, err := CreateTUN("ig-overflow", 1420)
	if err != nil {
		t.Fatal(err)
	}
	defer dev.Close()
	nt := dev.(*NativeTun)
	// The smallest receive buffer: a burst of link events overflows it.
	if err := unix.SetsockoptInt(nt.netlinkSock, unix.SOL_SOCKET, unix.SO_RCVBUF, 0); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"addr", "add", "10.77.0.1/24", "dev", "ig-overflow"},
		{"link", "set", "ig-overflow", "up"},
	} {
		if out, err := exec.Command("ip", args...).CombinedOutput(); err != nil {
			t.Fatalf("ip %v: %v: %s", args, err, out)
		}
	}

	// A burst of link events: 200 dummy interfaces created and deleted.
	batch := ""
	for i := 0; i < 200; i++ {
		batch += fmt.Sprintf("link add igov%d type dummy\n", i)
	}
	for i := 0; i < 200; i++ {
		batch += fmt.Sprintf("link del igov%d\n", i)
	}
	cmd := exec.Command("ip", "-batch", "-")
	cmd.Stdin = strings.NewReader(batch)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ip -batch: %v: %s", err, out)
	}

	// The TUN still delivers what the kernel routes to it.
	c, err := net.Dial("udp4", "10.77.0.2:9")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	got := make(chan error, 1)
	go func() {
		bufs := [][]byte{make([]byte, 65535)}
		sizes := []int{0}
		for {
			n, err := dev.Read(bufs, sizes, 0)
			if err != nil {
				got <- err
				return
			}
			if n > 0 && sizes[0] >= 20 && bufs[0][9] == unix.IPPROTO_UDP {
				got <- nil
				return
			}
		}
	}()
	deadline := time.After(5 * time.Second)
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case err := <-got:
			if err != nil {
				t.Fatalf("TUN read failed after the netlink overflow: %v", err)
			}
			return
		case <-tick.C:
			c.Write([]byte("ping"))
		case <-deadline:
			t.Fatal("no packet read from the TUN")
		}
	}
}

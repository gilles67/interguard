/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package device

import (
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gilles67/interguard/conn"
	"github.com/gilles67/interguard/tun/tuntest"
)

// getKey returns the first value of key in the device's get=1 reply, after
// the line starting with after (empty: from the start).
func getKey(t *testing.T, dev *Device, after, key string) string {
	t.Helper()
	s, err := dev.IpcGet()
	if err != nil {
		t.Fatal(err)
	}
	if after != "" {
		i := strings.Index(s, after)
		if i < 0 {
			t.Fatalf("no %q in get=1:\n%s", after, s)
		}
		s = s[i:]
	}
	for _, line := range strings.Split(s, "\n") {
		if v, ok := strings.CutPrefix(line, key+"="); ok {
			return v
		}
	}
	t.Fatalf("no %s in get=1:\n%s", key, s)
	return ""
}

// waitKey waits until key has the value want.
func waitKey(t *testing.T, dev *Device, after, key, want string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		got := getKey(t, dev, after, key)
		if got == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s=%s, want %s", key, got, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// initiation returns a handshake initiation of random content, with macs
// from gen: a valid mac1, and a valid mac2 once gen holds a cookie.
func initiation(gen *CookieGenerator) []byte {
	msg := make([]byte, MessageInitiationSize)
	rand.Read(msg)
	binary.LittleEndian.PutUint32(msg, MessageInitiationType)
	gen.AddMacs(msg)
	return msg
}

// TestCountersHandshakeAbuse sends crafted handshake messages to a hub from
// a plain UDP socket: an invalid mac1, then, under load, messages without
// mac2 (answered by a cookie reply) and a burst with a valid mac2 (rate
// limited).
func TestCountersHandshakeAbuse(t *testing.T) {
	h := genHub(t)
	hub := h.hub
	c, err := net.DialUDP("udp4", nil, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: int(hub.net.port)})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	if got := getKey(t, hub, "", "invalid_mac1_packets"); got != "0" {
		t.Fatalf("invalid_mac1_packets=%s at start", got)
	}
	if got := getKey(t, hub, "", "under_load"); got != "false" {
		t.Fatalf("under_load=%s at start", got)
	}

	// Garbage mac1.
	var junk CookieGenerator
	junk.Init(NoisePublicKey{1})
	for i := 0; i < 3; i++ {
		c.Write(initiation(&junk))
	}
	waitKey(t, hub, "", "invalid_mac1_packets", "3")

	// Under load: a valid mac1 without mac2 gets a cookie reply.
	var gen CookieGenerator
	gen.Init(hub.staticIdentity.publicKey)
	hub.setUnderLoad(time.Now())
	c.Write(initiation(&gen))
	waitKey(t, hub, "", "cookie_replies_sent", "1")
	if got := getKey(t, hub, "", "under_load"); got != "true" {
		t.Errorf("under_load=%s while under load", got)
	}
	buf := make([]byte, 1500)
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	n, err := c.Read(buf)
	if err != nil || n != MessageCookieReplySize {
		t.Fatalf("no cookie reply: %d bytes, %v", n, err)
	}
	var reply MessageCookieReply
	if err := reply.unmarshal(buf[:n]); err != nil || !gen.ConsumeReply(&reply) {
		t.Fatalf("invalid cookie reply: %v", err)
	}

	// With the cookie, mac2 is valid: the rate limiter lets a burst through,
	// then refuses.
	for i := 0; i < 100; i++ {
		hub.setUnderLoad(time.Now())
		c.Write(initiation(&gen))
	}
	deadline := time.Now().Add(5 * time.Second)
	for getKey(t, hub, "", "rate_limited_handshakes") == "0" {
		if time.Now().After(deadline) {
			t.Fatal("no handshake rate limited")
		}
		hub.setUnderLoad(time.Now())
		c.Write(initiation(&gen))
		time.Sleep(time.Millisecond)
	}
	if got := getKey(t, hub, "", "invalid_mac1_packets"); got != "3" {
		t.Errorf("invalid_mac1_packets=%s, want 3 (valid mac1 counted)", got)
	}
	if got := getKey(t, hub, "", "under_load_seconds"); got == "0.000" {
		t.Errorf("under_load_seconds=%s after a load period", got)
	}
}

func TestUnderLoadTime(t *testing.T) {
	dev := NewDevice(nil, nil, testLogger("dev"))
	defer dev.Close()
	t0 := time.Unix(1764540000, 0)
	at := func(s float64) time.Time { return t0.Add(time.Duration(s * float64(time.Second))) }
	check := func(now float64, total time.Duration, active bool) {
		t.Helper()
		if got, a := dev.underLoadTime(at(now)); got != total || a != active {
			t.Errorf("at %vs: %v, %v; want %v, %v", now, got, a, total, active)
		}
	}
	check(0, 0, false)
	dev.setUnderLoad(at(0))   // a period starts, until 1s
	dev.setUnderLoad(at(0.5)) // goes on, until 1.5s
	check(1, time.Second, true)
	check(3, 1500*time.Millisecond, false) // ended at 1.5s
	dev.setUnderLoad(at(5))                // a second period
	check(5.25, 1750*time.Millisecond, true)
	check(10, 2500*time.Millisecond, false)
}

func TestCountersCarrierAndTimeouts(t *testing.T) {
	fastCarrier(t)
	h := genHub(t)
	key0 := fmt.Sprintf("public_key=%x", h.remoteKeys[0][:])
	key1 := fmt.Sprintf("public_key=%x", h.remoteKeys[1][:])

	// The initial down is not a change.
	expectCarrier(t, h, 0, false, "waiting")
	if got := getKey(t, h.hub, key0, "carrier_down_changes"); got != "0" {
		t.Errorf("carrier_down_changes=%s after attach", got)
	}
	transit(t, h.hubTUNs[0], h.remoteTUNs[0], tuntest.Ping(remoteIP, hubIP))
	expectCarrier(t, h, 0, true, "handshake completed")
	if err := h.hub.Down(); err != nil {
		t.Fatal(err)
	}
	expectCarrier(t, h, 0, false, "hub is down")
	if got := getKey(t, h.hub, key0, "carrier_up_changes"); got != "1" {
		t.Errorf("carrier_up_changes=%s, want 1", got)
	}
	if got := getKey(t, h.hub, key0, "carrier_down_changes"); got != "1" {
		t.Errorf("carrier_down_changes=%s, want 1", got)
	}
	if err := h.hub.Up(); err != nil {
		t.Fatal(err)
	}

	// Remote 1 is gone: the hub's initiation goes unanswered, and is
	// retried after RekeyTimeout.
	h.remotes[1].Close()
	h.hubTUNs[1].Outbound <- tuntest.Ping(remoteIP, hubIP)
	if got := getKey(t, h.hub, key1, "handshake_timeouts"); got != "0" {
		t.Errorf("handshake_timeouts=%s at start", got)
	}
	deadline := time.Now().Add(RekeyTimeout + 3*time.Second)
	for getKey(t, h.hub, key1, "handshake_timeouts") == "0" {
		if time.Now().After(deadline) {
			t.Fatal("no handshake timeout counted")
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// TestProcessKeys: get=1 reports the process's goroutines, heap, open file
// descriptors and resident memory, and they follow what the process does.
func TestProcessKeys(t *testing.T) {
	dev := NewDevice(nil, conn.NewDefaultBind(), testLogger("hub"))
	defer dev.Close()
	num := func(key string) uint64 {
		t.Helper()
		n, err := strconv.ParseUint(getKey(t, dev, "", key), 10, 64)
		if err != nil || n == 0 {
			t.Fatalf("%s=%q", key, getKey(t, dev, "", key))
		}
		return n
	}
	g0, fd0 := num("process_goroutines"), num("process_open_fds")
	num("process_heap_bytes")
	num("process_resident_bytes")

	// Ten more goroutines and ten more files are seen.
	stop := make(chan struct{})
	for i := 0; i < 10; i++ {
		go func() { <-stop }()
	}
	var files []*os.File
	for i := 0; i < 10; i++ {
		f, err := os.Open(os.DevNull)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, f)
	}
	if g := num("process_goroutines"); g < g0+10 {
		t.Errorf("goroutines %d, want >= %d", g, g0+10)
	}
	if fd := num("process_open_fds"); fd < fd0+10 {
		t.Errorf("open fds %d, want >= %d", fd, fd0+10)
	}
	close(stop)
	for _, f := range files {
		f.Close()
	}
}

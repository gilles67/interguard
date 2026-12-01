/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package device

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gilles67/interguard/tun"
	"github.com/gilles67/interguard/tun/tuntest"
)

// carrierTUN records the carrier changes of a TUN.
type carrierTUN struct {
	tun.Device
	states chan bool
}

func (c *carrierTUN) SetCarrier(up bool) error {
	c.states <- up
	return nil
}

// fastCarrier makes carrier checks frequent for the duration of a test.
func fastCarrier(t *testing.T) {
	old := carrierCheckInterval
	carrierCheckInterval = 20 * time.Millisecond
	t.Cleanup(func() { carrierCheckInterval = old })
}

// expectCarrier waits for the next carrier change and checks it.
func expectCarrier(t *testing.T, h *hubTest, i int, want bool, reason string) {
	t.Helper()
	select {
	case got := <-h.carriers[i].states:
		if got != want {
			t.Fatalf("peer %d: carrier set to %v, want %v", i, got, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("peer %d: carrier not set to %v", i, want)
	}
	up, why := h.hubPeers[i].Carrier()
	if up != want || !strings.Contains(why, reason) {
		t.Errorf("peer %d: Carrier() = %v, %q; want %v, %q", i, up, why, want, reason)
	}
}

// noCarrierChange expects no carrier change for a short while.
func noCarrierChange(t *testing.T, h *hubTest, i int) {
	t.Helper()
	select {
	case got := <-h.carriers[i].states:
		t.Errorf("peer %d: unexpected carrier change to %v", i, got)
	case <-time.After(200 * time.Millisecond):
	}
}

func TestCarrierFollowsHandshake(t *testing.T) {
	goroutineLeakCheck(t)
	fastCarrier(t)
	h := genHub(t)

	var mu sync.Mutex
	var notified []string
	h.hubPeers[0].SetCarrierFunc(func(up bool, reason string) {
		mu.Lock()
		defer mu.Unlock()
		notified = append(notified, reason)
	})

	// Down when the TUN is attached, up after the first handshake.
	expectCarrier(t, h, 0, false, "waiting for a handshake")
	expectCarrier(t, h, 1, false, "waiting for a handshake")
	transit(t, h.hubTUNs[0], h.remoteTUNs[0], tuntest.Ping(remoteIP, hubIP))
	expectCarrier(t, h, 0, true, "handshake completed")
	noCarrierChange(t, h, 1) // no handshake with peer 1 yet

	// Up stays up while nothing changes.
	noCarrierChange(t, h, 0)

	// The device going down takes the carrier down.
	if err := h.hub.Down(); err != nil {
		t.Fatal(err)
	}
	expectCarrier(t, h, 0, false, "hub is down")
	if err := h.hub.Up(); err != nil {
		t.Fatal(err)
	}
	noCarrierChange(t, h, 0) // keys were cleared: still down
	transit(t, h.hubTUNs[0], h.remoteTUNs[0], tuntest.Ping(remoteIP, hubIP))
	expectCarrier(t, h, 0, true, "handshake completed")

	mu.Lock()
	defer mu.Unlock()
	if len(notified) != 3 {
		t.Errorf("CarrierFunc called %d times, want 3: %q", len(notified), notified)
	}
}

func TestCarrierDeadTimeout(t *testing.T) {
	goroutineLeakCheck(t)
	fastCarrier(t)
	h := genHub(t)
	expectCarrier(t, h, 0, false, "waiting")
	h.hubPeers[0].SetDeadTimeout(300 * time.Millisecond)

	transit(t, h.hubTUNs[0], h.remoteTUNs[0], tuntest.Ping(remoteIP, hubIP))
	expectCarrier(t, h, 0, true, "handshake completed")

	// The remote goes silent: down after the dead timeout.
	start := time.Now()
	expectCarrier(t, h, 0, false, "nothing received for 300ms")
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("carrier went down after %v, want about 300ms", d)
	}

	// The remote talks again on the same session: up.
	transit(t, h.remoteTUNs[0], h.hubTUNs[0], tuntest.Ping(hubIP, remoteIP))
	expectCarrier(t, h, 0, true, "receiving on the current session")

	// Disabling the dead timeout keeps it up.
	h.hubPeers[0].SetDeadTimeout(0)
	noCarrierChange(t, h, 0)
}

func TestCarrierSessionExpired(t *testing.T) {
	fastCarrier(t)
	h := genHub(t)
	expectCarrier(t, h, 0, false, "waiting")
	transit(t, h.hubTUNs[0], h.remoteTUNs[0], tuntest.Ping(remoteIP, hubIP))
	expectCarrier(t, h, 0, true, "handshake completed")

	// Expire the session as upstream does when keys change: its nonces are
	// used up (RejectAfterMessages). Keypair fields other than atomics must
	// not be written once the keypair is in use.
	p := h.hubPeers[0]
	p.ExpireCurrentKeypairs()
	p.kickCarrier()
	expectCarrier(t, h, 0, false, "session expired")
}

func TestCarrierUAPIGet(t *testing.T) {
	fastCarrier(t)
	h := genHub(t)
	expectCarrier(t, h, 0, false, "waiting")
	transit(t, h.hubTUNs[0], h.remoteTUNs[0], tuntest.Ping(remoteIP, hubIP))
	expectCarrier(t, h, 0, true, "handshake completed")

	got, err := h.hub.IpcGet()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"interface_name=loopbackTun1\ncarrier=up\ncarrier_reason=handshake completed\n",
		"interface_name=loopbackTun1\ncarrier=down\ncarrier_reason=waiting for a handshake\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("IpcGet lacks %q:\n%s", want, got)
		}
	}
	// Standard devices do not report the InterGuard keys.
	if got, _ := h.remotes[0].IpcGet(); strings.Contains(got, "carrier") {
		t.Errorf("standard device reports carrier:\n%s", got)
	}
}

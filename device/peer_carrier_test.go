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

// TestCarrierLateRoutine: on a loaded machine, the carrier goroutine may
// first run after the first handshake. That handshake must still bring the
// carrier up, with a dead timeout too. The hook holds every carrier goroutine
// back until the handshake is done (the CI failure of TestCarrierDeadTimeout
// on a two-CPU runner, made deterministic).
func TestCarrierLateRoutine(t *testing.T) {
	fastCarrier(t)
	release := make(chan struct{})
	testHookCarrierStart = func() { <-release }
	t.Cleanup(func() { testHookCarrierStart = nil })
	var once sync.Once
	releaseAll := func() { once.Do(func() { close(release) }) }
	t.Cleanup(releaseAll) // before the hub closes (cleanups run last first)

	h := genHub(t)
	expectCarrier(t, h, 0, false, "waiting") // set by AttachTUN itself
	h.hubPeers[0].SetDeadTimeout(300 * time.Millisecond)
	transit(t, h.hubTUNs[0], h.remoteTUNs[0], tuntest.Ping(remoteIP, hubIP))

	releaseAll() // the goroutines run only now, after the handshake
	expectCarrier(t, h, 0, true, "handshake completed")
}

func TestCarrierStep(t *testing.T) {
	k1, k2 := new(Keypair), new(Keypair)
	for _, tc := range []struct {
		name                   string
		last, cur              carrierSample
		received, newHandshake bool
	}{
		{"nothing", carrierSample{rx: 10, handshake: 5, keypair: k1}, carrierSample{rx: 10, handshake: 5, keypair: k1}, false, false},
		{"data", carrierSample{rx: 10, handshake: 5, keypair: k1}, carrierSample{rx: 50, handshake: 5, keypair: k1}, true, false},
		{"handshake time", carrierSample{rx: 10, handshake: 5, keypair: k1}, carrierSample{rx: 10, handshake: 6, keypair: k1}, true, true},
		// The keypair is set before the handshake time is stored: a check in
		// between sees the new session first.
		{"new keypair, time not stored yet", carrierSample{rx: 0}, carrierSample{rx: 92, keypair: k1}, true, true},
		{"rekey", carrierSample{rx: 10, handshake: 5, keypair: k1}, carrierSample{rx: 10, handshake: 5, keypair: k2}, true, true},
		{"keypair cleared", carrierSample{rx: 10, handshake: 5, keypair: k1}, carrierSample{rx: 10, handshake: 5}, false, false},
	} {
		received, newHandshake := carrierStep(tc.last, tc.cur)
		if received != tc.received || newHandshake != tc.newHandshake {
			t.Errorf("%s: received %v, new handshake %v; want %v, %v", tc.name, received, newHandshake, tc.received, tc.newHandshake)
		}
	}
}

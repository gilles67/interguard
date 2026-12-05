/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package device

// InterGuard: the carrier of a peer's own TUN follows the peer's session.
//
// The carrier is down until a handshake completes, and goes down again when
// no valid session is left (keys older than RejectAfterTime, or nonces used
// up), when nothing was received from the peer for its dead timeout, or when
// the device is down. Without carrier, Linux reports NO-CARRIER and routing
// daemons stop using the link.
//
// A goroutine per peer re-evaluates the state every carrierCheckInterval,
// and right away when a handshake completes. "Received" means any
// authenticated packet from the peer, seen as a change of peer.rxBytes.

import (
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gilles67/interguard/tun"
)

// carrierCheckInterval is how often carriers are re-evaluated. Tests lower it.
var carrierCheckInterval = time.Second

// carrierSetter is implemented by TUNs that can change their carrier, such as
// tun.NativeTun on Linux.
type carrierSetter interface {
	SetCarrier(up bool) error
}

// CarrierFunc is called after every carrier change of a peer's TUN.
type CarrierFunc func(up bool, reason string)

type peerCarrier struct {
	mu          sync.Mutex
	known       bool // the carrier has been set at least once
	up          bool
	reason      string
	ioctlFailed bool // SetCarrier failed once; do not log it again

	deadTimeout atomic.Int64 // nanoseconds, 0: off
	notify      atomic.Pointer[CarrierFunc]
	run         atomic.Pointer[carrierRun]
}

// carrierRun is the state shared with the carrier goroutine.
type carrierRun struct {
	kick chan struct{} // re-evaluate now
	done chan struct{} // closed when the TUN is closed
}

// SetDeadTimeout sets how long the peer may stay silent before its carrier
// goes down. Zero disables the check: only the session state counts.
// Detection relies on packets from the peer, so the peer should send
// keepalives more often than that (PersistentKeepalive on its side).
func (peer *Peer) SetDeadTimeout(d time.Duration) {
	peer.iface.carrier.deadTimeout.Store(int64(d))
	peer.kickCarrier()
}

// SetCarrierFunc sets a function called after every carrier change.
func (peer *Peer) SetCarrierFunc(f CarrierFunc) {
	peer.iface.carrier.notify.Store(&f)
}

// Carrier returns the carrier state of the peer's own TUN and the reason for
// it. It is false for peers without their own TUN.
func (peer *Peer) Carrier() (up bool, reason string) {
	c := &peer.iface.carrier
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.up, c.reason
}

// kickCarrier asks the carrier goroutine to re-evaluate the state now.
func (peer *Peer) kickCarrier() {
	if run := peer.iface.carrier.run.Load(); run != nil {
		select {
		case run.kick <- struct{}{}:
		default:
		}
	}
}

// startCarrier sets the carrier down and starts the carrier goroutine. It is
// called by AttachTUN, with the device IPC lock held.
func (peer *Peer) startCarrier(t tun.Device) {
	run := &carrierRun{kick: make(chan struct{}, 1), done: make(chan struct{})}
	peer.iface.carrier.run.Store(run)
	peer.applyCarrier(t, false, "waiting for a handshake")
	peer.device.state.stopping.Add(1)
	go peer.routineCarrier(t, run)
}

// stopCarrier stops the carrier goroutine. It is called by closeTUN.
func (peer *Peer) stopCarrier() {
	if run := peer.iface.carrier.run.Load(); run != nil {
		close(run.done)
	}
}

func (peer *Peer) routineCarrier(t tun.Device, run *carrierRun) {
	defer peer.device.state.stopping.Done()

	ticker := time.NewTicker(carrierCheckInterval)
	defer ticker.Stop()
	lastRx := peer.rxBytes.Load()
	lastHandshake := peer.lastHandshakeNano.Load()
	var lastRxTime time.Time // zero: nothing received yet

	for {
		select {
		case <-run.done:
			return
		case <-ticker.C:
		case <-run.kick:
		}
		now := time.Now()
		if rx := peer.rxBytes.Load(); rx != lastRx {
			lastRx, lastRxTime = rx, now
		}
		// A completed handshake is a reception too, even if rxBytes is
		// updated a bit later (responder side).
		hs := peer.lastHandshakeNano.Load()
		newHandshake := hs != lastHandshake
		if newHandshake {
			lastHandshake, lastRxTime = hs, now
		}
		up, reason := peer.carrierWanted(now, lastRxTime, newHandshake)
		peer.applyCarrier(t, up, reason)
	}
}

// carrierWanted decides the carrier state.
func (peer *Peer) carrierWanted(now, lastRx time.Time, newHandshake bool) (bool, string) {
	if !peer.isRunning.Load() {
		return false, "hub is down"
	}
	peer.keypairs.RLock()
	kp := peer.keypairs.current
	peer.keypairs.RUnlock()
	if kp == nil {
		return false, "waiting for a handshake"
	}
	if now.Sub(kp.created) >= RejectAfterTime || kp.sendNonce.Load() >= RejectAfterMessages {
		return false, "session expired"
	}
	if d := time.Duration(peer.iface.carrier.deadTimeout.Load()); d > 0 && now.Sub(lastRx) > d {
		return false, fmt.Sprintf("nothing received for %v", d)
	}
	if newHandshake {
		return true, "handshake completed"
	}
	return true, "receiving on the current session"
}

// applyCarrier sets the carrier, and logs and notifies when it changes.
func (peer *Peer) applyCarrier(t tun.Device, up bool, reason string) {
	if peer.iface.removed.Load() {
		return
	}
	c := &peer.iface.carrier
	c.mu.Lock()
	changed := !c.known || c.up != up
	if changed {
		peer.countCarrier(up, !c.known)
		c.known, c.up, c.reason = true, up, reason
	} else if !up {
		c.reason = reason // keep the most precise reason for status
	}
	var setErr error
	if changed {
		if cs, ok := t.(carrierSetter); ok {
			if setErr = cs.SetCarrier(up); setErr != nil && c.ioctlFailed {
				setErr = nil // already reported
			} else if setErr != nil {
				c.ioctlFailed = true
			}
		}
	}
	c.mu.Unlock()
	if !changed {
		return
	}

	name, _ := t.Name()
	state := "down"
	if up {
		state = "up"
	}
	if setErr != nil {
		peer.device.log.Errorf("%v - Interface %s: unable to set carrier: %v", peer, name, setErr)
	}
	peer.device.log.Verbosef("%v - Interface %s: carrier %s (%s)", peer, name, state, reason)
	if f := c.notify.Load(); f != nil {
		(*f)(up, reason)
	}
}

// ipcGetCarrier appends the InterGuard keys of a peer to a UAPI get reply.
func (peer *Peer) ipcGetCarrier(sendf func(format string, args ...any)) {
	t := peer.tunDevice()
	if t == nil {
		return
	}
	if name, err := t.Name(); err == nil {
		sendf("interface_name=%s", name)
	}
	up, reason := peer.Carrier()
	state := "down"
	if up {
		state = "up"
	}
	sendf("carrier=%s", state)
	sendf("carrier_reason=%s", reason)
}

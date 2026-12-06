/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package device

// InterGuard: counters for monitoring, reported by UAPI get=1 after the
// standard keys (wg ignores them) and turned into Prometheus metrics by
// igctl. The hooks in upstream files are one line each.

import (
	"sync"
	"sync/atomic"
	"time"
)

// deviceCounters are the counters of a device (a hub).
type deviceCounters struct {
	invalidMAC1  atomic.Uint64 // handshake messages dropped for an invalid mac1
	rateLimited  atomic.Uint64 // handshake messages refused by the rate limiter
	cookieReplys atomic.Uint64 // cookie replies sent (under load, mac2 missing)
	unknownPeer  atomic.Uint64 // handshake initiations from a key that is not a peer

	// Time spent under load. A period starts when the handshake queue
	// fills and ends UnderLoadAfterTime after it last did, at
	// rate.underLoadUntil.
	loadMu    sync.Mutex
	loadStart int64 // UnixNano start of the last period, 0: never
	loadTotal int64 // nanoseconds of the periods before it
}

// peerCounters are the counters of a peer.
type peerCounters struct {
	carrierUps        atomic.Uint64 // carrier changes to up
	carrierDowns      atomic.Uint64 // carrier changes to down (not the initial down)
	handshakeTimeouts atomic.Uint64 // initiations that got no answer in time
	restores          atomic.Uint64 // repairs of the interface after outside changes
}

// setUnderLoad marks the device under load from now on, for
// UnderLoadAfterTime, and counts the time. It replaces the store of
// rate.underLoadUntil in IsUnderLoad.
func (device *Device) setUnderLoad(now time.Time) {
	next := now.Add(UnderLoadAfterTime).UnixNano()
	if device.rate.underLoadUntil.Load() > now.UnixNano() {
		device.rate.underLoadUntil.Store(next) // the current period goes on
		return
	}
	c := &device.counters
	c.loadMu.Lock()
	defer c.loadMu.Unlock()
	if until := device.rate.underLoadUntil.Load(); until <= now.UnixNano() {
		// A new period: the previous one ended at until.
		if c.loadStart != 0 {
			c.loadTotal += until - c.loadStart
		}
		c.loadStart = now.UnixNano()
	}
	device.rate.underLoadUntil.Store(next)
}

// underLoadTime returns the total time spent under load up to now, and
// whether the device is under load now.
func (device *Device) underLoadTime(now time.Time) (time.Duration, bool) {
	c := &device.counters
	c.loadMu.Lock()
	defer c.loadMu.Unlock()
	until := device.rate.underLoadUntil.Load()
	total := c.loadTotal
	if c.loadStart != 0 {
		total += min(until, now.UnixNano()) - c.loadStart
	}
	return time.Duration(total), until > now.UnixNano()
}

// countUnknownPeer counts a handshake initiation, valid for our key (mac1),
// whose sender's static key is not a peer's; peer is what LookupPeer gave.
// The static key is not authenticated yet at that point: the count is of
// initiations claiming an unknown key (a site with a wrong key, or a probe).
func (device *Device) countUnknownPeer(peer *Peer) {
	if peer == nil {
		device.counters.unknownPeer.Add(1)
	}
}

// countCarrier counts a carrier change of the peer's TUN; first is the
// initial state set when the TUN is attached, which is not a change.
func (peer *Peer) countCarrier(up, first bool) {
	switch {
	case first:
	case up:
		peer.iface.counters.carrierUps.Add(1)
	default:
		peer.iface.counters.carrierDowns.Add(1)
	}
}

// ipcGetCounters appends the device counters to a UAPI get reply.
func (device *Device) ipcGetCounters(sendf func(format string, args ...any)) {
	c := &device.counters
	sendf("invalid_mac1_packets=%d", c.invalidMAC1.Load())
	sendf("rate_limited_handshakes=%d", c.rateLimited.Load())
	sendf("cookie_replies_sent=%d", c.cookieReplys.Load())
	sendf("unknown_peer_handshakes=%d", c.unknownPeer.Load())
	total, now := device.underLoadTime(time.Now())
	sendf("under_load_seconds=%.3f", total.Seconds())
	sendf("under_load=%t", now)
	ipcGetProcess(sendf)
}

// ipcGetCounters appends the counters of a peer to a UAPI get reply. The
// carrier counters are only for peers with their own TUN.
func (peer *Peer) ipcGetCounters(sendf func(format string, args ...any)) {
	c := &peer.iface.counters
	sendf("handshake_timeouts=%d", c.handshakeTimeouts.Load())
	if peer.tunDevice() != nil {
		sendf("carrier_up_changes=%d", c.carrierUps.Load())
		sendf("carrier_down_changes=%d", c.carrierDowns.Load())
	}
	if peer.iface.link.name != "" {
		sendf("interface_restores=%d", c.restores.Load())
	}
}

/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package device

// InterGuard: one TUN per peer.
//
// A peer with its own TUN bypasses AllowedIPs: every packet read from its TUN
// is sent to it, and every packet received from it is written to its TUN,
// whatever the addresses. Anti-spoofing on a peer interface is left to the
// firewall (docs/operations.md, "Anti-spoofing").

import (
	"errors"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"syscall"

	"github.com/gilles67/interguard/tun"
)

// peerTUN is the network interface of one peer.
type peerTUN struct {
	mu      sync.Mutex // serializes AttachTUN and closeTUN
	dev     atomic.Pointer[tunRef]
	removed atomic.Bool // the peer was removed: its TUN is closed for good
	mtu     atomic.Int32
	carrier peerCarrier                // see peer_carrier.go
	link    peerLink                   // set through UAPI, see uapi_interguard.go
	status  atomic.Pointer[LinkStatus] // see peer_restore.go; nil: zero

	counters peerCounters // see counters.go
}

// tunRef boxes a tun.Device so that it fits in an atomic.Pointer.
type tunRef struct{ tun.Device }

// AttachTUN gives the peer its own TUN. From then on, packets read from t are
// sent to this peer without any AllowedIPs lookup, and packets received from
// this peer are written to t.
//
// The device takes ownership of t: it is closed when the peer is removed or
// the device is closed. Closing a Linux TUN deletes its interface.
func (peer *Peer) AttachTUN(t tun.Device) error {
	device := peer.device
	// Same lock order as Device.Close and Device.Up.
	device.state.Lock()
	defer device.state.Unlock()
	device.ipcMutex.Lock()
	defer device.ipcMutex.Unlock()
	return peer.attachTUNLocked(t)
}

// attachTUNLocked is AttachTUN for callers that hold device.ipcMutex, such
// as UAPI set. That lock is enough to keep Device.Close from running
// concurrently (it would otherwise miss this TUN or close the encryption
// queue under us); taking the state lock here would invert the lock order.
func (peer *Peer) attachTUNLocked(t tun.Device) error {
	return peer.attachTUNWithReason(t, "waiting for a handshake")
}

// attachTUNWithReason is attachTUNLocked with the reason given for the
// initial carrier down.
func (peer *Peer) attachTUNWithReason(t tun.Device, reason string) error {
	device := peer.device
	if device.isClosed() {
		return errors.New("device closed")
	}

	peer.iface.mu.Lock()
	defer peer.iface.mu.Unlock()
	if peer.iface.removed.Load() {
		return errors.New("peer removed")
	}
	if peer.iface.dev.Load() != nil {
		return errors.New("peer already has a TUN")
	}
	mtu, err := t.MTU()
	if err != nil {
		return fmt.Errorf("unable to read TUN MTU: %w", err)
	}
	peer.iface.mtu.Store(int32(min(mtu, MaxContentSize))) // #nosec G115 -- at most MaxContentSize
	peer.iface.dev.Store(&tunRef{t})

	device.state.stopping.Add(1)      // RoutineReadFromTUN
	device.queue.encryption.wg.Add(1) // RoutineReadFromTUN writes to the encryption queue
	go peer.RoutineReadFromTUN(t)
	go peer.RoutineTUNEventReader(t)
	peer.startCarrier(t, reason)
	return nil
}

// tunDevice returns the peer's own TUN, or nil if it uses the device TUN.
func (peer *Peer) tunDevice() tun.Device {
	if r := peer.iface.dev.Load(); r != nil {
		return r.Device
	}
	return nil
}

// closeTUN closes the peer's own TUN, if any. The peer must be stopped first,
// so that nothing writes to the TUN any more.
func (peer *Peer) closeTUN() {
	peer.iface.mu.Lock()
	defer peer.iface.mu.Unlock()
	if peer.iface.removed.Swap(true) {
		return
	}
	peer.stopCarrier()
	if t := peer.tunDevice(); t != nil {
		if err := t.Close(); err != nil {
			peer.device.log.Errorf("%v - Failed to close TUN: %v", peer, err)
		}
	}
}

// paddingMTU is the MTU used to pad packets sent to this peer.
func (peer *Peer) paddingMTU() int {
	if peer.tunDevice() != nil {
		return int(peer.iface.mtu.Load())
	}
	return int(peer.device.tun.mtu.Load())
}

// allowedSource reports whether a decrypted packet with source address src
// may be delivered. ownTUN tells whether the peer has its own TUN: such a peer
// accepts any source, others keep the standard AllowedIPs check.
func (peer *Peer) allowedSource(src []byte, ownTUN bool) bool {
	return ownTUN || peer.device.allowedips.Lookup(src) == peer
}

// RoutineReadFromTUN reads packets from the peer's own TUN and queues them
// for this peer. It is the per-peer counterpart of Device.RoutineReadFromTUN,
// without the AllowedIPs lookup. It stops when the TUN is closed.
func (peer *Peer) RoutineReadFromTUN(t tun.Device) {
	device := peer.device
	defer func() {
		device.log.Verbosef("%v - Routine: TUN reader - stopped", peer)
		device.state.stopping.Done()
		device.queue.encryption.wg.Done()
	}()
	device.log.Verbosef("%v - Routine: TUN reader - started", peer)

	var (
		batchSize = t.BatchSize()
		elems     = make([]*QueueOutboundElement, batchSize)
		bufs      = make([][]byte, batchSize)
		sizes     = make([]int, batchSize)
		offset    = MessageTransportHeaderSize
	)
	for i := range elems {
		elems[i] = device.NewOutboundElement()
		bufs[i] = elems[i].buffer[:]
	}
	defer func() {
		for _, elem := range elems {
			device.PutMessageBuffer(elem.buffer)
			device.PutOutboundElement(elem)
		}
	}()

	for {
		count, readErr := t.Read(bufs, sizes, offset)

		var container *QueueOutboundElementsContainer
		for i := 0; i < count; i++ {
			if sizes[i] < 1 {
				continue
			}
			elem := elems[i]
			elem.packet = bufs[i][offset : offset+sizes[i]]
			if v := elem.packet[0] >> 4; v != 4 && v != 6 {
				device.log.Verbosef("%v - Packet with unknown IP version from TUN", peer)
				continue
			}
			if container == nil {
				container = device.GetOutboundElementsContainer()
			}
			container.elems = append(container.elems, elem)
			elems[i] = device.NewOutboundElement()
			bufs[i] = elems[i].buffer[:]
		}

		if container != nil {
			if peer.isRunning.Load() {
				peer.StagePackets(container)
				peer.SendStagedPackets()
			} else {
				for _, elem := range container.elems {
					device.PutMessageBuffer(elem.buffer)
					device.PutOutboundElement(elem)
				}
				device.PutOutboundElementsContainer(container)
			}
		}

		if readErr != nil {
			if errors.Is(readErr, tun.ErrTooManySegments) {
				device.log.Verbosef("%v - Dropped some packets from multi-segment read: %v", peer, readErr)
				continue
			}
			if !peer.iface.removed.Load() && !device.isClosed() && !errors.Is(readErr, os.ErrClosed) {
				device.log.Errorf("%v - Failed to read packet from TUN: %v", peer, readErr)
			}
			return
		}
	}
}

// RoutineTUNEventReader follows MTU changes of the peer's own TUN. Up and
// down events are ignored: the peer's TUN does not drive the device state.
func (peer *Peer) RoutineTUNEventReader(t tun.Device) {
	for event := range t.Events() {
		if event&tun.EventMTUUpdate == 0 {
			continue
		}
		mtu, err := t.MTU()
		if errors.Is(err, syscall.ENODEV) {
			continue // deleted from outside: the hub creates it again
		}
		if err != nil || mtu < 0 {
			peer.device.log.Errorf("%v - Failed to load updated TUN MTU: %v", peer, err)
			continue
		}
		if old := peer.iface.mtu.Swap(int32(min(mtu, MaxContentSize))); int(old) != mtu {
			peer.device.log.Verbosef("%v - TUN MTU updated: %v", peer, mtu)
		}
	}
}

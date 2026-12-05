/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package device

// InterGuard: repairs of peer interfaces changed from outside (ip link del,
// ip addr del, a deleted VRF...). The hub watches netlink and decides what
// to restore; the device gives it the wanted state, as set through UAPI, and
// runs each repair under the UAPI lock, so that a repair never runs
// concurrently with a UAPI change and always sees the wanted state as it is
// now.

import (
	"errors"
	"fmt"

	"github.com/gilles67/interguard/tun"
)

// LinkStatus is what is known of a peer interface beyond its wanted state.
type LinkStatus struct {
	// AdminDown: the interface was set down from outside (ip link set
	// down). It is left down until it is brought up again through UAPI
	// (interface_name with the same name), a reload or a restart.
	AdminDown bool
	// VRFMissing is the name of the interface's VRF when it does not
	// exist: the interface is kept down, without addresses and out of any
	// VRF, and its carrier is down.
	VRFMissing string
}

// VRFMissingError is returned by InterfaceManager.ConfigureLink when the
// wanted VRF does not exist. The manager has then set the interface down,
// out of any VRF and without addresses, so that nothing of it leaks into
// the default VRF. The device does not treat it as a failure: it records
// the missing VRF in the peer's LinkStatus, which keeps its carrier down.
type VRFMissingError struct {
	VRF string
}

func (e *VRFMissingError) Error() string {
	return fmt.Sprintf("VRF %s missing (VRFs are not created by InterGuard)", e.VRF)
}

// LinkStatus returns the status of the peer's interface.
func (peer *Peer) LinkStatus() LinkStatus {
	if s := peer.iface.status.Load(); s != nil {
		return *s
	}
	return LinkStatus{}
}

// setLinkStatus records the status of the peer's interface and has the
// carrier re-evaluated if the VRF went missing or came back.
func (peer *Peer) setLinkStatus(s LinkStatus) {
	old := peer.LinkStatus()
	peer.iface.status.Store(&s)
	if old.VRFMissing != s.VRFMissing {
		peer.kickCarrier()
	}
}

// configureLinkLocked brings the peer's interface named full from the state
// from to the state to, with device.ipcMutex held. A missing VRF is not an
// error (see VRFMissingError); when the VRF is there again and the
// interface exists (up is true), it is brought up.
func (peer *Peer) configureLinkLocked(full string, from, to LinkConfig, up bool) error {
	m := peer.device.ifaces.manager
	err := m.ConfigureLink(full, from, to)
	st := peer.LinkStatus()
	var missing *VRFMissingError
	switch {
	case errors.As(err, &missing):
		if st.VRFMissing != missing.VRF {
			peer.device.log.Verbosef("%v - Interface %s: %v, kept down", peer, full, missing)
		}
		st.VRFMissing = missing.VRF
		peer.setLinkStatus(st)
		return nil
	case err != nil:
		return err
	}
	if st.VRFMissing == "" {
		return nil
	}
	st.VRFMissing = ""
	peer.setLinkStatus(st)
	if !up {
		return nil
	}
	return m.SetLinkUp(full)
}

// InterfacePeers returns the peers whose interface was created through
// UAPI (interface_name), in a stable order.
func (device *Device) InterfacePeers() []*Peer {
	device.ipcMutex.RLock()
	defer device.ipcMutex.RUnlock()
	var out []*Peer
	for _, p := range device.peersSorted() {
		if p.iface.link.name != "" {
			out = append(out, p)
		}
	}
	return out
}

// InterfaceRepair is given to the function passed to RepairInterface.
type InterfaceRepair struct {
	Name   string     // the interface's full name
	Want   LinkConfig // its wanted state, as set through UAPI
	Status LinkStatus // its status; the function may change AdminDown

	peer *Peer
}

// RepairInterface calls fix with the UAPI lock held, so that no UAPI change
// runs meanwhile, with the peer's interface as UAPI wants it now. It
// reports false, without calling fix, if the peer has no interface created
// through UAPI or was removed. The status in r is recorded after fix
// returns, even on error.
func (peer *Peer) RepairInterface(fix func(r *InterfaceRepair) error) (bool, error) {
	device := peer.device
	device.ipcMutex.Lock()
	defer device.ipcMutex.Unlock()
	l := &peer.iface.link
	if l.name == "" || peer.iface.removed.Load() || device.isClosed() || device.ifaces.manager == nil {
		return false, nil
	}
	r := &InterfaceRepair{Name: l.full, Want: l.config(device.ifaces.overlayVRF), Status: peer.LinkStatus(), peer: peer}
	err := fix(r)
	st := peer.LinkStatus() // Configure and Recreate may have changed VRFMissing
	st.AdminDown = r.Status.AdminDown
	peer.setLinkStatus(st)
	r.Status = st
	return true, err
}

// Configure brings the interface to its wanted state with the interface
// manager's ConfigureLink (MTU, VRF, missing addresses), and records a
// missing VRF. When the VRF is there again, the interface is brought up.
func (r *InterfaceRepair) Configure() error {
	if err := r.peer.configureLinkLocked(r.Name, LinkConfig{}, r.Want, true); err != nil {
		return err
	}
	r.Status.VRFMissing = r.peer.LinkStatus().VRFMissing
	return nil
}

// Recreate creates the peer's interface again, after it was deleted from
// outside: a new TUN with the wanted state, brought up unless its VRF is
// missing, then attached in place of the old one, which is closed. The
// peer, its session and its counters are kept; only the TUN changes. If
// creating the new one fails, the old one stays attached.
func (r *InterfaceRepair) Recreate() error {
	peer := r.peer
	m := peer.device.ifaces.manager
	t, err := m.CreateTUN(peer, r.Name, r.Want.MTU)
	if err != nil {
		return err
	}
	if err := peer.configureLinkLocked(r.Name, LinkConfig{}, r.Want, false); err != nil {
		_ = t.Close() // deletes the unattached TUN
		return err
	}
	if err := peer.swapTUNLocked(t); err != nil {
		_ = t.Close() // deletes the unattached TUN
		return err
	}
	st := peer.LinkStatus()
	st.AdminDown = false
	peer.setLinkStatus(st)
	r.Status = st
	if st.VRFMissing != "" {
		return nil
	}
	return m.SetLinkUp(r.Name)
}

// CountRestore counts one restore of the interface (interface_restores in
// get=1).
func (r *InterfaceRepair) CountRestore() {
	r.peer.iface.counters.restores.Add(1)
}

// swapTUNLocked replaces the peer's TUN with t, with device.ipcMutex held:
// the old TUN's carrier goroutine stops and the old TUN is closed (its
// reader stops on its own), then t is attached as by attachTUNLocked.
func (peer *Peer) swapTUNLocked(t tun.Device) error {
	device := peer.device
	if device.isClosed() {
		return errors.New("device closed")
	}
	peer.iface.mu.Lock()
	if peer.iface.removed.Load() {
		peer.iface.mu.Unlock()
		return errors.New("peer removed")
	}
	if old := peer.iface.dev.Swap(nil); old != nil {
		peer.stopCarrier()
		if err := old.Close(); err != nil {
			device.log.Verbosef("%v - Closing the replaced TUN: %v", peer, err)
		}
	}
	peer.iface.mu.Unlock()
	return peer.attachTUNWithReason(t, "interface recreated")
}

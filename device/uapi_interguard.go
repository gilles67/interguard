/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package device

// InterGuard UAPI extension keys: the name, MTU, addresses and overlay VRF
// of each peer's own interface, set live through an InterfaceManager, and
// the dead timeout of its carrier. See docs/configuration.md, "UAPI
// extensions".
//
// The device keeps the wanted state (for get=1 and to compute changes) and
// leaves the system calls (TUN creation, netlink) to the manager, so this
// package stays free of netlink.
//
// Like every UAPI key, these are applied line by line: an error stops the
// transaction and leaves the earlier lines applied. A failed change is
// recorded anyway and the interface may be partly changed; sending the key
// again retries it, since ConfigureLink applies the whole wanted state.

import (
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gilles67/interguard/config"
	"github.com/gilles67/interguard/ipc"
	"github.com/gilles67/interguard/tun"
)

// LinkConfig is the wanted state of a peer interface.
type LinkConfig struct {
	MTU       int
	Addresses []netip.Prefix // with prefix length; host bits kept
	VRF       string         // overlay VRF, empty: none
}

// InterfaceManager creates and configures the network interfaces of peers.
// Its methods are called with the device's UAPI lock held, one at a time.
//
// When the wanted VRF does not exist, ConfigureLink returns a
// *VRFMissingError after setting the interface down, out of any VRF and
// without addresses (see peer_restore.go).
type InterfaceManager interface {
	// CreateTUN creates the TUN of peer, named name, with the given MTU,
	// without bringing it up. It fails if the name is taken.
	CreateTUN(peer *Peer, name string, mtu int) (tun.Device, error)

	// ConfigureLink brings the existing interface name to the state to,
	// without recreating it and without changing whether it is up. from is
	// the state recorded before, zero right after CreateTUN; only the
	// addresses in from and not in to are deleted. Applying the same state
	// twice must be harmless.
	ConfigureLink(name string, from, to LinkConfig) error

	// SetLinkUp brings the interface up.
	SetLinkUp(name string) error
}

// SetInterfaceManager sets the manager of per-peer interfaces, which
// enables the UAPI keys that create and change them. Without one (the
// default), those keys are invalid.
func (device *Device) SetInterfaceManager(m InterfaceManager) {
	device.ipcMutex.Lock()
	defer device.ipcMutex.Unlock()
	device.ifaces.manager = m
}

// deviceIfaces is the device-level state of the UAPI extension keys,
// guarded by device.ipcMutex.
type deviceIfaces struct {
	manager    InterfaceManager
	prefix     string
	overlayVRF string
}

// peerLink is the wanted state of a peer's interface, guarded by
// device.ipcMutex. The interface exists once name is set.
type peerLink struct {
	name  string // without the prefix; empty: no interface yet
	full  string // prefix + name
	mtu   int    // 0: defaultLinkMTU
	addrs []netip.Prefix
	vrf   string // as set: "" inherits overlay_vrf, "off" is none, else a VRF
}

// defaultLinkMTU is the MTU of a peer interface without mtu=, as in the
// config file.
const defaultLinkMTU = config.DefaultMTU

func (l *peerLink) config(overlayVRF string) LinkConfig {
	c := LinkConfig{MTU: l.mtu, Addresses: slices.Clone(l.addrs), VRF: l.vrf}
	if c.MTU == 0 {
		c.MTU = defaultLinkMTU
	}
	switch l.vrf {
	case "":
		c.VRF = overlayVRF
	case "off":
		c.VRF = ""
	}
	return c
}

// handleIfaceDeviceLine handles an InterGuard key at device level. It
// reports false for other keys.
func (device *Device) handleIfaceDeviceLine(key, value string) (bool, error) {
	fail := func(format string, args ...any) error {
		return ipcErrorf(ipc.IpcErrorInvalid, "%s=%s: %s", key, value, fmt.Sprintf(format, args...))
	}
	switch key {
	case "prefix":
		if device.ifaces.manager == nil {
			return true, fail("no interface manager: this device has no per-peer interfaces")
		}
		if msg := config.NameProblem(value); msg != "" {
			return true, fail("%s", msg)
		}
		if len(value) >= config.MaxInterfaceNameLen {
			return true, fail("prefix is %d characters long: it leaves no room for peer names (limit %d)", len(value), config.MaxInterfaceNameLen)
		}
		if value == device.ifaces.prefix {
			return true, nil
		}
		if name := device.anyPeerInterface(); name != "" {
			return true, fail("interface %s exists: the prefix cannot change while peers have interfaces (restart the hub)", name)
		}
		device.log.Verbosef("UAPI: Setting interface prefix %q", value)
		device.ifaces.prefix = value
		return true, nil

	case "overlay_vrf":
		if device.ifaces.manager == nil {
			return true, fail("no interface manager: this device has no per-peer interfaces")
		}
		if strings.EqualFold(value, "off") {
			return true, fail("leave the value empty for no overlay VRF (a VRF named %q is not allowed)", value)
		}
		if err := checkVRFName(value); err != nil {
			return true, fail("%v", err)
		}
		old := device.ifaces.overlayVRF
		device.ifaces.overlayVRF = value
		device.log.Verbosef("UAPI: Setting overlay VRF %q", value)
		// Move every interface that inherits it. Done even when the value
		// is unchanged, so that sending it again retries a failed move.
		for _, peer := range device.peersSorted() {
			l := &peer.iface.link
			if l.name == "" || l.vrf != "" {
				continue
			}
			if err := peer.configureLinkLocked(l.full, l.config(old), l.config(value), true); err != nil {
				return true, ipcErrorf(ipc.IpcErrorInvalid, "%s=%s: %v (interface %s): %v", key, value, peer, l.full, err)
			}
		}
		return true, nil
	}
	return false, nil
}

// handleIfacePeerLine handles an InterGuard key of a peer. It reports false
// for other keys.
func (device *Device) handleIfacePeerLine(peer *ipcSetPeer, key, value string) (bool, error) {
	switch key {
	case "interface_name", "mtu", "replace_addresses", "address", "vrf", "dead_timeout":
	default:
		return false, nil
	}
	fail := func(format string, args ...any) error {
		return ipcErrorf(ipc.IpcErrorInvalid, "%v: %s=%s: %s", peer.Peer, key, value, fmt.Sprintf(format, args...))
	}
	m := device.ifaces.manager
	if m == nil && key != "dead_timeout" {
		return true, fail("no interface manager: this device has no per-peer interfaces")
	}

	// Parse and validate first, so that dummy peers (update_only, the
	// device's own key) see the same errors as real ones.
	var (
		mtu  int
		addr netip.Prefix
		dead time.Duration
	)
	switch key {
	case "interface_name":
		if value == "" {
			return true, fail("empty name")
		}
		if msg := config.NameProblem(value); msg != "" {
			return true, fail("%s", msg)
		}
	case "mtu":
		n, err := strconv.Atoi(value)
		if err != nil || n < config.MinMTU || n > config.MaxMTU {
			return true, fail("expected a number from %d to %d", config.MinMTU, config.MaxMTU)
		}
		mtu = n
	case "replace_addresses":
		if value != "true" {
			return true, fail("expected true")
		}
	case "address":
		p, err := netip.ParsePrefix(value)
		if err != nil || p.Addr().IsUnspecified() || p.Addr().IsMulticast() || p.Addr().Zone() != "" {
			return true, fail("expected an interface address with prefix length, such as 169.254.10.1/30 or fe80::1/64")
		}
		addr = p
	case "vrf":
		if value != "" && !strings.EqualFold(value, "off") {
			if err := checkVRFName(value); err != nil {
				return true, fail("%v", err)
			}
		}
	case "dead_timeout":
		// 32 bits: the default, PersistentKeepalive x 3 + 5 s, may exceed 16.
		secs, err := strconv.ParseUint(value, 10, 32)
		if err != nil {
			return true, fail("expected a number of seconds, 0 for off")
		}
		dead = time.Duration(secs) * time.Second
	}
	if peer.dummy {
		return true, nil
	}

	l := &peer.iface.link
	overlay := device.ifaces.overlayVRF
	before := l.config(overlay)
	switch key {
	case "interface_name":
		return true, device.createPeerInterface(peer.Peer, value, fail)
	case "mtu":
		device.log.Verbosef("%v - UAPI: Setting interface MTU %d", peer.Peer, mtu)
		l.mtu = mtu
	case "replace_addresses":
		device.log.Verbosef("%v - UAPI: Removing all interface addresses", peer.Peer)
		l.addrs = nil
	case "address":
		device.log.Verbosef("%v - UAPI: Adding interface address %v", peer.Peer, addr)
		if !slices.Contains(l.addrs, addr) {
			l.addrs = append(l.addrs, addr)
		}
	case "vrf":
		if strings.EqualFold(value, "off") {
			value = "off"
		}
		device.log.Verbosef("%v - UAPI: Setting interface VRF %q", peer.Peer, value)
		l.vrf = value
	case "dead_timeout":
		device.log.Verbosef("%v - UAPI: Setting dead timeout %v", peer.Peer, dead)
		peer.SetDeadTimeout(dead)
		return true, nil
	}
	if l.name == "" {
		return true, nil // applied when interface_name creates the interface
	}
	if err := peer.configureLinkLocked(l.full, before, l.config(overlay), true); err != nil {
		return true, fail("interface %s: %v", l.full, err)
	}
	return true, nil
}

// createPeerInterface handles interface_name: it creates, configures and
// attaches the peer's interface, or checks that the name is unchanged.
func (device *Device) createPeerInterface(peer *Peer, name string, fail func(string, ...any) error) error {
	l := &peer.iface.link
	full := device.ifaces.prefix + name
	if l.name != "" {
		if name != l.name {
			return fail("the interface is %s: renaming is not supported (remove the peer and add it again)", l.full)
		}
		// Unchanged. Bring it up again, in case that failed before or it
		// was set down from outside; not while its VRF is missing.
		st := peer.LinkStatus()
		if st.VRFMissing != "" {
			device.log.Verbosef("%v - UAPI: Interface %s left down: VRF %s missing", peer, full, st.VRFMissing)
			return nil
		}
		if err := device.ifaces.manager.SetLinkUp(full); err != nil {
			return fail("interface %s: %v", full, err)
		}
		st.AdminDown = false
		peer.setLinkStatus(st)
		return nil
	}
	if len(full) > config.MaxInterfaceNameLen {
		return fail("interface name %q is %d characters long, Linux allows at most %d (prefix %q)",
			full, len(full), config.MaxInterfaceNameLen, device.ifaces.prefix)
	}
	if full == "." || full == ".." {
		return fail("interface name %q is reserved by Linux", full)
	}
	if other := device.peerWithInterface(full); other != nil {
		return fail("interface %s is already used by %v", full, other)
	}

	m := device.ifaces.manager
	cfg := l.config(device.ifaces.overlayVRF)
	t, err := m.CreateTUN(peer, full, cfg.MTU)
	if err != nil {
		return fail("%v", err)
	}
	// Configure the link before attaching, so that a failure leaves nothing
	// behind: closing the unattached TUN deletes it. A missing VRF is not a
	// failure: the interface stays down until the VRF exists.
	if err := peer.configureLinkLocked(full, LinkConfig{}, cfg, false); err != nil {
		_ = t.Close() // deletes the unattached TUN
		return fail("interface %s: %v", full, err)
	}
	if err := peer.attachTUNLocked(t); err != nil { // carrier down from here on
		_ = t.Close() // deletes the unattached TUN
		return fail("interface %s: %v", full, err)
	}
	l.name, l.full = name, full
	device.log.Verbosef("%v - UAPI: Interface %s created", peer, full)
	if peer.LinkStatus().VRFMissing != "" {
		return nil // brought up when the VRF appears (hub/restore.go)
	}
	if err := m.SetLinkUp(full); err != nil {
		return fail("interface %s: %v", full, err)
	}
	return nil
}

// checkVRFName checks the syntax of a VRF name, which is an interface name.
func checkVRFName(name string) error {
	if name == "" {
		return nil
	}
	if msg := config.NameProblem(name); msg != "" {
		return errors.New(msg)
	}
	if len(name) > config.MaxInterfaceNameLen {
		return fmt.Errorf("VRF name is %d characters long, Linux allows at most %d", len(name), config.MaxInterfaceNameLen)
	}
	return nil
}

// peersSorted returns the peers in a stable order (by interface name, then
// by key), so that errors and logs do not depend on map order.
func (device *Device) peersSorted() []*Peer {
	device.peers.RLock()
	peers := make([]*Peer, 0, len(device.peers.keyMap))
	for _, p := range device.peers.keyMap {
		peers = append(peers, p)
	}
	device.peers.RUnlock()
	slices.SortFunc(peers, func(a, b *Peer) int {
		if c := strings.Compare(a.iface.link.full, b.iface.link.full); c != 0 {
			return c
		}
		return slices.Compare(a.handshake.remoteStatic[:], b.handshake.remoteStatic[:])
	})
	return peers
}

// anyPeerInterface returns the name of one peer interface, or "".
func (device *Device) anyPeerInterface() string {
	for _, p := range device.peersSorted() {
		if p.iface.link.name != "" {
			return p.iface.link.full
		}
	}
	return ""
}

// peerWithInterface returns the peer whose interface is named full, or nil.
func (device *Device) peerWithInterface(full string) *Peer {
	for _, p := range device.peersSorted() {
		if p.iface.link.name != "" && p.iface.link.full == full {
			return p
		}
	}
	return nil
}

// ipcGetIfaces appends the InterGuard device keys to a UAPI get reply: the
// counters, then the interface keys if the device has an interface manager.
func (device *Device) ipcGetIfaces(sendf func(format string, args ...any)) {
	device.ipcGetCounters(sendf)
	if device.ifaces.manager == nil {
		return
	}
	sendf("prefix=%s", device.ifaces.prefix)
	sendf("overlay_vrf=%s", device.ifaces.overlayVRF)
}

// ipcGetIfaces appends the InterGuard keys of a peer with its own TUN to a
// UAPI get reply, after the standard ones.
func (peer *Peer) ipcGetIfaces(sendf func(format string, args ...any)) {
	peer.ipcGetCounters(sendf)
	if peer.tunDevice() == nil {
		return
	}
	peer.ipcGetCarrier(sendf)
	l := &peer.iface.link
	if l.name == "" {
		return // attached directly with AttachTUN, not through UAPI
	}
	cfg := l.config(peer.device.ifaces.overlayVRF)
	sendf("mtu=%d", cfg.MTU)
	for _, a := range cfg.Addresses {
		sendf("address=%s", a)
	}
	sendf("vrf=%s", cfg.VRF)
	sendf("vrf_inherited=%t", l.vrf == "")
	sendf("admin_down=%t", peer.LinkStatus().AdminDown)
	sendf("dead_timeout=%d", time.Duration(peer.iface.carrier.deadTimeout.Load())/time.Second)
}

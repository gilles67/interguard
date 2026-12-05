/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package hub

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/gilles67/interguard/config"
	"github.com/gilles67/interguard/device"
	"github.com/gilles67/interguard/iglog"
	"github.com/gilles67/interguard/tun"
	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"
)

// checkFreeNames fails if one of the hub's interface names is already taken.
// It runs before anything is created. Besides a clear message, it avoids
// attaching to a leftover persistent TUN of the same name, which TUNSETIFF
// would silently do.
func checkFreeNames(cfg *config.Config) error {
	var taken []string
	for _, p := range cfg.Peers {
		link, err := netlink.LinkByName(p.Name)
		if err != nil {
			var notFound netlink.LinkNotFoundError
			if errors.As(err, &notFound) {
				continue
			}
			return fmt.Errorf("unable to check interface %s: %w", p.Name, err)
		}
		taken = append(taken, fmt.Sprintf("%s (%s)", p.Name, link.Type()))
	}
	switch len(taken) {
	case 0:
		return nil
	case 1:
		return fmt.Errorf("interface %s already exists: another hub may use the same Prefix, "+
			"or it is left over (ip link del %s)", taken[0], strings.Fields(taken[0])[0])
	default:
		return fmt.Errorf("interfaces %s already exist: another hub may use the same Prefix, "+
			"or they are left over (ip link del NAME)", strings.Join(taken, ", "))
	}
}

// linkManager is the device's InterfaceManager on Linux: TUNs, and netlink
// for their MTU, VRF, addresses and link state.
type linkManager struct {
	log *iglog.Logger // carrier changes
}

func newLinkManager(log *iglog.Logger) device.InterfaceManager {
	return &linkManager{log: log}
}

// CreateTUN refuses a taken name, then creates the TUN and reports its
// carrier changes.
func (m *linkManager) CreateTUN(peer *device.Peer, name string, mtu int) (tun.Device, error) {
	link, err := netlink.LinkByName(name)
	if err == nil {
		// TUNSETIFF would silently attach to a leftover persistent TUN.
		return nil, fmt.Errorf("interface %s (%s) already exists", name, link.Type())
	}
	var notFound netlink.LinkNotFoundError
	if !errors.As(err, &notFound) {
		return nil, fmt.Errorf("unable to check interface %s: %w", name, err)
	}
	peer.SetCarrierFunc(func(up bool, reason string) {
		state := "down"
		if up {
			state = "up"
		}
		m.log.Info("carrier "+state, "interface", name, "reason", reason)
	})
	t, err := tun.CreateTUN(name, mtu)
	if err != nil {
		return nil, fmt.Errorf("unable to create TUN %s: %w", name, err)
	}
	return t, nil
}

// ConfigureLink sets the MTU and VRF of a peer interface and its addresses,
// changing only what differs. It never recreates the link, so the peer's
// session and carrier are kept.
func (m *linkManager) ConfigureLink(name string, from, to device.LinkConfig) error {
	link, err := netlink.LinkByName(name)
	if err != nil {
		return fmt.Errorf("unable to find link: %w", err)
	}
	if link.Attrs().MTU != to.MTU {
		if err := netlink.LinkSetMTU(link, to.MTU); err != nil {
			return fmt.Errorf("unable to set MTU %d: %w", to.MTU, err)
		}
	}

	// VRF before addresses: moving a link into or out of a VRF cycles it,
	// which drops its IPv6 addresses. Missing addresses are added below.
	master := link.Attrs().MasterIndex
	if to.VRF != "" {
		vrf, err := netlink.LinkByName(to.VRF)
		var notFound netlink.LinkNotFoundError
		if errors.As(err, &notFound) {
			return keepDown(link, to.VRF)
		}
		if err != nil {
			return fmt.Errorf("VRF %s: %w (VRFs are not created by InterGuard)", to.VRF, err)
		}
		if vrf.Type() != "vrf" {
			return fmt.Errorf("%s is a %s link, not a VRF", to.VRF, vrf.Type())
		}
		if master != vrf.Attrs().Index {
			if err := netlink.LinkSetMasterByIndex(link, vrf.Attrs().Index); err != nil {
				return fmt.Errorf("unable to enslave to VRF %s: %w", to.VRF, err)
			}
		}
	} else if master != 0 {
		if err := netlink.LinkSetNoMaster(link); err != nil {
			return fmt.Errorf("unable to release from VRF %s: %w", from.VRF, err)
		}
	}

	have, err := netlink.AddrList(link, netlink.FAMILY_ALL)
	if err != nil {
		return fmt.Errorf("unable to list addresses: %w", err)
	}
	present := make(map[netip.Prefix]bool, len(have))
	for _, a := range have {
		if p, ok := prefixOf(a.IPNet); ok {
			present[p] = true
		}
	}
	for _, a := range from.Addresses {
		if !slices.Contains(to.Addresses, a) && present[a] {
			if err := netlink.AddrDel(link, linkAddr(a)); err != nil {
				return fmt.Errorf("unable to remove address %s: %w", a, err)
			}
		}
	}
	for _, a := range to.Addresses {
		if present[a] {
			continue
		}
		if err := netlink.AddrAdd(link, linkAddr(a)); err != nil {
			return fmt.Errorf("unable to add address %s: %w", a, err)
		}
	}
	return nil
}

// keepDown handles a missing VRF: in the default VRF, the interface's
// addresses and routes would leak into the main table (and the local route
// of an IPv4 address stays even on a down link), so the interface is set
// down, released from any VRF and stripped of its addresses. Returns a
// *device.VRFMissingError: the device keeps the peer and records it.
func keepDown(link netlink.Link, vrf string) error {
	if link.Attrs().Flags&net.FlagUp != 0 {
		if err := netlink.LinkSetDown(link); err != nil {
			return fmt.Errorf("VRF %s missing, unable to set the interface down: %w", vrf, err)
		}
	}
	if link.Attrs().MasterIndex != 0 {
		if err := netlink.LinkSetNoMaster(link); err != nil {
			return fmt.Errorf("VRF %s missing, unable to release the interface from its VRF: %w", vrf, err)
		}
	}
	have, err := netlink.AddrList(link, netlink.FAMILY_ALL)
	if err != nil {
		return fmt.Errorf("VRF %s missing, unable to list addresses: %w", vrf, err)
	}
	for i := range have {
		if err := netlink.AddrDel(link, &have[i]); err != nil && !errors.Is(err, unix.EADDRNOTAVAIL) {
			return fmt.Errorf("VRF %s missing, unable to remove address %s: %w", vrf, have[i].IPNet, err)
		}
	}
	return &device.VRFMissingError{VRF: vrf}
}

// SetLinkUp brings a peer interface up.
func (m *linkManager) SetLinkUp(name string) error {
	link, err := netlink.LinkByName(name)
	if err != nil {
		return fmt.Errorf("unable to find link: %w", err)
	}
	if err := netlink.LinkSetUp(link); err != nil {
		return fmt.Errorf("unable to bring link up: %w", err)
	}
	return nil
}

func linkAddr(a netip.Prefix) *netlink.Addr {
	addr := &netlink.Addr{IPNet: &net.IPNet{
		IP:   a.Addr().AsSlice(),
		Mask: net.CIDRMask(a.Bits(), a.Addr().BitLen()),
	}}
	if a.Addr().Is6() {
		// A point-to-point tunnel has no duplicates to detect; skipping
		// DAD makes the address usable right away (BGP over link-local).
		addr.Flags = unix.IFA_F_NODAD
	}
	return addr
}

// prefixOf converts a netlink address to a prefix that keeps its host bits.
func prefixOf(n *net.IPNet) (netip.Prefix, bool) {
	if n == nil {
		return netip.Prefix{}, false
	}
	ip, ok := netip.AddrFromSlice(n.IP)
	if !ok {
		return netip.Prefix{}, false
	}
	ones, _ := n.Mask.Size()
	return netip.PrefixFrom(ip.Unmap(), ones), true
}

// checkReload checks, before a reload changes anything, that the VRFs it
// uses exist and that the interface names it creates are free (or freed by
// the same reload).
func checkReload(plan *reloadPlan) error {
	freed := map[string]bool{}
	for _, a := range plan.actions {
		if a.removes != "" {
			freed[a.removes] = true
		}
	}
	checked := map[string]bool{}
	for _, a := range plan.actions {
		for _, v := range a.vrfs {
			if checked[v] {
				continue
			}
			checked[v] = true
			link, err := netlink.LinkByName(v)
			if err != nil {
				return fmt.Errorf("VRF %s: %w (VRFs are not created by InterGuard)", v, err)
			}
			if link.Type() != "vrf" {
				return fmt.Errorf("%s is a %s link, not a VRF", v, link.Type())
			}
		}
		if a.creates != "" && !freed[a.creates] {
			if link, err := netlink.LinkByName(a.creates); err == nil {
				return fmt.Errorf("interface %s (%s) already exists", a.creates, link.Type())
			}
		}
	}
	return nil
}

// waitLinkGone waits until the interface name no longer exists.
func waitLinkGone(name string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		_, err := netlink.LinkByName(name)
		var notFound netlink.LinkNotFoundError
		if errors.As(err, &notFound) {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("interface %s still exists %v after its peer was removed", name, timeout)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

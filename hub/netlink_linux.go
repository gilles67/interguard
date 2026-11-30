/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package hub

import (
	"fmt"
	"net"

	"github.com/gilles67/interguard/config"
	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"
)

// configureLink sets the MTU of a peer interface, enslaves it to its VRF,
// adds its addresses and brings it up.
func configureLink(p *config.Peer) error {
	link, err := netlink.LinkByName(p.Name)
	if err != nil {
		return fmt.Errorf("unable to find link: %w", err)
	}
	if err := netlink.LinkSetMTU(link, p.MTU); err != nil {
		return fmt.Errorf("unable to set MTU %d: %w", p.MTU, err)
	}

	// Enslave before adding addresses: moving a link into a VRF cycles it,
	// which may drop its IPv6 addresses.
	if p.VRF != "" {
		vrf, err := netlink.LinkByName(p.VRF)
		if err != nil {
			return fmt.Errorf("VRF %s: %w (VRFs are not created by InterGuard)", p.VRF, err)
		}
		if vrf.Type() != "vrf" {
			return fmt.Errorf("%s is a %s link, not a VRF", p.VRF, vrf.Type())
		}
		if err := netlink.LinkSetMasterByIndex(link, vrf.Attrs().Index); err != nil {
			return fmt.Errorf("unable to enslave to VRF %s: %w", p.VRF, err)
		}
	}

	for _, a := range p.Addresses {
		addr := &netlink.Addr{IPNet: &net.IPNet{
			IP:   a.Addr().AsSlice(),
			Mask: net.CIDRMask(a.Bits(), a.Addr().BitLen()),
		}}
		if a.Addr().Is6() {
			// A point-to-point tunnel has no duplicates to detect; skipping
			// DAD makes the address usable right away (BGP over link-local).
			addr.Flags = unix.IFA_F_NODAD
		}
		if err := netlink.AddrAdd(link, addr); err != nil {
			return fmt.Errorf("unable to add address %s: %w", a, err)
		}
	}

	if err := netlink.LinkSetUp(link); err != nil {
		return fmt.Errorf("unable to bring link up: %w", err)
	}
	return nil
}

/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package hub

// Restoring peer interfaces changed from outside. The wanted state of each
// interface is the device's running state, as set by the config file and
// live UAPI changes (the same state get=1 reports and a reload compares);
// the hub keeps no copy of it. A goroutine per hub (restore_linux.go)
// watches netlink, observes the interfaces that changed, and repairs them
// under the reload lock, each repair under the device's UAPI lock
// (device.Peer.RepairInterface).
//
// What is restored and what is respected:
//
//   - deleted: created again, same peer and session;
//   - MTU, VRF, addresses changed: restored (IPv6 link-local addresses
//     that are not configured are left alone);
//   - set down by hand: respected (admin down) until igctl peer set --up,
//     a reload or a restart; addresses are not restored meanwhile, since
//     the kernel drops IPv6 ones on a down link;
//   - VRF missing: the interface is kept down, out of any VRF and without
//     addresses, with carrier down, until the VRF exists.
//
// Fight protection: more than restoreLimit restores of one interface in
// restoreWindow stop its restores for restoreHold.

import (
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/gilles67/interguard/device"
	"github.com/gilles67/interguard/iglog"
)

const (
	restoreLimit  = 5
	restoreWindow = time.Minute
	restoreHold   = 5 * time.Minute

	// restoreDebounce groups the events of one change (a VRF move cycles
	// the link down and up) before an interface is looked at.
	restoreDebounce = 100 * time.Millisecond
	// restoreResync is how often every interface is checked, events or not.
	restoreResync = time.Minute
)

// observed is what netlink shows of a peer interface and of its VRF.
type observed struct {
	exists    bool
	index     int
	up        bool
	mtu       int
	master    string // name of the master link; "": none
	vrfExists bool   // the wanted VRF exists; true when none is wanted
	addrs     []netip.Prefix
}

// repairPlan is what to do for one interface.
type repairPlan struct {
	recreate  bool           // deleted: create it again
	configure bool           // ConfigureLink with the wanted state
	delAddrs  []netip.Prefix // addresses to remove
	adminDown bool           // the interface's status after the repair
	restored  []string       // what is restored ("" for a VRF transition only)
	found     []string       // what was found, for the log
}

// planRepair decides how to bring an interface from what is observed to
// what is wanted, given its status. It is pure.
func planRepair(want device.LinkConfig, st device.LinkStatus, obs observed) repairPlan {
	var p repairPlan
	if !obs.exists {
		p.recreate = true
		p.restored = []string{"interface"}
		p.found = []string{"interface deleted"}
		return p
	}
	// restore records a finding; configure: ConfigureLink fixes it.
	restore := func(what, found string, configure bool) {
		if !slices.Contains(p.restored, what) {
			p.restored = append(p.restored, what)
		}
		p.found = append(p.found, found)
		p.configure = p.configure || configure
	}

	if want.VRF != "" && !obs.vrfExists {
		// Kept down, out of any VRF, without addresses (ConfigureLink does
		// it). The first time is a transition, not a restore.
		if st.VRFMissing == "" {
			p.configure = true
			return p
		}
		if obs.up {
			restore("down", "up while VRF "+want.VRF+" is missing", true)
		}
		if obs.master != "" {
			restore("vrf", "in "+obs.master, true)
		}
		for _, a := range obs.addrs {
			if !isLinkLocal6(a) || slices.Contains(want.Addresses, a) {
				restore("address", "address "+a.String(), true)
			}
		}
		if obs.mtu != want.MTU {
			restore("mtu", fmt.Sprintf("mtu %d", obs.mtu), true)
		}
		return p
	}
	if st.VRFMissing != "" {
		// The VRF is there again: ConfigureLink enslaves the interface,
		// adds its addresses and brings it up. A transition.
		p.configure = true
		return p
	}

	p.adminDown = !obs.up
	if obs.mtu != want.MTU {
		restore("mtu", fmt.Sprintf("mtu %d", obs.mtu), true)
	}
	if obs.master != want.VRF {
		restore("vrf", "vrf "+orNone(obs.master), true)
	}
	if !obs.up {
		return p // addresses are restored once it is up again
	}
	for _, a := range want.Addresses {
		if !slices.Contains(obs.addrs, a) {
			restore("address", "address "+a.String()+" missing", true)
		}
	}
	for _, a := range obs.addrs {
		if slices.Contains(want.Addresses, a) || isLinkLocal6(a) {
			continue
		}
		p.delAddrs = append(p.delAddrs, a)
		restore("address", "address "+a.String()+" added", false)
	}
	return p
}

// isLinkLocal6 reports whether a is an IPv6 link-local address, which the
// kernel may add by itself and which is never removed.
func isLinkLocal6(a netip.Prefix) bool {
	return a.Addr().Is6() && a.Addr().IsLinkLocalUnicast()
}

// fightGuard limits the restores of one interface.
type fightGuard struct {
	times     []time.Time // restores in the last restoreWindow
	heldUntil time.Time   // zero: not held
}

// allow reports whether a restore may run at now, and whether this call
// starts a hold (too many restores) or ends one.
func (g *fightGuard) allow(now time.Time) (ok, holds, resumes bool) {
	if !g.heldUntil.IsZero() {
		if now.Before(g.heldUntil) {
			return false, false, false
		}
		g.heldUntil = time.Time{}
		resumes = true
	}
	g.times = slices.DeleteFunc(g.times, func(t time.Time) bool { return now.Sub(t) >= restoreWindow })
	if len(g.times) >= restoreLimit {
		g.times = nil
		g.heldUntil = now.Add(restoreHold)
		return false, true, false
	}
	g.times = append(g.times, now)
	return true, false, resumes
}

// linkRepair is a repair in progress (device.InterfaceRepair and netlink).
type linkRepair interface {
	status() device.LinkStatus
	configure() error
	recreate() error
	delAddrs([]netip.Prefix) error
	countRestore()
	setAdminDown(bool)
}

// restorer holds the per-interface state of the restores of one hub.
type restorer struct {
	hub   string
	log   *iglog.Logger
	links map[string]*linkWatch // by interface name
}

type linkWatch struct {
	guard  fightGuard
	logged device.LinkStatus // the status last logged
	seen   bool
	index  int // the interface's index when last observed
}

func newRestorer(hub string, log *iglog.Logger) *restorer {
	return &restorer{hub: hub, log: log, links: map[string]*linkWatch{}}
}

// step repairs the interface name at now: it plans, applies the fight
// protection, applies through r, and logs. It returns when the interface
// needs looking at again (zero: on the next event).
func (rs *restorer) step(name string, want device.LinkConfig, obs observed, now time.Time, r linkRepair) time.Time {
	w := rs.links[name]
	if w == nil {
		w = &linkWatch{}
		rs.links[name] = w
	}
	w.seen = true
	w.index = obs.index
	plan := planRepair(want, r.status(), obs)
	if !plan.recreate {
		r.setAdminDown(plan.adminDown)
	}

	apply := plan.configure || plan.recreate || len(plan.delAddrs) > 0
	if len(plan.restored) > 0 {
		ok, holds, resumes := w.guard.allow(now)
		if resumes {
			rs.log.Info("interface restores resumed", "interface", name)
		}
		if holds {
			rs.log.Error("interface keeps changing: restores stopped", "interface", name,
				"restores", fmt.Sprintf("more than %d in %v", restoreLimit, restoreWindow), "retry", restoreHold,
				"cause", "another program probably manages it, such as systemd-networkd or NetworkManager (see docs/operations.md)")
		}
		apply = apply && ok
	}
	if apply {
		var err error
		switch {
		case plan.recreate:
			err = r.recreate()
		case plan.configure:
			err = r.configure()
		}
		if err == nil && len(plan.delAddrs) > 0 {
			err = r.delAddrs(plan.delAddrs)
		}
		switch {
		case err != nil && len(plan.restored) > 0:
			rs.log.Error("interface restore failed", "interface", name,
				"restored", strings.Join(plan.restored, ","), "found", strings.Join(plan.found, ", "), "error", err)
		case err != nil:
			rs.log.Error("interface update failed", "interface", name, "error", err)
		case len(plan.restored) > 0:
			r.countRestore()
			rs.log.Info("interface restored", "interface", name,
				"restored", strings.Join(plan.restored, ","), "found", strings.Join(plan.found, ", "))
		}
	}
	rs.logStatus(name, w, r.status(), want)
	return w.guard.heldUntil
}

// logStatus logs the changes of an interface's status since last logged.
func (rs *restorer) logStatus(name string, w *linkWatch, st device.LinkStatus, want device.LinkConfig) {
	old := w.logged
	w.logged = st
	switch {
	case old.VRFMissing == "" && st.VRFMissing != "":
		rs.log.Warn("VRF missing: interface kept down", "interface", name, "vrf", st.VRFMissing)
	case old.VRFMissing != "" && st.VRFMissing == "":
		rs.log.Info("VRF present: interface enslaved and up", "interface", name, "vrf", orNone(want.VRF))
	}
	switch {
	case !old.AdminDown && st.AdminDown:
		rs.log.Warn("interface set down by hand: left down", "interface", name,
			"hint", "igctl peer set "+rs.hub+" --interface "+name+" --up, a reload or a restart brings it up")
	case old.AdminDown && !st.AdminDown:
		rs.log.Info("interface up again", "interface", name)
	}
}

// prune forgets the interfaces not seen since the last prune.
func (rs *restorer) prune() {
	for name, w := range rs.links {
		if !w.seen {
			delete(rs.links, name)
		}
		w.seen = false
	}
}

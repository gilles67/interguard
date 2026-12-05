/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package hub

// The netlink side of restore.go: event subscriptions, observation of
// interfaces, and the repair pass.

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"time"

	"github.com/gilles67/interguard/device"
	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"
)

// watchSet tells which netlink events concern the hub: its interfaces by
// name and index, and the VRFs they use.
type watchSet struct {
	names   map[string]bool
	indexes map[int]string
	vrfs    map[string][]string // VRF name -> interfaces in it
}

// watchLinks runs until stop is closed: it subscribes to link and address
// events (again after an error), and repairs the interfaces they concern,
// debounced; every interface is also checked after each subscription,
// every restoreResync, and when a hold ends.
func (h *Hub) watchLinks(stop <-chan struct{}) {
	rs := newRestorer(h.name, h.log)
	retry := time.Second
	for {
		linkCh := make(chan netlink.LinkUpdate, 1024)
		addrCh := make(chan netlink.AddrUpdate, 1024)
		done := make(chan struct{})
		failed := make(chan error, 2)
		onError := func(err error) {
			select {
			case failed <- err:
			default:
			}
		}
		err := netlink.LinkSubscribeWithOptions(linkCh, done, netlink.LinkSubscribeOptions{ErrorCallback: onError})
		if err == nil {
			err = netlink.AddrSubscribeWithOptions(addrCh, done, netlink.AddrSubscribeOptions{ErrorCallback: onError})
		}
		if err == nil {
			retry = time.Second
			err = h.watchEvents(rs, stop, linkCh, addrCh, failed)
		}
		close(done)
		// The subscriptions close their channel when they stop: drain
		// them so that they never block.
		go func() {
			for range linkCh {
			}
		}()
		go func() {
			for range addrCh {
			}
		}()
		if err == nil {
			return // stopped
		}
		h.log.Warn("netlink watch interrupted, subscribing again", "error", err, "retry", retry)
		select {
		case <-stop:
			return
		case <-time.After(retry):
		}
		retry = min(2*retry, 30*time.Second)
	}
}

// watchEvents handles the events of one subscription. It returns nil when
// stop is closed, an error when the subscription fails.
func (h *Hub) watchEvents(rs *restorer, stop <-chan struct{}, linkCh <-chan netlink.LinkUpdate,
	addrCh <-chan netlink.AddrUpdate, failed <-chan error) error {
	dirty := map[string]bool{}
	all := true // events may have been missed: check everything
	var debounce <-chan time.Time = time.After(0)
	var ws watchSet
	wake := time.NewTimer(restoreResync)
	defer wake.Stop()
	mark := func(name string) {
		dirty[name] = true
		if debounce == nil {
			debounce = time.After(restoreDebounce)
		}
	}
	for {
		select {
		case <-stop:
			return nil
		case err := <-failed:
			return err
		case u, ok := <-linkCh:
			if !ok {
				return errors.New("link subscription closed")
			}
			a := u.Link.Attrs()
			switch {
			case ws.names[a.Name]:
				mark(a.Name)
			case ws.indexes[int(a.Index)] != "":
				mark(ws.indexes[int(a.Index)])
			}
			for _, name := range ws.vrfs[a.Name] {
				mark(name)
			}
		case u, ok := <-addrCh:
			if !ok {
				return errors.New("address subscription closed")
			}
			if name := ws.indexes[u.LinkIndex]; name != "" {
				mark(name)
			}
		case <-wake.C:
			all = true
			if debounce == nil {
				debounce = time.After(0)
			}
		case <-debounce:
			var next time.Time
			ws, next = h.restorePass(rs, all, dirty, time.Now())
			dirty, all, debounce = map[string]bool{}, false, nil
			d := restoreResync
			if !next.IsZero() {
				d = min(d, time.Until(next)+10*time.Millisecond)
			}
			wake.Reset(max(d, 0))
		}
	}
}

// restorePass repairs the hub's interfaces: all of them, or those in dirty.
// It runs under the reload lock. It returns what to watch and the earliest
// time an interface needs looking at again (zero: none).
func (h *Hub) restorePass(rs *restorer, all bool, dirty map[string]bool, now time.Time) (watchSet, time.Time) {
	h.reloadMu.Lock()
	defer h.reloadMu.Unlock()
	ws := watchSet{names: map[string]bool{}, indexes: map[int]string{}, vrfs: map[string][]string{}}
	var next time.Time
	for _, peer := range h.dev.InterfacePeers() {
		_, err := peer.RepairInterface(func(r *device.InterfaceRepair) error {
			ws.names[r.Name] = true
			if r.Want.VRF != "" {
				ws.vrfs[r.Want.VRF] = append(ws.vrfs[r.Want.VRF], r.Name)
			}
			if w := rs.links[r.Name]; !all && !dirty[r.Name] && w != nil {
				w.seen = true
				if w.index != 0 {
					ws.indexes[w.index] = r.Name
				}
				if t := w.guard.heldUntil; !t.IsZero() && (next.IsZero() || t.Before(next)) {
					next = t
				}
				return nil
			}
			obs, err := observeLink(r.Name, r.Want.VRF)
			if err != nil {
				return err
			}
			if obs.index != 0 {
				ws.indexes[obs.index] = r.Name
			}
			if t := rs.step(r.Name, r.Want, obs, now, deviceRepair{r}); !t.IsZero() && (next.IsZero() || t.Before(next)) {
				next = t
			}
			return nil
		})
		if err != nil {
			h.log.Error("unable to check interface", "error", err)
		}
	}
	rs.prune()
	return ws, next
}

// observeLink reads the state of interface name and whether VRF vrf exists.
func observeLink(name, vrf string) (observed, error) {
	obs := observed{vrfExists: true}
	if vrf != "" {
		_, err := netlink.LinkByName(vrf)
		var notFound netlink.LinkNotFoundError
		switch {
		case errors.As(err, &notFound):
			obs.vrfExists = false
		case err != nil:
			return obs, fmt.Errorf("VRF %s: %w", vrf, err)
		}
	}
	link, err := netlink.LinkByName(name)
	var notFound netlink.LinkNotFoundError
	if errors.As(err, &notFound) {
		return obs, nil
	}
	if err != nil {
		return obs, fmt.Errorf("interface %s: %w", name, err)
	}
	a := link.Attrs()
	obs.exists, obs.index, obs.up, obs.mtu = true, a.Index, a.Flags&net.FlagUp != 0, a.MTU
	if a.MasterIndex != 0 {
		m, err := netlink.LinkByIndex(a.MasterIndex)
		if err != nil {
			return obs, fmt.Errorf("interface %s: master %d: %w", name, a.MasterIndex, err)
		}
		obs.master = m.Attrs().Name
	}
	list, err := netlink.AddrList(link, netlink.FAMILY_ALL)
	if err != nil {
		return obs, fmt.Errorf("interface %s: %w", name, err)
	}
	for _, ad := range list {
		if p, ok := prefixOf(ad.IPNet); ok {
			obs.addrs = append(obs.addrs, p)
		}
	}
	return obs, nil
}

// deviceRepair is a linkRepair on a real device and netlink.
type deviceRepair struct{ r *device.InterfaceRepair }

func (d deviceRepair) status() device.LinkStatus { return d.r.Status }
func (d deviceRepair) configure() error          { return d.r.Configure() }
func (d deviceRepair) recreate() error           { return d.r.Recreate() }
func (d deviceRepair) countRestore()             { d.r.CountRestore() }
func (d deviceRepair) setAdminDown(b bool)       { d.r.Status.AdminDown = b }

func (d deviceRepair) delAddrs(addrs []netip.Prefix) error {
	link, err := netlink.LinkByName(d.r.Name)
	if err != nil {
		return err
	}
	for _, a := range addrs {
		if err := netlink.AddrDel(link, linkAddr(a)); err != nil && !errors.Is(err, unix.EADDRNOTAVAIL) {
			return fmt.Errorf("unable to remove address %s: %w", a, err)
		}
	}
	return nil
}

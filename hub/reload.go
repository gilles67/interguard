/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package hub

// Live reload: bring a running hub to a new config file through UAPI,
// touching only what changed, so that the other peers keep their interface,
// session and carrier.

import (
	"bufio"
	"encoding/hex"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gilles67/interguard/config"
	"github.com/gilles67/interguard/iglog"
)

// peerState is what a reload compares for one peer: from a config file, or
// from the running device (get=1).
type peerState struct {
	psk         config.SecretKey
	keepalive   uint16
	deadTimeout time.Duration
	name        string // without the prefix; empty: no interface
	mtu         int
	addrs       []netip.Prefix // sorted
	vrf         string         // "" inherits OverlayVRF, "off" is none, else a VRF
	adminDown   bool           // running only: set down by hand, left down
}

func stateOf(p *config.Peer) peerState {
	s := peerState{
		psk:         p.PresharedKey,
		keepalive:   p.PersistentKeepalive,
		deadTimeout: p.DeadTimeout,
		name:        p.Interface,
		mtu:         p.MTU,
		addrs:       sortedPrefixes(p.Addresses),
	}
	switch {
	case p.VRFInherited:
	case p.VRF == "":
		s.vrf = "off"
	default:
		s.vrf = p.VRF
	}
	return s
}

func sortedPrefixes(in []netip.Prefix) []netip.Prefix {
	out := slices.Clone(in)
	slices.SortFunc(out, func(a, b netip.Prefix) int {
		if c := a.Addr().Compare(b.Addr()); c != 0 {
			return c
		}
		return a.Bits() - b.Bits()
	})
	return out
}

// runningState is the part of get=1 a reload needs.
type runningState struct {
	fwmark     uint32
	overlayVRF string
	peers      map[config.Key]peerState
	handshakes map[config.Key]time.Time // last handshake; zero: never
}

// parseRunning reads a get=1 reply of a hub.
func parseRunning(get string) (*runningState, error) {
	rs := &runningState{peers: map[config.Key]peerState{}, handshakes: map[config.Key]time.Time{}}
	var (
		prefix   string
		key      config.Key
		cur      *peerState
		inherit  bool
		vrf      string
		haveVRF  bool
		finish   func()
		badValue error
	)
	finish = func() {
		if cur == nil {
			return
		}
		if haveVRF {
			switch {
			case inherit:
				cur.vrf = ""
			case vrf == "":
				cur.vrf = "off"
			default:
				cur.vrf = vrf
			}
		}
		cur.addrs = sortedPrefixes(cur.addrs)
		rs.peers[key] = *cur
	}
	sc := bufio.NewScanner(strings.NewReader(get))
	for sc.Scan() {
		k, v, ok := strings.Cut(sc.Text(), "=")
		if !ok {
			continue
		}
		// check records the first value that does not parse. Values are
		// parsed with the size of their field, so conversions never wrap.
		check := func(err error) {
			if err != nil && badValue == nil {
				badValue = fmt.Errorf("get=1: %s=%s: %v", k, v, err)
			}
		}
		if k == "public_key" {
			finish()
			b, err := hex.DecodeString(v)
			if err != nil || len(b) != config.KeyLen {
				return nil, fmt.Errorf("get=1: bad public_key %q", v)
			}
			copy(key[:], b)
			cur, inherit, vrf, haveVRF = &peerState{}, false, "", false
			continue
		}
		if cur == nil {
			switch k {
			case "fwmark":
				n, err := strconv.ParseUint(v, 10, 32)
				check(err)
				rs.fwmark = uint32(n)
			case "prefix":
				prefix = v
			case "overlay_vrf":
				rs.overlayVRF = v
			}
			continue
		}
		switch k {
		case "preshared_key":
			b, err := hex.DecodeString(v)
			if err != nil || len(b) != config.KeyLen {
				return nil, fmt.Errorf("get=1: bad preshared_key")
			}
			copy(cur.psk[:], b)
		case "persistent_keepalive_interval":
			n, err := strconv.ParseUint(v, 10, 16)
			check(err)
			cur.keepalive = uint16(n)
		case "dead_timeout":
			n, err := strconv.ParseUint(v, 10, 32)
			check(err)
			cur.deadTimeout = time.Duration(n) * time.Second
		case "last_handshake_time_sec":
			secs, err := strconv.ParseInt(v, 10, 64)
			check(err)
			if secs > 0 {
				rs.handshakes[key] = time.Unix(secs, 0)
			}
		case "last_handshake_time_nsec":
			nsec, err := strconv.ParseInt(v, 10, 64)
			check(err)
			if t := rs.handshakes[key]; !t.IsZero() {
				rs.handshakes[key] = time.Unix(t.Unix(), nsec)
			}
		case "interface_name":
			cur.name = strings.TrimPrefix(v, prefix)
		case "mtu":
			n, err := strconv.ParseUint(v, 10, 16)
			check(err)
			cur.mtu = int(n)
		case "address":
			p, err := netip.ParsePrefix(v)
			if err != nil {
				return nil, fmt.Errorf("get=1: bad address %q", v)
			}
			cur.addrs = append(cur.addrs, p)
		case "vrf":
			vrf, haveVRF = v, true
		case "vrf_inherited":
			inherit = v == "true"
		case "admin_down":
			cur.adminDown = v == "true"
		}
	}
	finish()
	if badValue != nil {
		return nil, badValue
	}
	return rs, sc.Err()
}

type actionKind int

const (
	actRemove actionKind = iota
	actDevice
	actChange
	actAdd
)

// action is one step of a reload, applied as one UAPI transaction.
type action struct {
	kind     actionKind
	key      config.Key // the peer added, for actAdd
	msg      string     // what it does, for the log
	kv       []any      // the log line's key=value pairs
	recreate bool       // half of an interface recreation
	uapi     string     // set=1 lines, without the final blank line
	removes  string     // interface name it deletes, if any
	creates  string     // interface name it creates, if any
	vrfs     []string
}

// reloadPlan is what a reload does, in order.
type reloadPlan struct {
	actions   []action
	untouched int // peers left as they are
}

// fixedFieldsChanged lists the [Hub] settings that differ between old and
// new and cannot change without a restart.
func fixedFieldsChanged(old, new *config.Config) []string {
	var out []string
	if old.Hub.PrivateKey != new.Hub.PrivateKey {
		out = append(out, "PrivateKey")
	}
	if old.Hub.ListenPort != new.Hub.ListenPort {
		out = append(out, "ListenPort")
	}
	if old.Hub.Prefix != new.Hub.Prefix {
		out = append(out, "Prefix")
	}
	return out
}

// planReload computes how to bring the running hub from old (the config it
// runs) to new. Endpoints are compared between the two files only, since a
// peer that roamed reports another one; every other setting is compared
// with the running state, so that a setting changed live through UAPI is
// brought back to the file. Both give the same result for a setting that
// was not changed live.
//
// An Endpoint given by host name is not resolved here: the resolver does it
// after the reload, so that a DNS problem never fails a reload.
func planReload(old, new *config.Config, run *runningState) *reloadPlan {
	plan := &reloadPlan{}
	newPeers := map[config.Key]*config.Peer{}
	for i := range new.Peers {
		newPeers[new.Peers[i].PublicKey] = &new.Peers[i]
	}
	oldPeers := map[config.Key]*config.Peer{}
	for i := range old.Peers {
		oldPeers[old.Peers[i].PublicKey] = &old.Peers[i]
	}
	prefix := new.Hub.Prefix
	var removes, changes, adds []action

	// Removed peers, in a stable order: those of the old file, then those
	// added live.
	var running, liveOnly []config.Key
	for _, p := range old.Peers {
		if _, ok := run.peers[p.PublicKey]; ok {
			running = append(running, p.PublicKey)
		}
	}
	for k := range run.peers {
		if oldPeers[k] == nil {
			liveOnly = append(liveOnly, k)
		}
	}
	slices.SortFunc(liveOnly, func(a, b config.Key) int { return slices.Compare(a[:], b[:]) })
	for _, k := range slices.Concat(running, liveOnly) {
		if newPeers[k] != nil {
			continue
		}
		rs := run.peers[k]
		why := "removed from the config file"
		if oldPeers[k] == nil {
			why = "added outside the config file"
		}
		removes = append(removes, removeAction(k, prefix, rs, "peer removed", "reason", why))
	}

	for i := range new.Peers {
		p := &new.Peers[i]
		want := stateOf(p)
		rs, isRunning := run.peers[p.PublicKey]
		op := oldPeers[p.PublicKey]
		if !isRunning {
			var why []any
			if op != nil {
				why = []any{"reason", "removed outside the config file"}
			}
			adds = append(adds, addAction(p, "peer added", why...))
			continue
		}
		if rs.name != want.name {
			from := "none"
			if rs.name != "" {
				from = prefix + rs.name
			}
			rm := removeAction(p.PublicKey, prefix, rs, "interface recreated, peer removed", "from", from, "to", p.Name)
			add := addAction(p, "interface recreated, peer added", "from", from, "to", p.Name)
			rm.recreate, add.recreate = true, true
			removes, adds = append(removes, rm), append(adds, add)
			continue
		}

		var lines, changed, restored, notes []string
		field := func(name string, inFile bool, kv ...string) {
			for i := 0; i < len(kv); i += 2 {
				lines = append(lines, kv[i]+"="+kv[i+1])
			}
			if inFile {
				changed = append(changed, name)
			} else {
				restored = append(restored, name)
			}
		}
		// inFile: did the file change this setting? If not, a difference
		// with the running state was made live.
		ofile := func(f func(s peerState) bool) bool { return op == nil || f(stateOf(op)) }
		if op == nil || op.Endpoint != p.Endpoint {
			switch {
			case isHostEndpoint(p.Endpoint):
				changed = append(changed, "Endpoint")
				notes = append(notes, "Endpoint resolved after the reload")
			case p.Endpoint != "":
				field("Endpoint", true, "endpoint", p.Endpoint)
			case op != nil:
				// UAPI cannot clear an endpoint: the peer keeps the last one.
				changed = append(changed, "Endpoint")
				notes = append(notes, "Endpoint removed: the last endpoint is kept until a restart")
			}
		}
		if rs.psk != want.psk {
			field("PresharedKey", ofile(func(s peerState) bool { return s.psk != want.psk }),
				"preshared_key", hex.EncodeToString(want.psk[:]))
		}
		if rs.keepalive != want.keepalive {
			field("PersistentKeepalive", ofile(func(s peerState) bool { return s.keepalive != want.keepalive }),
				"persistent_keepalive_interval", fmt.Sprint(want.keepalive))
		}
		if rs.deadTimeout != want.deadTimeout {
			field("DeadTimeout", ofile(func(s peerState) bool { return s.deadTimeout != want.deadTimeout }),
				"dead_timeout", fmt.Sprint(int(want.deadTimeout/time.Second)))
		}
		if rs.mtu != want.mtu {
			field("MTU", ofile(func(s peerState) bool { return s.mtu != want.mtu }), "mtu", fmt.Sprint(want.mtu))
		}
		if !slices.Equal(rs.addrs, want.addrs) {
			kv := []string{"replace_addresses", "true"}
			for _, a := range p.Addresses {
				kv = append(kv, "address", a.String())
			}
			field("Address", ofile(func(s peerState) bool { return !slices.Equal(s.addrs, want.addrs) }), kv...)
		}
		if rs.vrf != want.vrf {
			field("VRF", ofile(func(s peerState) bool { return s.vrf != want.vrf }), "vrf", want.vrf)
		}
		if rs.adminDown {
			// Set down by hand: a reload brings it up (interface_name with
			// the same name, last).
			field("up", false, "interface_name", want.name)
		}
		if len(lines) == 0 && len(changed) == 0 {
			plan.untouched++
			continue
		}
		kv := []any{"interface", p.Name, "peer", iglog.ShortKey(p.PublicKey.String())}
		if len(changed) > 0 {
			kv = append(kv, "changed", strings.Join(changed, ", "))
		}
		if len(restored) > 0 {
			kv = append(kv, "restored", strings.Join(restored, ", "), "reason", "changed outside the config file")
		}
		if len(notes) > 0 {
			kv = append(kv, "note", strings.Join(notes, "; "))
		}
		a := action{kind: actChange, msg: "peer changed", kv: kv}
		if len(lines) > 0 {
			a.uapi = "public_key=" + hex.EncodeToString(p.PublicKey[:]) + "\n" + strings.Join(lines, "\n") + "\n"
			if want.vrf != "" && want.vrf != "off" {
				a.vrfs = []string{want.vrf}
			}
		}
		changes = append(changes, a)
	}

	// Device settings, after the removals so that a moved OverlayVRF does
	// not move interfaces about to go.
	var dev []string
	if run.fwmark != new.Hub.FwMark {
		dev = append(dev, fmt.Sprintf("fwmark=%d", new.Hub.FwMark))
	}
	var devAction []action
	if len(dev) > 0 {
		devAction = append(devAction, action{kind: actDevice, msg: "FwMark changed",
			kv: []any{"from", run.fwmark, "to", new.Hub.FwMark}, uapi: strings.Join(dev, "\n") + "\n"})
	}
	if run.overlayVRF != new.Hub.OverlayVRF {
		a := action{kind: actDevice, msg: "OverlayVRF changed, inherited interfaces move",
			kv: []any{"from", orNone(run.overlayVRF), "to", orNone(new.Hub.OverlayVRF)}, uapi: "overlay_vrf=" + new.Hub.OverlayVRF + "\n"}
		if new.Hub.OverlayVRF != "" {
			a.vrfs = []string{new.Hub.OverlayVRF}
		}
		devAction = append(devAction, a)
	}

	plan.actions = slices.Concat(removes, devAction, changes, adds)
	return plan
}

func removeAction(k config.Key, prefix string, rs peerState, msg string, kv ...any) action {
	var iface any // left out for a peer without interface
	if rs.name != "" {
		iface = prefix + rs.name
	}
	a := action{kind: actRemove, msg: msg, kv: append([]any{"interface", iface, "peer", iglog.ShortKey(k.String())}, kv...),
		uapi: "public_key=" + hex.EncodeToString(k[:]) + "\nremove=true\n"}
	if rs.name != "" {
		a.removes = prefix + rs.name
	}
	return a
}

func addAction(p *config.Peer, msg string, kv ...any) action {
	var b strings.Builder
	writePeer(&b, p)
	a := action{kind: actAdd, key: p.PublicKey, msg: msg, kv: append([]any{"interface", p.Name, "peer", iglog.ShortKey(p.PublicKey.String())}, kv...),
		uapi: b.String(), creates: p.Name}
	if !p.VRFInherited && p.VRF != "" {
		a.vrfs = []string{p.VRF}
	}
	return a
}

// summary describes a plan in one line.
func (p *reloadPlan) summary() string {
	if len(p.actions) == 0 {
		return fmt.Sprintf("no change (%s untouched)", peers(p.untouched))
	}
	var added, removed, changed, recreated, device int
	for _, a := range p.actions {
		switch {
		case a.kind == actRemove && a.recreate:
			recreated++
		case a.kind == actRemove:
			removed++
		case a.kind == actAdd && a.recreate:
		case a.kind == actAdd:
			added++
		case a.kind == actChange:
			changed++
		case a.kind == actDevice:
			device++
		}
	}
	var parts []string
	for _, c := range []struct {
		n    int
		what string
	}{{added, "added"}, {removed, "removed"}, {changed, "changed"}, {recreated, "recreated"}, {device, "hub settings changed"}} {
		if c.n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", c.n, c.what))
		}
	}
	return fmt.Sprintf("%s; %s untouched", strings.Join(parts, ", "), peers(p.untouched))
}

// String is the action as logged, without the level.
func (a action) String() string { return iglog.Format(a.msg, a.kv...) }

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

func peers(n int) string {
	if n == 1 {
		return "1 peer"
	}
	return fmt.Sprintf("%d peers", n)
}

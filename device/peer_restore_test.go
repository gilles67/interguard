/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package device

import (
	"encoding/hex"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gilles67/interguard/conn"
	"github.com/gilles67/interguard/tun/tuntest"
)

// repairHub is a hub device with the fake manager and one peer whose
// interface w1-paris was created through UAPI, facing a standard device.
type repairHub struct {
	dev       *Device
	f         *fakeLinks
	peer      *Peer
	remoteTUN *tuntest.ChannelTUN
}

func newRepairHub(t *testing.T, peerLinesExtra ...string) *repairHub {
	t.Helper()
	fastCarrier(t)
	hubKey, hubPub := newKey(t)
	dev := NewDevice(nil, conn.NewDefaultBind(), testLogger("hub"))
	t.Cleanup(dev.Close)
	mustSet(t, dev, uapiCfg("private_key", hex.EncodeToString(hubKey[:]), "listen_port", "0"))
	f := newFakeLinks()
	dev.SetInterfaceManager(f)
	if err := dev.Up(); err != nil {
		t.Fatal(err)
	}

	key, pub := newKey(t)
	remoteTUN := tuntest.NewChannelTUN()
	r := NewDevice(remoteTUN.TUN(), conn.NewDefaultBind(), testLogger("remote"))
	t.Cleanup(r.Close)
	mustSet(t, r, uapiCfg("private_key", hex.EncodeToString(key[:]), "listen_port", "0",
		"public_key", hex.EncodeToString(hubPub[:]), "endpoint", fmt.Sprintf("127.0.0.1:%d", dev.net.port),
		"allowed_ip", "0.0.0.0/0"))
	if err := r.Up(); err != nil {
		t.Fatal(err)
	}
	mustSet(t, dev, uapiCfg("prefix", "w1-")+peerLines(pub, append(append([]string{
		"endpoint", fmt.Sprintf("127.0.0.1:%d", r.net.port), "address", "169.254.10.1/30"},
		peerLinesExtra...), "interface_name", "paris")...))
	return &repairHub{dev: dev, f: f, peer: dev.LookupPeer(pub), remoteTUN: remoteTUN}
}

func (h *repairHub) hubTUN() *tuntest.ChannelTUN { return h.f.tuns["w1-paris"] }

func waitCarrier(t *testing.T, p *Peer, want bool, reason string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		up, why := p.Carrier()
		if up == want && strings.Contains(why, reason) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("carrier %v (%s), want %v (%s)", up, why, want, reason)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestRepairRecreateKeepsSession: an interface deleted from outside is
// created again and attached in place of the old TUN; the peer keeps its
// session (same handshake), and packets flow through the new TUN.
func TestRepairRecreateKeepsSession(t *testing.T) {
	h := newRepairHub(t)
	transit(t, h.remoteTUN, h.hubTUN(), tuntest.Ping(hubIP, remoteIP))
	waitCarrier(t, h.peer, true, "")
	handshake := h.peer.lastHandshakeNano.Load()
	oldTUN := h.hubTUN()
	h.f.takeCalls()

	delete(h.f.links, "w1-paris") // ip link del w1-paris
	ok, err := h.peer.RepairInterface(func(r *InterfaceRepair) error {
		if r.Name != "w1-paris" || r.Want.MTU != 1420 || !slices.Equal(r.Want.Addresses, []netip.Prefix{pfx("169.254.10.1/30")}) {
			t.Errorf("repair of %s, want %v", r.Name, r.Want)
		}
		r.CountRestore()
		return r.Recreate()
	})
	if !ok || err != nil {
		t.Fatalf("RepairInterface = %v, %v", ok, err)
	}
	want := []string{
		"create w1-paris 1420",
		"configure w1-paris {0 [] } -> {1420 [169.254.10.1/30] }",
		"up w1-paris",
	}
	if got := h.f.takeCalls(); !slices.Equal(got, want) {
		t.Errorf("calls:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if h.hubTUN() == oldTUN {
		t.Fatal("TUN not replaced")
	}
	waitClosed(t, oldTUN)
	// Down at once (a new TUN), up again with the session it has.
	waitCarrier(t, h.peer, true, "")
	transit(t, h.remoteTUN, h.hubTUN(), tuntest.Ping(hubIP, remoteIP))
	transit(t, h.hubTUN(), h.remoteTUN, tuntest.Ping(remoteIP, hubIP))
	if got := h.peer.lastHandshakeNano.Load(); got != handshake {
		t.Errorf("new handshake after recreation: %d, was %d", got, handshake)
	}
	get, _ := h.dev.IpcGet()
	if !strings.Contains(get, "\ninterface_restores=1\n") {
		t.Errorf("get=1 lacks interface_restores=1:\n%s", get)
	}
}

// TestRepairRecreateFailure: if the new TUN cannot be created, the old one
// stays attached.
func TestRepairRecreateFailure(t *testing.T) {
	h := newRepairHub(t)
	oldTUN := h.hubTUN()
	h.f.fail["CreateTUN"] = fmt.Errorf("no TUN for you")
	delete(h.f.links, "w1-paris")
	if _, err := h.peer.RepairInterface(func(r *InterfaceRepair) error { return r.Recreate() }); err == nil || err.Error() != "no TUN for you" {
		t.Fatalf("err = %v", err)
	}
	if h.peer.tunDevice() == nil || h.f.tuns["w1-paris"] != oldTUN {
		t.Error("old TUN detached")
	}
}

// TestVRFMissing: a missing VRF does not fail interface creation; the
// interface stays down with carrier down, until a repair finds the VRF.
func TestVRFMissing(t *testing.T) {
	fastCarrier(t)
	dev, f := ifTestDevice(t)
	if err := dev.Up(); err != nil {
		t.Fatal(err)
	}
	f.missingVRFs["vrf-core"] = true
	mustSet(t, dev, uapiCfg("prefix", "w1-", "overlay_vrf", "vrf-core")+
		peerLines(ifTestKey1, "address", "169.254.10.1/30", "interface_name", "paris"))
	want := []string{"create w1-paris 1420", "configure w1-paris {0 [] } -> {1420 [169.254.10.1/30] vrf-core}"}
	if got := f.takeCalls(); !slices.Equal(got, want) {
		t.Errorf("calls %q, want %q (no up)", got, want)
	}
	peer := dev.LookupPeer(ifTestKey1)
	if st := peer.LinkStatus(); st.VRFMissing != "vrf-core" {
		t.Errorf("status %+v", st)
	}
	waitCarrier(t, peer, false, "VRF vrf-core missing")
	get, _ := dev.IpcGet()
	if !strings.Contains(get, "carrier_reason=VRF vrf-core missing\n") || !strings.Contains(get, "vrf=vrf-core\n") {
		t.Errorf("get=1:\n%s", get)
	}

	// Bringing it up through UAPI is refused quietly while the VRF is missing.
	mustSet(t, dev, peerLines(ifTestKey1, "interface_name", "paris"))
	if got := f.takeCalls(); len(got) != 0 {
		t.Errorf("calls %q, want none", got)
	}

	// The VRF appears: a repair enslaves the interface and brings it up.
	delete(f.missingVRFs, "vrf-core")
	ok, err := peer.RepairInterface(func(r *InterfaceRepair) error {
		if r.Status.VRFMissing != "vrf-core" {
			t.Errorf("status %+v", r.Status)
		}
		return r.Configure()
	})
	if !ok || err != nil {
		t.Fatalf("RepairInterface = %v, %v", ok, err)
	}
	want = []string{"configure w1-paris {0 [] } -> {1420 [169.254.10.1/30] vrf-core}", "up w1-paris"}
	if got := f.takeCalls(); !slices.Equal(got, want) {
		t.Errorf("calls %q, want %q", got, want)
	}
	if st := peer.LinkStatus(); st.VRFMissing != "" {
		t.Errorf("status %+v", st)
	}
	waitCarrier(t, peer, false, "waiting for a handshake")

	// Deleted later, then a live change to an existing VRF.
	f.missingVRFs["vrf-core"] = true
	if _, err := peer.RepairInterface(func(r *InterfaceRepair) error { return r.Configure() }); err != nil {
		t.Fatal(err)
	}
	waitCarrier(t, peer, false, "VRF vrf-core missing")
	f.takeCalls()
	mustSet(t, dev, peerLines(ifTestKey1, "vrf", "off"))
	want = []string{"configure w1-paris {1420 [169.254.10.1/30] vrf-core} -> {1420 [169.254.10.1/30] }", "up w1-paris"}
	if got := f.takeCalls(); !slices.Equal(got, want) {
		t.Errorf("calls %q, want %q", got, want)
	}
	waitCarrier(t, peer, false, "waiting for a handshake")
}

// TestAdminDown: the status set by a repair is reported by get=1, and
// interface_name with the same name brings the interface up again.
func TestAdminDown(t *testing.T) {
	dev, f := ifTestDevice(t)
	mustSet(t, dev, peerLines(ifTestKey1, "interface_name", "paris"))
	peer := dev.LookupPeer(ifTestKey1)
	f.takeCalls()
	if _, err := peer.RepairInterface(func(r *InterfaceRepair) error { r.Status.AdminDown = true; return nil }); err != nil {
		t.Fatal(err)
	}
	if get, _ := dev.IpcGet(); !strings.Contains(get, "\nadmin_down=true\n") {
		t.Errorf("get=1:\n%s", get)
	}
	mustSet(t, dev, peerLines(ifTestKey1, "interface_name", "paris"))
	if got := f.takeCalls(); !slices.Equal(got, []string{"up paris"}) {
		t.Errorf("calls %q", got)
	}
	if get, _ := dev.IpcGet(); !strings.Contains(get, "\nadmin_down=false\n") {
		t.Errorf("get=1:\n%s", get)
	}
}

// TestRepairRemovedPeer: no repair once the peer is removed, and
// InterfacePeers lists only peers with an interface made through UAPI.
func TestRepairRemovedPeer(t *testing.T) {
	dev, _ := ifTestDevice(t)
	mustSet(t, dev, peerLines(ifTestKey1, "interface_name", "paris")+peerLines(ifTestKey2))
	peers := dev.InterfacePeers()
	if len(peers) != 1 || peers[0] != dev.LookupPeer(ifTestKey1) {
		t.Fatalf("InterfacePeers = %v", peers)
	}
	peer := peers[0]
	mustSet(t, dev, peerLines(ifTestKey1, "remove", "true"))
	called := false
	if ok, err := peer.RepairInterface(func(*InterfaceRepair) error { called = true; return nil }); ok || err != nil || called {
		t.Errorf("RepairInterface on a removed peer = %v, %v, called %v", ok, err, called)
	}
	if peers := dev.InterfacePeers(); len(peers) != 0 {
		t.Errorf("InterfacePeers = %v", peers)
	}
}

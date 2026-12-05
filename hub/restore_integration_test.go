//go:build integration && linux

/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package hub

// Outside changes to peer interfaces, one test per row of the table in
// docs/operations.md, "What the hub restores". Run as root in a throwaway
// network namespace: unshare -Urn go test -tags integration ./hub

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gilles67/interguard/config"
	"github.com/gilles67/interguard/conn"
	"github.com/gilles67/interguard/device"
	"github.com/gilles67/interguard/iglog"
	"github.com/gilles67/interguard/tun/tuntest"
	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"
)

// restoreTest is a hub with one peer t-a (MTU 1380, two addresses, in VRF
// ig-test-vrf) whose session with a standard wireguard-go device is up.
type restoreTest struct {
	h         *Hub
	peer      *device.Peer
	remotePub config.Key
	remoteTUN *tuntest.ChannelTUN
	logs      *lines
}

const restoreHubKey = "rjjnSCfLT/Gz6k1y+hfF1uPCh4PP66c/wcEmsYl8/P8="

// startRestoreTest starts the hub (the VRF must exist unless noVRF) and,
// unless noSession, waits for the session with the remote.
func startRestoreTest(t *testing.T, port int, noSession bool) *restoreTest {
	t.Helper()
	loUp(t)
	var remoteKey config.SecretKey
	if _, err := rand.Read(remoteKey[:]); err != nil {
		t.Fatal(err)
	}
	remotePub, _ := remoteKey.PublicKey()
	hubKey, _ := config.ParseSecretKey(restoreHubKey)
	hubPub, _ := hubKey.PublicKey()

	rt := &restoreTest{logs: &lines{}, remotePub: remotePub}
	cfg := rlConfigFor(t, fmt.Sprintf(`[Hub]
PrivateKey = %s
ListenPort = %d
Prefix = t-

[Peer]
PublicKey = %s
Endpoint = 127.0.0.1:%d
PersistentKeepalive = 1
Interface = a
Address = 169.254.10.1/30, fe80::1/64
MTU = 1380
VRF = ig-test-vrf
`, restoreHubKey, port, remotePub, port+1))
	h, err := Start(cfg, Options{Name: "test", Logger: device.NewLogger(device.LogLevelError, "hub: "),
		Log: iglog.New(rt.logs, iglog.LevelInfo, "test")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.Close)
	rt.h = h
	rt.peer = h.Device().LookupPeer(device.NoisePublicKey(remotePub))

	rt.remoteTUN = tuntest.NewChannelTUN()
	remote := device.NewDevice(rt.remoteTUN.TUN(), conn.NewDefaultBind(), device.NewLogger(device.LogLevelError, "remote: "))
	t.Cleanup(remote.Close)
	if err := remote.IpcSet(fmt.Sprintf("private_key=%s\nlisten_port=%d\npublic_key=%s\nendpoint=127.0.0.1:%d\n"+
		"allowed_ip=0.0.0.0/0\npersistent_keepalive_interval=1\n",
		hex.EncodeToString(remoteKey[:]), port+1, hex.EncodeToString(hubPub[:]), port)); err != nil {
		t.Fatal(err)
	}
	if err := remote.Up(); err != nil {
		t.Fatal(err)
	}
	if !noSession {
		waitFor(t, "carrier up", func() bool { up, _ := rt.peer.Carrier(); return up })
		ping(t, rt.remoteTUN, "169.254.10.1", "169.254.10.2")
	}
	return rt
}

func (rt *restoreTest) link(t *testing.T) netlink.Link {
	t.Helper()
	l, err := netlink.LinkByName("t-a")
	if err != nil {
		t.Fatal(err)
	}
	return l
}

// lastHandshake is the peer's last handshake, as get=1 reports it.
func (rt *restoreTest) lastHandshake(t *testing.T) string {
	t.Helper()
	get, err := rt.h.Device().IpcGet()
	if err != nil {
		t.Fatal(err)
	}
	var sec, nsec string
	for _, line := range strings.Split(get, "\n") {
		if v, ok := strings.CutPrefix(line, "last_handshake_time_sec="); ok {
			sec = v
		}
		if v, ok := strings.CutPrefix(line, "last_handshake_time_nsec="); ok {
			nsec = v
		}
	}
	return sec + "." + nsec
}

// waitConfigured waits until t-a is up, in vrf, with MTU 1380 and the
// configured addresses (plus extra ones, and IPv6 link-local ones the kernel
// adds), and returns it.
func (rt *restoreTest) waitConfigured(t *testing.T, vrf *netlink.Vrf, extra ...string) netlink.Link {
	t.Helper()
	want := append([]string{"169.254.10.1/30", "fe80::1/64"}, extra...)
	state := func() (netlink.Link, string, bool) {
		l, err := netlink.LinkByName("t-a")
		if err != nil {
			return nil, err.Error(), false
		}
		a := l.Attrs()
		got := addrs(t, l)
		ok := a.MTU == 1380 && a.MasterIndex == vrf.Index && a.Flags&net.FlagUp != 0
		for _, w := range want {
			ok = ok && slices.Contains(got, w)
		}
		for _, g := range got {
			ok = ok && (slices.Contains(want, g) || strings.HasPrefix(g, "fe80:"))
		}
		return l, fmt.Sprintf("mtu %d master %d (VRF %d) flags %v addresses %v", a.MTU, a.MasterIndex, vrf.Index, a.Flags, got), ok
	}
	for i := 0; i < 1000; i++ {
		if l, _, ok := state(); ok {
			return l
		}
		time.Sleep(10 * time.Millisecond)
	}
	_, s, _ := state()
	t.Fatalf("t-a not restored: %s\nlogs:\n%s", s, rt.logs)
	return nil
}

func (rt *restoreTest) expectLog(t *testing.T, s string) {
	t.Helper()
	for i := 0; i < 1000; i++ {
		if len(rt.logs.matching(s)) > 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("no log %q in:\n%s", s, rt.logs)
}

// TestRestoreDeleted: ip link del t-a. The interface is created again with
// its MTU, addresses and VRF, up; the session is kept and traffic resumes.
func TestRestoreDeleted(t *testing.T) {
	needRoot(t)
	vrf := addVRFUp(t)
	rt := startRestoreTest(t, 51880, false)
	old := rt.link(t)
	handshake := rt.lastHandshake(t)

	if err := netlink.LinkDel(old); err != nil {
		t.Fatal(err)
	}
	l := rt.waitConfigured(t, vrf)
	if l.Attrs().Index == old.Attrs().Index {
		t.Fatal("same interface index")
	}
	rt.expectLog(t, `INFO: interface restored hub=test interface=t-a restored=interface found="interface deleted"`)
	waitFor(t, "carrier up", func() bool { up, _ := rt.peer.Carrier(); return up })
	ping(t, rt.remoteTUN, "169.254.10.1", "169.254.10.2")
	if got := rt.lastHandshake(t); got != handshake {
		t.Errorf("new handshake: %s, was %s (the session should be kept)", got, handshake)
	}
	if get, _ := rt.h.Device().IpcGet(); !strings.Contains(get, "\ninterface_restores=1\n") {
		t.Errorf("get=1 lacks interface_restores=1")
	}
}

// TestRestoreAddressesMTUVRF: addresses removed or added, MTU changed,
// interface moved out of its VRF or into another: all restored, without
// recreating the interface. A link-local address added by hand stays.
func TestRestoreAddressesMTUVRF(t *testing.T) {
	needRoot(t)
	vrf := addVRFUp(t)
	other := &netlink.Vrf{LinkAttrs: netlink.LinkAttrs{Name: "ig-test-vrf2"}, Table: 4243}
	if err := netlink.LinkAdd(other); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { netlink.LinkDel(other) })
	if err := netlink.LinkSetUp(other); err != nil {
		t.Fatal(err)
	}
	rt := startRestoreTest(t, 51882, false)
	l := rt.link(t)
	index := l.Attrs().Index

	steps := []struct {
		name, found, restored string
		change                func() error
	}{
		{"address removed", "address 169.254.10.1/30 missing", "address", func() error {
			return netlink.AddrDel(l, &netlink.Addr{IPNet: mustCIDR("169.254.10.1/30")})
		}},
		{"address added", "address 192.0.2.1/24 added", "address", func() error {
			return netlink.AddrAdd(l, &netlink.Addr{IPNet: mustCIDR("192.0.2.1/24")})
		}},
		{"MTU", "mtu 1500", "mtu", func() error { return netlink.LinkSetMTU(l, 1500) }},
		{"out of its VRF", "vrf none", "vrf", func() error { return netlink.LinkSetNoMaster(l) }},
		{"into another VRF", "vrf ig-test-vrf2", "vrf", func() error { return netlink.LinkSetMasterByIndex(l, other.Index) }},
	}
	for i, s := range steps {
		if err := s.change(); err != nil {
			t.Fatalf("%s: %v", s.name, err)
		}
		// Moving a link out of or into a VRF also drops its IPv6
		// addresses: they are restored in the same step.
		rt.expectLog(t, fmt.Sprintf(`interface restored hub=test interface=t-a restored=%s`, s.restored))
		rt.expectLog(t, fmt.Sprintf(`found="%s`, s.found))
		got := rt.waitConfigured(t, vrf)
		if got.Attrs().Index != index {
			t.Fatalf("%s: interface recreated", s.name)
		}
		if n := len(rt.logs.matching("interface restored")); n != i+1 {
			t.Errorf("%s: %d restores logged, want %d:\n%s", s.name, n, i+1, rt.logs)
		}
	}
	ping(t, rt.remoteTUN, "169.254.10.1", "169.254.10.2")
	if up, reason := rt.peer.Carrier(); !up {
		t.Errorf("carrier down (%s)", reason)
	}

	// A link-local address added by hand is left alone.
	if err := netlink.AddrAdd(l, &netlink.Addr{IPNet: mustCIDR("fe80::99/64")}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond)
	if got := strings.Join(addrs(t, l), " "); !strings.Contains(got, "fe80::99/64") {
		t.Errorf("link-local address removed: %s", got)
	}
	if n := len(rt.logs.matching("interface restored")); n != len(steps) {
		t.Errorf("a link-local address was restored:\n%s", rt.logs)
	}
}

// TestRestoreAdminDown: ip link set t-a down is respected and shown, until
// UAPI (igctl peer set --up) or a reload brings it up.
func TestRestoreAdminDown(t *testing.T) {
	needRoot(t)
	vrf := addVRFUp(t)
	rt := startRestoreTest(t, 51884, false)
	l := rt.link(t)

	setDown := func() {
		t.Helper()
		if err := netlink.LinkSetDown(l); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "admin_down=true", func() bool {
			get, _ := rt.h.Device().IpcGet()
			return strings.Contains(get, "\nadmin_down=true\n")
		})
		time.Sleep(300 * time.Millisecond)
		if rt.link(t).Attrs().Flags&net.FlagUp != 0 {
			t.Fatal("brought up again")
		}
	}
	setDown()
	rt.expectLog(t, `WARNING: interface set down by hand: left down hub=test interface=t-a hint="igctl peer set test --interface t-a --up`)
	if n := len(rt.logs.matching("interface restored")); n != 0 {
		t.Errorf("restores logged:\n%s", rt.logs)
	}

	// igctl peer set --up sends interface_name again.
	if err := rt.h.Device().IpcSet("public_key=" + hex.EncodeToString(rt.remotePub[:]) + "\nupdate_only=true\ninterface_name=a\n"); err != nil {
		t.Fatal(err)
	}
	rt.waitConfigured(t, vrf) // IPv6 addresses dropped while down come back
	rt.expectLog(t, "INFO: interface up again hub=test interface=t-a")
	ping(t, rt.remoteTUN, "169.254.10.1", "169.254.10.2")

	// A reload brings it up too.
	setDown()
	if _, err := rt.h.Reload(rt.h.cfg); err != nil {
		t.Fatal(err)
	}
	rt.waitConfigured(t, vrf)
	if get, _ := rt.h.Device().IpcGet(); !strings.Contains(get, "\nadmin_down=false\n") {
		t.Error("admin_down still true")
	}
}

// TestRestoreVRFMissing: a hub starts while its overlay VRF is missing: the
// interface is kept down, without addresses, carrier down; it comes up in
// the VRF once created. Deleted later, the same; created again, back.
func TestRestoreVRFMissing(t *testing.T) {
	needRoot(t)
	rt := startRestoreTest(t, 51886, true)
	l := rt.link(t)
	checkKeptDown := func(what string) {
		t.Helper()
		waitFor(t, what+": kept down", func() bool {
			l := rt.link(t)
			return l.Attrs().Flags&net.FlagUp == 0 && l.Attrs().MasterIndex == 0 && len(addrs(t, l)) == 0
		})
		waitFor(t, what+": carrier reason", func() bool {
			up, reason := rt.peer.Carrier()
			return !up && reason == "VRF ig-test-vrf missing"
		})
		// No route through it in any table.
		routes, err := netlink.RouteListFiltered(netlink.FAMILY_ALL, &netlink.Route{LinkIndex: l.Attrs().Index, Table: unix.RT_TABLE_UNSPEC},
			netlink.RT_FILTER_OIF|netlink.RT_FILTER_TABLE)
		if err != nil {
			t.Fatal(err)
		}
		if len(routes) != 0 {
			t.Errorf("%s: routes through t-a: %v", what, routes)
		}
	}
	checkKeptDown("at start")
	rt.expectLog(t, "WARNING: VRF missing: interface kept down hub=test interface=t-a vrf=ig-test-vrf")

	vrf := addVRFUp(t)
	rt.waitConfigured(t, vrf)
	rt.expectLog(t, "INFO: VRF present: interface enslaved and up hub=test interface=t-a vrf=ig-test-vrf")
	waitFor(t, "carrier up", func() bool { up, _ := rt.peer.Carrier(); return up })
	ping(t, rt.remoteTUN, "169.254.10.1", "169.254.10.2")

	// Deleted later, created again.
	if err := netlink.LinkDel(vrf); err != nil {
		t.Fatal(err)
	}
	checkKeptDown("VRF deleted")
	if got := len(rt.logs.matching("VRF missing: interface kept down")); got != 2 {
		t.Errorf("%d VRF missing logs, want 2", got)
	}
	vrf = addVRFUp(t)
	rt.waitConfigured(t, vrf)
	waitFor(t, "carrier up", func() bool { up, _ := rt.peer.Carrier(); return up })
	ping(t, rt.remoteTUN, "169.254.10.1", "169.254.10.2")
	if n := len(rt.logs.matching("interface restored")); n != 0 {
		t.Errorf("VRF transitions counted as restores:\n%s", rt.logs)
	}
}

// TestRestoreFight: an interface changed again and again is restored 5
// times in a minute, then left alone with an error.
func TestRestoreFight(t *testing.T) {
	needRoot(t)
	vrf := addVRFUp(t)
	rt := startRestoreTest(t, 51888, true)
	l := rt.link(t)
	for i := 0; i < restoreLimit; i++ {
		if err := netlink.LinkSetMTU(l, 1500); err != nil {
			t.Fatal(err)
		}
		waitFor(t, fmt.Sprintf("restore %d", i+1), func() bool { return len(rt.logs.matching("interface restored")) == i+1 })
		rt.waitConfigured(t, vrf)
	}
	if err := netlink.LinkSetMTU(l, 1500); err != nil {
		t.Fatal(err)
	}
	rt.expectLog(t, `ERROR: interface keeps changing: restores stopped hub=test interface=t-a restores="more than 5 in 1m0s" retry=5m0s`)
	time.Sleep(300 * time.Millisecond)
	if mtu := rt.link(t).Attrs().MTU; mtu != 1500 {
		t.Errorf("restored while held: MTU %d", mtu)
	}
}

// addVRFUp creates the test VRF and brings it up.
func addVRFUp(t *testing.T) *netlink.Vrf {
	t.Helper()
	vrf := addVRF(t)
	if err := netlink.LinkSetUp(vrf); err != nil {
		t.Fatal(err)
	}
	return vrf
}

func mustCIDR(s string) *net.IPNet {
	ip, n, err := net.ParseCIDR(s)
	if err != nil {
		panic(err)
	}
	n.IP = ip
	return n
}

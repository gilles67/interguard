/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package device

import (
	"encoding/hex"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/gilles67/interguard/conn"
	"github.com/gilles67/interguard/ipc"
	"github.com/gilles67/interguard/tun"
	"github.com/gilles67/interguard/tun/tuntest"
)

// fakeLinks is an InterfaceManager that records calls and the state of each
// interface instead of touching the system.
type fakeLinks struct {
	calls []string
	links map[string]*fakeLink
	tuns  map[string]*tuntest.ChannelTUN
	fail  map[string]error // by method name: the next call fails

	missingVRFs map[string]bool // ConfigureLink returns a VRFMissingError
}

type fakeLink struct {
	cfg LinkConfig
	up  bool
}

// namedTUN gives a ChannelTUN the name it was created with.
type namedTUN struct {
	tun.Device
	name string
}

func (t namedTUN) Name() (string, error) { return t.name, nil }

func newFakeLinks() *fakeLinks {
	return &fakeLinks{links: map[string]*fakeLink{}, tuns: map[string]*tuntest.ChannelTUN{}, fail: map[string]error{},
		missingVRFs: map[string]bool{}}
}

func (f *fakeLinks) failNext(method string) error {
	err := f.fail[method]
	delete(f.fail, method)
	return err
}

func (f *fakeLinks) CreateTUN(peer *Peer, name string, mtu int) (tun.Device, error) {
	f.calls = append(f.calls, fmt.Sprintf("create %s %d", name, mtu))
	if err := f.failNext("CreateTUN"); err != nil {
		return nil, err
	}
	if _, ok := f.links[name]; ok {
		return nil, errors.New("exists")
	}
	ct := tuntest.NewChannelTUN()
	f.tuns[name] = ct
	f.links[name] = &fakeLink{}
	return namedTUN{ct.TUN(), name}, nil
}

func (f *fakeLinks) ConfigureLink(name string, from, to LinkConfig) error {
	f.calls = append(f.calls, fmt.Sprintf("configure %s %v -> %v", name, from, to))
	if err := f.failNext("ConfigureLink"); err != nil {
		return err
	}
	if to.VRF != "" && f.missingVRFs[to.VRF] {
		// Like the real manager: down, out of any VRF, no addresses.
		f.links[name].cfg = LinkConfig{MTU: to.MTU}
		f.links[name].up = false
		return &VRFMissingError{VRF: to.VRF}
	}
	f.links[name].cfg = to
	return nil
}

func (f *fakeLinks) SetLinkUp(name string) error {
	f.calls = append(f.calls, "up "+name)
	f.links[name].up = true
	return nil
}

// takeCalls returns the calls since the last takeCalls.
func (f *fakeLinks) takeCalls() []string {
	c := f.calls
	f.calls = nil
	return c
}

var (
	ifTestKey1 = mustKey("abf7c726d943438e3a54c20e5d6d64ba558a909dd0e2e947d3932174bd4182fb")
	ifTestKey2 = mustKey("be92d76b608bf79f11f64f8e384ca5431ac3004d2611f4dd78316c7c7c560325")
)

func mustKey(h string) NoisePublicKey {
	var k NoisePublicKey
	if err := k.FromHex(h); err != nil {
		panic(err)
	}
	return k
}

// ifTestDevice returns a device with a private key and the fake manager.
func ifTestDevice(t *testing.T) (*Device, *fakeLinks) {
	t.Helper()
	dev := NewDevice(nil, conn.NewDefaultBind(), testLogger("hub"))
	t.Cleanup(dev.Close)
	sk, _ := newKey(t)
	if err := dev.IpcSet(uapiCfg("private_key", hex.EncodeToString(sk[:]))); err != nil {
		t.Fatal(err)
	}
	f := newFakeLinks()
	dev.SetInterfaceManager(f)
	return dev, f
}

// peerLines prefixes lines with the public_key line of k.
func peerLines(k NoisePublicKey, kv ...string) string {
	return uapiCfg(append([]string{"public_key", hex.EncodeToString(k[:])}, kv...)...)
}

func mustSet(t *testing.T, dev *Device, s string) {
	t.Helper()
	if err := dev.IpcSet(s); err != nil {
		t.Fatalf("IpcSet:\n%s\nerror: %v", s, err)
	}
}

// wantSetError expects IpcSet to fail with EINVAL and a message containing
// every part of want.
func wantSetError(t *testing.T, dev *Device, s string, want ...string) {
	t.Helper()
	err := dev.IpcSet(s)
	var ipcErr *IPCError
	if !errors.As(err, &ipcErr) || ipcErr.ErrorCode() != ipc.IpcErrorInvalid {
		t.Fatalf("IpcSet:\n%s\ngot %v, want an EINVAL IPC error", s, err)
	}
	for _, w := range want {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("error %q lacks %q", err, w)
		}
	}
}

func pfx(s string) netip.Prefix { return netip.MustParsePrefix(s) }

func TestIfaceKeysWithoutManager(t *testing.T) {
	dev := NewDevice(nil, conn.NewDefaultBind(), testLogger("dev"))
	defer dev.Close()
	wantSetError(t, dev, uapiCfg("prefix", "w1-"), "prefix=w1-: no interface manager")
	wantSetError(t, dev, uapiCfg("overlay_vrf", "vrf-core"), "overlay_vrf=vrf-core: no interface manager")
	for _, kv := range [][2]string{{"interface_name", "paris"}, {"mtu", "1380"}, {"address", "10.0.0.1/31"}, {"vrf", "off"}, {"replace_addresses", "true"}} {
		wantSetError(t, dev, peerLines(ifTestKey1, kv[0], kv[1]), kv[0]+"="+kv[1]+": no interface manager")
	}
	// dead_timeout only concerns the device: accepted.
	mustSet(t, dev, peerLines(ifTestKey1, "dead_timeout", "30"))
	if got, _ := dev.IpcGet(); strings.Contains(got, "prefix=") || strings.Contains(got, "dead_timeout") {
		t.Errorf("a standard device reports InterGuard keys:\n%s", got)
	}
}

func TestIfaceCreate(t *testing.T) {
	dev, f := ifTestDevice(t)
	// Keys before interface_name are applied when it creates the interface,
	// in one ConfigureLink call, before the link goes up.
	mustSet(t, dev, uapiCfg("prefix", "w1-", "overlay_vrf", "vrf-core")+
		peerLines(ifTestKey1, "mtu", "1380", "address", "169.254.10.1/30", "address", "fe80::1/64",
			"address", "fe80::1/64", "dead_timeout", "80", "interface_name", "paris"))
	want := []string{
		"create w1-paris 1380",
		"configure w1-paris {0 [] } -> {1380 [169.254.10.1/30 fe80::1/64] vrf-core}",
		"up w1-paris",
	}
	if got := f.takeCalls(); !slices.Equal(got, want) {
		t.Errorf("calls:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	peer := dev.LookupPeer(ifTestKey1)
	if peer.tunDevice() == nil {
		t.Fatal("no TUN attached")
	}
	if up, reason := peer.Carrier(); up || reason != "waiting for a handshake" {
		t.Errorf("carrier %v (%s), want down", up, reason)
	}

	// Same name again: nothing but bringing it up again.
	mustSet(t, dev, peerLines(ifTestKey1, "interface_name", "paris"))
	if got := f.takeCalls(); !slices.Equal(got, []string{"up w1-paris"}) {
		t.Errorf("calls: %q", got)
	}
	wantSetError(t, dev, peerLines(ifTestKey1, "interface_name", "lyon"),
		"peer(", "interface_name=lyon: the interface is w1-paris: renaming is not supported")
}

func TestIfaceDefaults(t *testing.T) {
	dev, f := ifTestDevice(t)
	mustSet(t, dev, peerLines(ifTestKey1, "interface_name", "paris"))
	want := []string{"create paris 1420", "configure paris {0 [] } -> {1420 [] }", "up paris"}
	if got := f.takeCalls(); !slices.Equal(got, want) {
		t.Errorf("calls: %q, want %q", got, want)
	}
}

func TestIfaceLiveChanges(t *testing.T) {
	dev, f := ifTestDevice(t)
	mustSet(t, dev, uapiCfg("prefix", "w1-", "overlay_vrf", "vrf-core")+
		peerLines(ifTestKey1, "address", "10.0.0.0/31", "interface_name", "paris"))
	f.takeCalls()
	link := f.links["w1-paris"]

	steps := []struct {
		set  string
		want LinkConfig
	}{
		{peerLines(ifTestKey1, "mtu", "1300"), LinkConfig{1300, []netip.Prefix{pfx("10.0.0.0/31")}, "vrf-core"}},
		{peerLines(ifTestKey1, "replace_addresses", "true", "address", "10.0.1.0/31", "address", "fe80::1/64"),
			LinkConfig{1300, []netip.Prefix{pfx("10.0.1.0/31"), pfx("fe80::1/64")}, "vrf-core"}},
		{peerLines(ifTestKey1, "vrf", "vrf-other"), LinkConfig{1300, []netip.Prefix{pfx("10.0.1.0/31"), pfx("fe80::1/64")}, "vrf-other"}},
		{peerLines(ifTestKey1, "vrf", "OFF"), LinkConfig{1300, []netip.Prefix{pfx("10.0.1.0/31"), pfx("fe80::1/64")}, ""}},
		{peerLines(ifTestKey1, "vrf", ""), LinkConfig{1300, []netip.Prefix{pfx("10.0.1.0/31"), pfx("fe80::1/64")}, "vrf-core"}}, // inherits again
		{peerLines(ifTestKey1, "replace_addresses", "true"), LinkConfig{1300, nil, "vrf-core"}},
	}
	for _, s := range steps {
		mustSet(t, dev, s.set)
		if fmt.Sprint(link.cfg) != fmt.Sprint(s.want) {
			t.Errorf("after\n%sstate %v, want %v", s.set, link.cfg, s.want)
		}
	}
	// The interface was never recreated.
	for _, c := range f.takeCalls() {
		if strings.HasPrefix(c, "create") {
			t.Errorf("interface recreated: %s", c)
		}
	}
	// ConfigureLink is given the previous state, so it knows which addresses to delete.
	mustSet(t, dev, peerLines(ifTestKey1, "address", "10.0.2.0/31"))
	if got := f.takeCalls(); !slices.Equal(got, []string{"configure w1-paris {1300 [] vrf-core} -> {1300 [10.0.2.0/31] vrf-core}"}) {
		t.Errorf("calls: %q", got)
	}
}

func TestIfaceOverlayVRF(t *testing.T) {
	dev, f := ifTestDevice(t)
	mustSet(t, dev, uapiCfg("overlay_vrf", "vrf-core")+
		peerLines(ifTestKey1, "interface_name", "paris")+ // inherits
		peerLines(ifTestKey2, "vrf", "vrf-own", "interface_name", "lyon"))
	f.takeCalls()

	mustSet(t, dev, uapiCfg("overlay_vrf", "vrf-new"))
	if f.links["paris"].cfg.VRF != "vrf-new" || f.links["lyon"].cfg.VRF != "vrf-own" {
		t.Errorf("paris in %q (want vrf-new), lyon in %q (want vrf-own)", f.links["paris"].cfg.VRF, f.links["lyon"].cfg.VRF)
	}
	if got := f.takeCalls(); !slices.Equal(got, []string{"configure paris {1420 [] vrf-core} -> {1420 [] vrf-new}"}) {
		t.Errorf("calls: %q", got)
	}

	// Empty: no overlay VRF. A failed move is reported with the peer and
	// the interface, and sending the key again retries it.
	f.fail["ConfigureLink"] = errors.New("netlink says no")
	wantSetError(t, dev, uapiCfg("overlay_vrf", ""), "overlay_vrf=: peer(", "(interface paris): netlink says no")
	mustSet(t, dev, uapiCfg("overlay_vrf", ""))
	if f.links["paris"].cfg.VRF != "" {
		t.Errorf("paris still in %q", f.links["paris"].cfg.VRF)
	}

	wantSetError(t, dev, uapiCfg("overlay_vrf", "Off"), `overlay_vrf=Off: leave the value empty for no overlay VRF`)
	wantSetError(t, dev, uapiCfg("overlay_vrf", "a/b"), "overlay_vrf=a/b: the character '/' is not allowed")
}

func TestIfacePrefix(t *testing.T) {
	dev, _ := ifTestDevice(t)
	mustSet(t, dev, uapiCfg("prefix", "w1-"))
	mustSet(t, dev, uapiCfg("prefix", "w2-")) // no interface yet
	mustSet(t, dev, peerLines(ifTestKey1, "interface_name", "paris"))
	mustSet(t, dev, uapiCfg("prefix", "w2-")) // unchanged
	wantSetError(t, dev, uapiCfg("prefix", "w3-"), "prefix=w3-: interface w2-paris exists: the prefix cannot change", "restart")
	wantSetError(t, dev, uapiCfg("prefix", "abcdefghijklmno"), "it leaves no room")
}

func TestIfaceInvalid(t *testing.T) {
	dev, f := ifTestDevice(t)
	mustSet(t, dev, uapiCfg("prefix", "w1-")+peerLines(ifTestKey1, "interface_name", "paris"))
	f.takeCalls()
	for _, tt := range []struct{ key, value, want string }{
		{"interface_name", "", "empty name"},
		{"interface_name", "a/b", "the character '/' is not allowed"},
		{"interface_name", "abcdefghijklm", `interface name "w1-abcdefghijklm" is 16 characters long`},
		{"interface_name", "paris", "interface w1-paris is already used by peer("},
		{"mtu", "67", "expected a number from 68 to 65535"},
		{"mtu", "big", "expected a number"},
		{"address", "10.0.0.1", "expected an interface address with prefix length"},
		{"address", "0.0.0.0/0", "expected an interface address"},
		{"address", "fe80::1%eth0/64", "expected an interface address"},
		{"replace_addresses", "yes", "expected true"},
		{"vrf", "vrf core", "spaces are not allowed"},
		{"vrf", "vrf-abcdefghijkl", "VRF name is 16 characters long"},
		{"dead_timeout", "-1", "expected a number of seconds"},
	} {
		wantSetError(t, dev, peerLines(ifTestKey2, tt.key, tt.value), "peer(", tt.key+"="+tt.value+": "+tt.want)
	}
	if got := f.takeCalls(); len(got) != 0 {
		t.Errorf("invalid keys reached the manager: %q", got)
	}
}

func TestIfaceCreateFailure(t *testing.T) {
	dev, f := ifTestDevice(t)
	f.fail["ConfigureLink"] = errors.New("VRF vrf-x: link not found")
	wantSetError(t, dev, peerLines(ifTestKey1, "vrf", "vrf-x", "interface_name", "paris"),
		"interface_name=paris: interface paris: VRF vrf-x: link not found")
	// Nothing left behind: the TUN was closed before being attached.
	waitClosed(t, f.tuns["paris"])
	peer := dev.LookupPeer(ifTestKey1)
	if peer.tunDevice() != nil {
		t.Fatal("TUN attached despite the failure")
	}
	if got, _ := dev.IpcGet(); strings.Contains(got, "interface_name") {
		t.Errorf("get reports an interface:\n%s", got)
	}
	// Sending it again works (the fake forgets the failed link).
	delete(f.links, "paris")
	mustSet(t, dev, peerLines(ifTestKey1, "interface_name", "paris"))
	if peer.tunDevice() == nil || !f.links["paris"].up {
		t.Error("retry did not create the interface")
	}

	f.fail["CreateTUN"] = errors.New("interface lyon (dummy) already exists")
	wantSetError(t, dev, peerLines(ifTestKey2, "interface_name", "lyon"), "interface_name=lyon: interface lyon (dummy) already exists")
}

func TestIfaceTransactionStopsAtError(t *testing.T) {
	dev, f := ifTestDevice(t)
	mustSet(t, dev, peerLines(ifTestKey1, "interface_name", "paris"))
	// Lines before the error are applied, lines after it are not.
	wantSetError(t, dev, peerLines(ifTestKey1, "mtu", "1300", "mtu", "1", "address", "10.0.0.0/31"), "mtu=1:")
	if c := f.links["paris"].cfg; c.MTU != 1300 || len(c.Addresses) != 0 {
		t.Errorf("state %v, want MTU 1300 and no address", c)
	}
}

func TestIfaceRemoveAndDummy(t *testing.T) {
	dev, f := ifTestDevice(t)
	mustSet(t, dev, peerLines(ifTestKey1, "interface_name", "paris"))
	mustSet(t, dev, peerLines(ifTestKey1, "remove", "true"))
	waitClosed(t, f.tuns["paris"])

	// update_only on an unknown peer: keys are checked, not applied.
	f.takeCalls()
	mustSet(t, dev, peerLines(ifTestKey2, "update_only", "true", "interface_name", "lyon", "mtu", "1300"))
	wantSetError(t, dev, peerLines(ifTestKey2, "update_only", "true", "mtu", "1"), "mtu=1:")
	if got := f.takeCalls(); len(got) != 0 || dev.LookupPeer(ifTestKey2) != nil {
		t.Errorf("update_only created something: %q", got)
	}
}

func TestIfaceGet(t *testing.T) {
	dev, _ := ifTestDevice(t)
	mustSet(t, dev, uapiCfg("prefix", "w1-", "overlay_vrf", "vrf-core")+
		peerLines(ifTestKey1, "mtu", "1380", "address", "169.254.10.1/30", "address", "fe80::1/64",
			"dead_timeout", "80", "interface_name", "paris")+
		peerLines(ifTestKey2, "vrf", "off", "interface_name", "lyon"))
	got, err := dev.IpcGet()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"\nprefix=w1-\noverlay_vrf=vrf-core\npublic_key=", // device keys before the first peer
		"\ninterface_restores=0\ninterface_name=w1-paris\ncarrier=down\ncarrier_reason=waiting for a handshake\n" +
			"mtu=1380\naddress=169.254.10.1/30\naddress=fe80::1/64\nvrf=vrf-core\nvrf_inherited=true\nadmin_down=false\ndead_timeout=80\n",
		"\ninterface_name=w1-lyon\ncarrier=down\ncarrier_reason=waiting for a handshake\n" +
			"mtu=1420\nvrf=\nvrf_inherited=false\nadmin_down=false\ndead_timeout=0\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("get lacks %q:\n%s", want, got)
		}
	}
	// The standard keys come first in each peer.
	if strings.Index(got, "persistent_keepalive_interval") > strings.Index(got, "interface_name") {
		t.Errorf("InterGuard keys before the standard ones:\n%s", got)
	}
}

//go:build integration && linux

/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package hub

// These tests create real interfaces. Run them as root in a throwaway network
// namespace, for example without root:
//
//	unshare -Urn go test -tags integration ./hub

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"strings"
	"sync"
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

const integrationConfig = `
[Hub]
PrivateKey = rjjnSCfLT/Gz6k1y+hfF1uPCh4PP66c/wcEmsYl8/P8=
Prefix = t-

[Peer]
PublicKey = q/fHJtlDQ446VMIOXW1kulWKkJ3Q4ulH05MhdL1Bgvs=
Interface = a
Address = 169.254.10.1/30, fe80::1/64
MTU = 1380
VRF = ig-test-vrf

[Peer]
PublicKey = vpLXa2CL958R9k+OOEylQxrDAE0mEfTdeDFsfHxWAyU=
Interface = b
Address = 169.254.11.1/30
`

func needRoot(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root: run as root in a throwaway netns, or with unshare -Urn")
	}
}

func startTestHub(t *testing.T, conf string) (*Hub, error) {
	cfg, err := config.Parse(strings.NewReader(conf), "test.conf")
	if err != nil {
		t.Fatal(err)
	}
	return Start(cfg, Options{Logger: device.NewLogger(device.LogLevelError, "hub: ")})
}

func addVRF(t *testing.T) *netlink.Vrf {
	vrf := &netlink.Vrf{LinkAttrs: netlink.LinkAttrs{Name: "ig-test-vrf"}, Table: 4242}
	if err := netlink.LinkAdd(vrf); err != nil {
		t.Fatalf("unable to create VRF: %v", err)
	}
	t.Cleanup(func() { netlink.LinkDel(vrf) })
	return vrf
}

func waitGone(t *testing.T, name string) {
	t.Helper()
	for i := 0; i < 500; i++ {
		_, err := netlink.LinkByName(name)
		var notFound netlink.LinkNotFoundError
		if errors.As(err, &notFound) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Errorf("interface %s still exists", name)
}

func addrs(t *testing.T, link netlink.Link) []string {
	list, err := netlink.AddrList(link, netlink.FAMILY_ALL)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, a := range list {
		out = append(out, a.IPNet.String())
	}
	return out
}

func TestStartCreatesInterfaces(t *testing.T) {
	needRoot(t)
	vrf := addVRF(t)
	h, err := startTestHub(t, integrationConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()

	a, err := netlink.LinkByName("t-a")
	if err != nil {
		t.Fatal(err)
	}
	attrs := a.Attrs()
	if attrs.MTU != 1380 || attrs.MasterIndex != vrf.Index || attrs.Flags&net.FlagUp == 0 {
		t.Errorf("t-a: mtu %d, master %d (VRF is %d), flags %v", attrs.MTU, attrs.MasterIndex, vrf.Index, attrs.Flags)
	}
	// No handshake yet: up, but without carrier.
	if attrs.RawFlags&unix.IFF_RUNNING != 0 || attrs.OperState == netlink.OperUp {
		t.Errorf("t-a has carrier before any handshake: flags %v, oper state %v", attrs.Flags, attrs.OperState)
	}
	got := strings.Join(addrs(t, a), " ")
	for _, want := range []string{"169.254.10.1/30", "fe80::1/64"} {
		if !strings.Contains(got, want) {
			t.Errorf("t-a addresses %q lack %s", got, want)
		}
	}

	b, err := netlink.LinkByName("t-b")
	if err != nil {
		t.Fatal(err)
	}
	if attrs := b.Attrs(); attrs.MTU != config.DefaultMTU || attrs.MasterIndex != 0 || attrs.Flags&net.FlagUp == 0 {
		t.Errorf("t-b: mtu %d, master %d, flags %v", attrs.MTU, attrs.MasterIndex, attrs.Flags)
	}

	// Removing a peer through UAPI deletes its interface only.
	key, _ := config.ParseKey("q/fHJtlDQ446VMIOXW1kulWKkJ3Q4ulH05MhdL1Bgvs=")
	if err := h.Device().IpcSet("public_key=" + hex.EncodeToString(key[:]) + "\nremove=true\n"); err != nil {
		t.Fatal(err)
	}
	waitGone(t, "t-a")
	if _, err := netlink.LinkByName("t-b"); err != nil {
		t.Errorf("t-b should still exist: %v", err)
	}

	// Closing the hub deletes the remaining interfaces.
	h.Close()
	waitGone(t, "t-b")
}

// TestStartMissingVRF: a missing VRF no longer stops the hub (see also
// TestRestoreVRFMissing); a link of that name that is not a VRF does.
func TestStartMissingVRF(t *testing.T) {
	needRoot(t)
	h, err := startTestHub(t, integrationConfig)
	if err != nil {
		t.Fatalf("the hub did not start: %v", err)
	}
	a, err := netlink.LinkByName("t-a")
	if err != nil {
		t.Fatal(err)
	}
	if a.Attrs().Flags&net.FlagUp != 0 || len(addrs(t, a)) != 0 {
		t.Errorf("t-a is up or has addresses without its VRF: flags %v, %v", a.Attrs().Flags, addrs(t, a))
	}
	if b, err := netlink.LinkByName("t-b"); err != nil || b.Attrs().Flags&net.FlagUp == 0 {
		t.Errorf("t-b (no VRF) not up: %v", err)
	}
	h.Close()
	waitGone(t, "t-a")
	waitGone(t, "t-b")

	dummy := &netlink.Dummy{LinkAttrs: netlink.LinkAttrs{Name: "ig-test-vrf"}}
	if err := netlink.LinkAdd(dummy); err != nil {
		t.Fatal(err)
	}
	defer netlink.LinkDel(dummy)
	if _, err := startTestHub(t, integrationConfig); err == nil || !strings.Contains(err.Error(), "ig-test-vrf is a dummy link, not a VRF") {
		t.Fatalf("error = %v, want a not-a-VRF error", err)
	}
	waitGone(t, "t-a")
	waitGone(t, "t-b")
}

func TestStartNameTaken(t *testing.T) {
	needRoot(t)
	addVRF(t)
	dummy := &netlink.Dummy{LinkAttrs: netlink.LinkAttrs{Name: "t-b"}}
	if err := netlink.LinkAdd(dummy); err != nil {
		t.Fatal(err)
	}
	defer netlink.LinkDel(dummy)
	if _, err := startTestHub(t, integrationConfig); err == nil ||
		!strings.Contains(err.Error(), "interface t-b (dummy) already exists: another hub may use the same Prefix") {
		t.Fatalf("error = %v, want an error for t-b", err)
	}
	// Checked before anything is created.
	if _, err := netlink.LinkByName("t-a"); err == nil {
		t.Error("t-a was created")
	}
}

func TestStartLeftoverTUN(t *testing.T) {
	needRoot(t)
	addVRF(t)
	// Persistent TUNs, as a crashed tool might leave: TUNSETIFF would attach
	// to them instead of failing, so they must be refused up front.
	for _, name := range []string{"t-a", "t-b"} {
		tuntap := &netlink.Tuntap{LinkAttrs: netlink.LinkAttrs{Name: name}, Mode: netlink.TUNTAP_MODE_TUN}
		if err := netlink.LinkAdd(tuntap); err != nil {
			t.Fatal(err)
		}
		defer netlink.LinkDel(tuntap)
	}
	if _, err := startTestHub(t, integrationConfig); err == nil ||
		!strings.Contains(err.Error(), "interfaces t-a (tuntap), t-b (tuntap) already exist") {
		t.Fatalf("error = %v, want both names refused", err)
	}
}

// TestLiveChanges changes a peer interface through UAPI while its tunnel is
// up: MTU, addresses, VRF, back to the inherited VRF, and OverlayVRF. The
// interface is never recreated, its carrier never drops, and the kernel
// keeps answering pings over the tunnel.
func TestLiveChanges(t *testing.T) {
	needRoot(t)
	loUp(t)
	vrf := addVRF(t)
	vrf2 := &netlink.Vrf{LinkAttrs: netlink.LinkAttrs{Name: "ig-test-vrf2"}, Table: 4243}
	if err := netlink.LinkAdd(vrf2); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { netlink.LinkDel(vrf2) })
	for _, v := range []netlink.Link{vrf, vrf2} {
		if err := netlink.LinkSetUp(v); err != nil {
			t.Fatal(err)
		}
	}

	// The remote site: a standard wireguard-go device with an in-memory TUN.
	var remoteKey config.SecretKey
	if _, err := rand.Read(remoteKey[:]); err != nil {
		t.Fatal(err)
	}
	remotePub, err := remoteKey.PublicKey()
	if err != nil {
		t.Fatal(err)
	}
	hubKey, _ := config.ParseSecretKey("rjjnSCfLT/Gz6k1y+hfF1uPCh4PP66c/wcEmsYl8/P8=")
	hubPub, _ := hubKey.PublicKey()

	logs := &lines{}
	cfg, err := config.Parse(strings.NewReader(`[Hub]
PrivateKey = rjjnSCfLT/Gz6k1y+hfF1uPCh4PP66c/wcEmsYl8/P8=
ListenPort = 51898
Prefix = t-
OverlayVRF = ig-test-vrf

[Peer]
PublicKey = `+remotePub.String()+`
Endpoint = 127.0.0.1:51899
PersistentKeepalive = 1
Interface = a
Address = 169.254.10.1/30
`), "test.conf")
	if err != nil {
		t.Fatal(err)
	}
	h, err := Start(cfg, Options{
		Logger: device.NewLogger(device.LogLevelError, "hub: "),
		Log:    iglog.New(logs, iglog.LevelInfo, "test"),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()

	remoteTUN := tuntest.NewChannelTUN()
	remote := device.NewDevice(remoteTUN.TUN(), conn.NewDefaultBind(), device.NewLogger(device.LogLevelError, "remote: "))
	defer remote.Close()
	if err := remote.IpcSet("private_key=" + hex.EncodeToString(remoteKey[:]) + "\nlisten_port=51899\n" +
		"public_key=" + hex.EncodeToString(hubPub[:]) + "\nendpoint=127.0.0.1:51898\n" +
		"allowed_ip=0.0.0.0/0\npersistent_keepalive_interval=1\n"); err != nil {
		t.Fatal(err)
	}
	if err := remote.Up(); err != nil {
		t.Fatal(err)
	}

	peer := h.Device().LookupPeer(device.NoisePublicKey(remotePub))
	waitFor(t, "carrier up", func() bool { up, _ := peer.Carrier(); return up })
	link, err := netlink.LinkByName("t-a")
	if err != nil {
		t.Fatal(err)
	}
	index := link.Attrs().Index
	ping(t, remoteTUN, "169.254.10.1", "169.254.10.2")

	set := func(lines string) {
		t.Helper()
		if err := h.Device().IpcSet("public_key=" + hex.EncodeToString(remotePub[:]) + "\n" + lines); err != nil {
			t.Fatal(err)
		}
	}
	check := func(what string, mtu, master int, wantAddrs ...string) {
		t.Helper()
		l, err := netlink.LinkByName("t-a")
		if err != nil {
			t.Fatal(err)
		}
		a := l.Attrs()
		if a.Index != index {
			t.Errorf("%s: t-a was recreated (index %d, was %d)", what, a.Index, index)
		}
		if a.MTU != mtu || a.MasterIndex != master || a.Flags&net.FlagUp == 0 {
			t.Errorf("%s: mtu %d master %d flags %v, want mtu %d master %d up", what, a.MTU, a.MasterIndex, a.Flags, mtu, master)
		}
		// IPv6 addresses come back after a VRF move: wait a little for them.
		var got string
		for i := 0; i < 100; i++ {
			got = strings.Join(addrs(t, l), " ")
			missing := false
			for _, w := range wantAddrs {
				missing = missing || !strings.Contains(got, w)
			}
			if !missing {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		for _, w := range wantAddrs {
			if !strings.Contains(got, w) {
				t.Errorf("%s: addresses %q lack %s", what, got, w)
			}
		}
		if up, reason := peer.Carrier(); !up {
			t.Errorf("%s: carrier down (%s)", what, reason)
		}
	}
	vi, v2i := vrf.Attrs().Index, vrf2.Attrs().Index

	set("mtu=1300\n")
	check("mtu", 1300, vi, "169.254.10.1/30")

	set("replace_addresses=true\naddress=169.254.20.1/30\naddress=fe80::1/64\n")
	check("replace addresses", 1300, vi, "169.254.20.1/30", "fe80::1/64")
	if got := strings.Join(addrs(t, link), " "); strings.Contains(got, "169.254.10.1/30") {
		t.Errorf("old address kept: %s", got)
	}
	ping(t, remoteTUN, "169.254.20.1", "169.254.20.2")

	set("vrf=ig-test-vrf2\n")
	check("vrf", 1300, v2i, "169.254.20.1/30", "fe80::1/64")
	ping(t, remoteTUN, "169.254.20.1", "169.254.20.2")

	set("vrf=off\n")
	check("vrf off", 1300, 0, "169.254.20.1/30", "fe80::1/64")

	set("vrf=\n") // inherits OverlayVRF again
	check("vrf inherited", 1300, vi, "169.254.20.1/30", "fe80::1/64")

	if err := h.Device().IpcSet("overlay_vrf=ig-test-vrf2\n"); err != nil {
		t.Fatal(err)
	}
	check("overlay_vrf", 1300, v2i, "169.254.20.1/30", "fe80::1/64")
	ping(t, remoteTUN, "169.254.20.1", "169.254.20.2")

	carriers := logs.matching("carrier")
	if len(carriers) != 2 || !strings.HasPrefix(carriers[1], "INFO: carrier up hub=test interface=t-a reason=") {
		t.Errorf("carrier changes: %q, want down (created) then up only", carriers)
	}
}

// lines collects log lines; it is an io.Writer for loggers.
type lines struct {
	mu  sync.Mutex
	all []string
}

func (l *lines) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.all = append(l.all, strings.TrimSuffix(string(b), "\n"))
	return len(b), nil
}

func (l *lines) logf(prefix string) func(string, ...any) {
	return func(format string, args ...any) { fmt.Fprintf(l, prefix+format+"\n", args...) }
}

// matching returns the lines that contain s.
func (l *lines) matching(s string) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for _, line := range l.all {
		if strings.Contains(line, s) {
			out = append(out, line)
		}
	}
	return out
}

func (l *lines) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.all, "\n")
}

func loUp(t *testing.T) {
	lo, err := netlink.LinkByName("lo")
	if err != nil {
		t.Fatal(err)
	}
	if err := netlink.LinkSetUp(lo); err != nil {
		t.Fatal(err)
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for i := 0; i < 1000; i++ {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// ping sends an ICMP echo request from the remote TUN to dst, with source
// src, and waits for the kernel's echo reply through the tunnel.
func ping(t *testing.T, remote *tuntest.ChannelTUN, dst, src string) {
	t.Helper()
	d, s := netip.MustParseAddr(dst), netip.MustParseAddr(src)
	remote.Outbound <- echoRequest(d, s)
	timeout := time.After(5 * time.Second)
	for {
		select {
		case pkt := <-remote.Inbound:
			// IPv4 ICMP echo reply (type 0) from dst.
			if len(pkt) >= 28 && pkt[0]>>4 == 4 && pkt[9] == 1 && pkt[20] == 0 &&
				netip.AddrFrom4([4]byte(pkt[12:16])) == d {
				return
			}
		case <-timeout:
			t.Errorf("no echo reply from %s", dst)
			return
		}
	}
}

// echoRequest builds an IPv4 ICMP echo request with valid checksums.
// (tuntest.Ping's ICMP checksum is only good enough for in-memory transit:
// the kernel drops it.)
func echoRequest(dst, src netip.Addr) []byte {
	pkt := make([]byte, 20+8+4)
	ip, icmp := pkt[:20], pkt[20:]
	ip[0] = 0x45
	binary.BigEndian.PutUint16(ip[2:], uint16(len(pkt)))
	ip[8] = 64 // TTL
	ip[9] = 1  // ICMP
	copy(ip[12:16], src.AsSlice())
	copy(ip[16:20], dst.AsSlice())
	binary.BigEndian.PutUint16(ip[10:], inetChecksum(ip))
	icmp[0] = 8 // echo request
	copy(icmp[8:], "igtt")
	binary.BigEndian.PutUint16(icmp[2:], inetChecksum(icmp))
	return pkt
}

// inetChecksum is the Internet checksum (RFC 1071) of b.
func inetChecksum(b []byte) uint16 {
	var sum uint32
	for i := 0; i+1 < len(b); i += 2 {
		sum += uint32(binary.BigEndian.Uint16(b[i:]))
	}
	if len(b)%2 == 1 {
		sum += uint32(b[len(b)-1]) << 8
	}
	for sum > 0xffff {
		sum = sum>>16 + sum&0xffff
	}
	return ^uint16(sum)
}

// TestStartUnresolvableEndpoint: a host name that does not resolve does not
// stop the hub; the peer is created without endpoint.
func TestStartUnresolvableEndpoint(t *testing.T) {
	needRoot(t)
	loUp(t)
	logs := &lines{}
	cfg, err := config.Parse(strings.NewReader(`[Hub]
PrivateKey = rjjnSCfLT/Gz6k1y+hfF1uPCh4PP66c/wcEmsYl8/P8=
Prefix = t-

[Peer]
PublicKey = q/fHJtlDQ446VMIOXW1kulWKkJ3Q4ulH05MhdL1Bgvs=
Endpoint = does-not-exist.invalid:51820
Interface = a
`), "test.conf")
	if err != nil {
		t.Fatal(err)
	}
	h, err := Start(cfg, Options{Logger: device.NewLogger(device.LogLevelError, "hub: "), Log: iglog.New(logs, iglog.LevelInfo, "")})
	if err != nil {
		t.Fatalf("the hub did not start: %v", err)
	}
	defer h.Close()
	if _, err := netlink.LinkByName("t-a"); err != nil {
		t.Errorf("t-a not created: %v", err)
	}
	waitFor(t, "the resolver warning", func() bool {
		return len(logs.matching("WARNING: endpoint does not resolve, the peer has no endpoint until it does interface=t-a")) > 0
	})
	if get, _ := h.Device().IpcGet(); strings.Contains(get, "endpoint=") {
		t.Errorf("the peer has an endpoint:\n%s", get)
	}
}

// TestSecurityLogsHoldNoKeys starts a hub, reloads it, has it restore a
// deleted interface, sends it invalid UAPI input and stops it, with every
// log line enabled, and looks for the test keys in the output: key material
// must never be logged.
func TestSecurityLogsHoldNoKeys(t *testing.T) {
	needRoot(t)
	loUp(t)
	const (
		priv = "rjjnSCfLT/Gz6k1y+hfF1uPCh4PP66c/wcEmsYl8/P8="
		psk  = "bQqnYKmR7kavybfs3lXxtNSENtnfQGAVJEE3WZ/GyYw="
		psk2 = "WJMXh+5R+1MoGs7NY4PzGBpohyP7ljSCnCrJAvW4aVg="
	)
	conf := `[Hub]
PrivateKey = ` + priv + `
ListenPort = 51897
Prefix = t-

[Peer]
PublicKey = q/fHJtlDQ446VMIOXW1kulWKkJ3Q4ulH05MhdL1Bgvs=
PresharedKey = ` + psk + `
Endpoint = 127.0.0.1:51896
PersistentKeepalive = 1
Interface = a
Address = 169.254.10.1/30
`
	cfg, err := config.Parse(strings.NewReader(conf), "test.conf")
	if err != nil {
		t.Fatal(err)
	}
	logs := &lines{}
	devLog := &device.Logger{Verbosef: logs.logf("DEBUG: (test) "), Errorf: logs.logf("ERROR: (test) ")}
	h, err := Start(cfg, Options{Name: "test", Logger: devLog, Log: iglog.New(logs, iglog.LevelDebug, "test")})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(1500 * time.Millisecond) // a few handshake attempts

	// A reload that changes the preshared key and adds a peer.
	cfg2, err := config.Parse(strings.NewReader(strings.Replace(conf, psk, psk2, 1)+`
[Peer]
PublicKey = vpLXa2CL958R9k+OOEylQxrDAE0mEfTdeDFsfHxWAyU=
PresharedKey = `+psk+`
Interface = b
`), "test.conf")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.Reload(cfg2); err != nil {
		t.Fatal(err)
	}
	// A failed one too (its error is logged).
	if _, err := h.Reload(rlConfigFor(t, strings.Replace(conf, "ListenPort = 51897", "ListenPort = 51895", 1))); err == nil {
		t.Error("ListenPort change accepted")
	}
	// An interface deleted from outside, restored (0.3.0).
	if l, err := netlink.LinkByName("t-a"); err == nil {
		if err := netlink.LinkDel(l); err != nil {
			t.Fatal(err)
		}
	}
	waitFor(t, "the restore", func() bool { return len(logs.matching("interface restored")) > 0 })
	// Invalid UAPI input around the keys (errors are logged).
	pskSK, _ := config.ParseSecretKey(psk)
	pskHex := hex.EncodeToString(pskSK[:])
	for _, bad := range []string{
		"public_key=" + hex.EncodeToString(mustKeyFor(t, "q/fHJtlDQ446VMIOXW1kulWKkJ3Q4ulH05MhdL1Bgvs=")) + "\npreshared_key=" + pskHex + "z\n",
		"private_key=" + pskHex[:62] + "\n",
		"public_key=" + hex.EncodeToString(mustKeyFor(t, "q/fHJtlDQ446VMIOXW1kulWKkJ3Q4ulH05MhdL1Bgvs=")) + "\npreshared_key=" + pskHex + "\nmtu=1\n",
	} {
		if err := h.Device().IpcSet(bad); err == nil {
			t.Errorf("accepted: %q", bad)
		}
	}
	h.Close()
	waitGone(t, "t-a")

	out := logs.String()
	if !strings.Contains(out, "reload: peer changed") || !strings.Contains(out, "DEBUG: (test)") ||
		!strings.Contains(out, "interface restored") || !strings.Contains(out, "IPC error") {
		t.Fatalf("the logs do not cover start and reload:\n%s", out)
	}
	for _, k := range []string{priv, psk, psk2} {
		sk, _ := config.ParseSecretKey(k)
		for _, form := range []string{k, hex.EncodeToString(sk[:]), strings.TrimRight(k, "="), hex.EncodeToString(sk[:])[:32], k[:16]} {
			if strings.Contains(out, form) {
				t.Errorf("the logs hold key material %s", form)
			}
		}
	}
}

func mustKeyFor(t *testing.T, s string) []byte {
	t.Helper()
	k, err := config.ParseKey(s)
	if err != nil {
		t.Fatal(err)
	}
	return k[:]
}

func rlConfigFor(t *testing.T, s string) *config.Config {
	t.Helper()
	cfg, err := config.Parse(strings.NewReader(s), "test.conf")
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

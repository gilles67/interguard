/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package device

// Security regression tests (docs/testing.md, "Security regression tests"):
// properties a later change must not break silently.

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gilles67/interguard/conn"
	"github.com/gilles67/interguard/tun/tuntest"
)

// secHub is a hub with its own interfaces (created through UAPI, fake
// manager), facing one standard wireguard-go device per peer, each routing
// everything to the hub.
type secHub struct {
	dev        *Device
	f          *fakeLinks
	pub        NoisePublicKey
	names      []string
	peers      []*Peer
	remotes    []*Device
	remoteTUNs []*tuntest.ChannelTUN
}

func newSecHub(t *testing.T, names ...string) *secHub {
	t.Helper()
	hubKey, hubPub := newKey(t)
	h := &secHub{pub: hubPub, names: names}
	h.dev = NewDevice(nil, conn.NewDefaultBind(), testLogger("hub"))
	t.Cleanup(h.dev.Close)
	mustSet(t, h.dev, uapiCfg("private_key", hex.EncodeToString(hubKey[:]), "listen_port", "0"))
	h.f = newFakeLinks()
	h.dev.SetInterfaceManager(h.f)
	if err := h.dev.Up(); err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		r, rt, pub := h.newRemote(t, nil)
		h.remotes, h.remoteTUNs = append(h.remotes, r), append(h.remoteTUNs, rt)
		mustSet(t, h.dev, peerLines(pub, "endpoint", fmt.Sprintf("127.0.0.1:%d", r.net.port), "interface_name", name))
		h.peers = append(h.peers, h.dev.LookupPeer(pub))
	}
	return h
}

// newRemote starts a standard device that sends everything to the hub,
// with key sk (a new one if nil).
func (h *secHub) newRemote(t *testing.T, sk *NoisePrivateKey) (*Device, *tuntest.ChannelTUN, NoisePublicKey) {
	t.Helper()
	if sk == nil {
		k, _ := newKey(t)
		sk = &k
	}
	rt := tuntest.NewChannelTUN()
	r := NewDevice(rt.TUN(), conn.NewDefaultBind(), testLogger("remote"))
	t.Cleanup(r.Close)
	mustSet(t, r, uapiCfg("private_key", hex.EncodeToString(sk[:]), "listen_port", "0",
		"public_key", hex.EncodeToString(h.pub[:]), "endpoint", fmt.Sprintf("127.0.0.1:%d", h.dev.net.port),
		"allowed_ip", "0.0.0.0/0", "allowed_ip", "::/0"))
	if err := r.Up(); err != nil {
		t.Fatal(err)
	}
	return r, rt, sk.publicKey()
}

func (h *secHub) hubTUN(i int) *tuntest.ChannelTUN { return h.f.tuns[h.names[i]] }

// quiet expects no packet on any of tuns for a short while.
func quiet(t *testing.T, what string, tuns ...*tuntest.ChannelTUN) {
	t.Helper()
	var wg sync.WaitGroup
	for _, tn := range tuns {
		wg.Add(1)
		go func(tn *tuntest.ChannelTUN) {
			defer wg.Done()
			select {
			case p := <-tn.Inbound:
				t.Errorf("%s: unexpected packet (%d bytes)", what, len(p))
			case <-time.After(300 * time.Millisecond):
			}
		}(tn)
	}
	wg.Wait()
}

// ipv6UDP builds an IPv6 UDP packet with a valid header.
func ipv6UDP(dst, src netip.Addr) []byte {
	payload := []byte("interguard")
	pkt := make([]byte, 40+8+len(payload))
	pkt[0] = 6 << 4
	binary.BigEndian.PutUint16(pkt[4:], uint16(8+len(payload)))
	pkt[6] = 17 // UDP
	pkt[7] = 64
	s, d := src.As16(), dst.As16()
	copy(pkt[8:24], s[:])
	copy(pkt[24:40], d[:])
	binary.BigEndian.PutUint16(pkt[40:], 1337)
	binary.BigEndian.PutUint16(pkt[42:], 1337)
	binary.BigEndian.PutUint16(pkt[44:], uint16(8+len(payload)))
	copy(pkt[48:], payload)
	return pkt
}

func packet(dst, src string) []byte {
	d, s := netip.MustParseAddr(dst), netip.MustParseAddr(src)
	if d.Is4() {
		return tuntest.Ping(d, s)
	}
	return ipv6UDP(d, s)
}

// isolationPackets are inner packets whose addresses try to reach another
// peer: B's and C's addresses, broadcast, multicast, link-local.
var isolationPackets = [][2]string{ // dst, src
	{"1.0.0.1", "1.0.0.2"},
	{"10.255.1.2", "1.0.0.2"},           // an address of B's tunnel
	{"10.255.1.4", "10.255.1.3"},        // C's, from B's
	{"1.0.0.2", "10.255.1.5"},           // to the sender's own address
	{"255.255.255.255", "0.0.0.0"},      // broadcast
	{"224.0.0.5", "10.255.1.1"},         // multicast (OSPF)
	{"224.0.0.1", "169.254.10.2"},       // all hosts, link-local source
	{"fe80::1", "fe80::2"},              // the same link-local pair on every tunnel
	{"ff02::1", "fe80::2"},              // all nodes
	{"ff02::5", "fe80::3"},              // OSPFv3
	{"2001:db8::2", "2001:db8:ffff::1"}, // anything
}

// TestSecurityIsolationReceive: with three peers, whatever a packet's inner
// addresses, what is received from a peer only comes out of that peer's
// interface.
func TestSecurityIsolationReceive(t *testing.T) {
	h := newSecHub(t, "a", "b", "c")
	for from := range h.names {
		for _, p := range isolationPackets {
			pkt := packet(p[0], p[1])
			transit(t, h.remoteTUNs[from], h.hubTUN(from), pkt)
		}
		var others []*tuntest.ChannelTUN
		for i := range h.names {
			if i != from {
				others = append(others, h.hubTUN(i))
			}
		}
		quiet(t, fmt.Sprintf("received from %s, out of another interface", h.names[from]), others...)
	}
}

// TestSecurityIsolationSend: what is read from a peer's interface is only
// sent to that peer, whatever its destination.
func TestSecurityIsolationSend(t *testing.T) {
	h := newSecHub(t, "a", "b", "c")
	for from := range h.names {
		for _, p := range isolationPackets {
			// From the hub: swap the addresses.
			pkt := packet(p[0], p[1])
			transit(t, h.hubTUN(from), h.remoteTUNs[from], pkt)
		}
		var others []*tuntest.ChannelTUN
		for i := range h.names {
			if i != from {
				others = append(others, h.remoteTUNs[i])
			}
		}
		quiet(t, fmt.Sprintf("read from %s's interface, sent to another peer", h.names[from]), others...)
	}
}

// TestSecurityUnknownPeer: a device whose key is not configured, sending
// valid handshake initiations for the hub's key, never gets a session,
// never makes an interface appear, and is counted.
func TestSecurityUnknownPeer(t *testing.T) {
	h := newSecHub(t, "a")
	transit(t, h.remoteTUNs[0], h.hubTUN(0), packet("1.0.0.1", "1.0.0.2"))
	h.f.takeCalls()

	intruder, intruderTUN, intruderPub := h.newRemote(t, nil)
	intruderTUN.Outbound <- packet("1.0.0.1", "1.0.0.2") // starts a handshake
	waitKey(t, h.dev, "", "unknown_peer_handshakes", "1")

	quiet(t, "from the unknown peer", h.hubTUN(0), intruderTUN)
	if p := h.dev.LookupPeer(intruderPub); p != nil {
		t.Fatal("the unknown key became a peer")
	}
	if n := len(h.dev.peers.keyMap); n != 1 {
		t.Errorf("%d peers, want 1", n)
	}
	if calls := h.f.takeCalls(); len(calls) != 0 {
		t.Errorf("interface manager called: %q", calls)
	}
	if hs := intruder.LookupPeer(h.pub).lastHandshakeNano.Load(); hs != 0 {
		t.Error("the unknown peer completed a handshake")
	}
	if kp := intruder.LookupPeer(h.pub).keypairs.Current(); kp != nil {
		t.Error("the unknown peer has a session")
	}
	// The configured peer is not disturbed.
	transit(t, h.remoteTUNs[0], h.hubTUN(0), packet("1.0.0.1", "1.0.0.2"))
}

// TestSecurityRemovedPeer: once a peer is removed through UAPI (as by a
// reload or igctl peer remove), its interface is gone, the packets of its
// old session go nowhere, and a new handshake from it fails.
func TestSecurityRemovedPeer(t *testing.T) {
	h := newSecHub(t, "a", "b")
	transit(t, h.remoteTUNs[0], h.hubTUN(0), packet("1.0.0.1", "1.0.0.2"))
	transit(t, h.remoteTUNs[1], h.hubTUN(1), packet("1.0.0.1", "1.0.0.2"))
	removed, oldTUN := h.peers[0], h.hubTUN(0)
	pub := removed.handshake.remoteStatic

	mustSet(t, h.dev, peerLines(pub, "remove", "true"))
	waitClosed(t, oldTUN)
	if h.dev.LookupPeer(pub) != nil || len(h.dev.InterfacePeers()) != 1 {
		t.Fatal("peer still there")
	}

	// The remote still holds the old session: its packets are dropped.
	if h.remotes[0].LookupPeer(h.pub).keypairs.Current() == nil {
		t.Fatal("the remote lost its session: the test proves nothing")
	}
	for i := 0; i < 3; i++ {
		h.remoteTUNs[0].Outbound <- packet("1.0.0.1", "1.0.0.2")
	}
	quiet(t, "old session of a removed peer", h.hubTUN(1))
	if got := getKey(t, h.dev, "", "unknown_peer_handshakes"); got != "0" {
		t.Errorf("unknown_peer_handshakes=%s before any new handshake", got)
	}

	// A new handshake from the removed key fails.
	mustSet(t, h.remotes[0], uapiCfg("public_key", hex.EncodeToString(h.pub[:]), "remove", "true",
		"public_key", hex.EncodeToString(h.pub[:]), "endpoint", fmt.Sprintf("127.0.0.1:%d", h.dev.net.port),
		"allowed_ip", "0.0.0.0/0"))
	h.remoteTUNs[0].Outbound <- packet("1.0.0.1", "1.0.0.2")
	waitKey(t, h.dev, "", "unknown_peer_handshakes", "1")
	if h.remotes[0].LookupPeer(h.pub).lastHandshakeNano.Load() != 0 {
		t.Error("the removed peer completed a new handshake")
	}
	quiet(t, "new handshake of a removed peer", h.hubTUN(1), h.remoteTUNs[0])

	// The other peer is untouched.
	transit(t, h.remoteTUNs[1], h.hubTUN(1), packet("1.0.0.1", "1.0.0.2"))
}

// TestSecurityNoKeysInUAPIErrors: invalid UAPI input never puts the value of
// private_key or preshared_key (valid or not) in the error returned or in
// the logs, at any log level. (The value of other keys, such as mtu, is
// echoed on purpose.)
func TestSecurityNoKeysInUAPIErrors(t *testing.T) {
	sk, _ := newKey(t)
	psk, _ := newKey(t)
	skHex, pskHex := hex.EncodeToString(sk[:]), hex.EncodeToString(psk[:])
	var logs bytes.Buffer
	var mu sync.Mutex
	logf := func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		fmt.Fprintf(&logs, format+"\n", args...)
	}
	dev := NewDevice(nil, conn.NewDefaultBind(), &Logger{Verbosef: logf, Errorf: logf})
	defer dev.Close()
	dev.SetInterfaceManager(newFakeLinks())

	k1 := hex.EncodeToString(ifTestKey1[:])
	var errs []string
	for _, s := range []string{
		"private_key=" + skHex + "\nbogus=1\n",
		"private_key=" + skHex[:63] + "\n",
		"private_key=" + skHex + "00\n",
		"private_key=" + skHex + "\npublic_key=" + k1 + "\npreshared_key=" + pskHex[:62] + "\n",
		"public_key=" + k1 + "\npreshared_key=" + pskHex + "\ninterface_name=" + strings.Repeat("x", 20) + "\n",
		"private_key=" + skHex + "\npublic_key=" + k1 + "\npreshared_key=" + pskHex + "\nmtu=big\n",
		"public_key=" + k1 + "\npreshared_key=" + pskHex + "\naddress=10.0.0.1\n",
		"private_key=" + skHex + "z\n",
		"public_key=" + k1 + "\npreshared_key=" + pskHex + "z\n",
		"public_key=" + k1 + "\nvrf=" + skHex[:15] + "/\n",
		"public_key=" + skHex + "x\n",
		"private_key=" + skHex + "\npublic_key=" + k1 + "\npreshared_key=" + pskHex + "\nendpoint=nowhere\n",
	} {
		if err := dev.IpcSet(s); err != nil {
			errs = append(errs, err.Error())
		}
	}
	mu.Lock()
	out := logs.String() + strings.Join(errs, "\n")
	mu.Unlock()
	if len(errs) < 8 {
		t.Fatalf("only %d inputs refused: the test proves little", len(errs))
	}
	for _, k := range []string{skHex, pskHex, skHex[:62], pskHex[:62], skHex[:32], pskHex[:32]} {
		if strings.Contains(out, k) {
			for _, line := range strings.Split(out, "\n") {
				if strings.Contains(line, k) {
					t.Errorf("key material %s… in: %s", k[:8], strings.ReplaceAll(line, k, "<KEY>"))
				}
			}
		}
	}
}

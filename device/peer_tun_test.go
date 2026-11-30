/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package device

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/netip"
	"testing"
	"time"

	"github.com/gilles67/interguard/conn"
	"github.com/gilles67/interguard/tun/tuntest"
)

// hubTest is an InterGuard hub with two peers, each with its own TUN, facing
// two standard devices. Both tunnels use the same addresses (hub 1.0.0.1,
// remote 1.0.0.2), so only the per-peer TUNs can tell them apart.
type hubTest struct {
	hub        *Device
	hubPeers   [2]*Peer
	hubTUNs    [2]*tuntest.ChannelTUN
	carriers   [2]*carrierTUN // wraps hubTUNs, records carrier changes
	remotes    [2]*Device
	remoteTUNs [2]*tuntest.ChannelTUN
	remoteKeys [2]NoisePublicKey
}

var (
	hubIP    = netip.MustParseAddr("1.0.0.1")
	remoteIP = netip.MustParseAddr("1.0.0.2")
)

func newKey(t *testing.T) (NoisePrivateKey, NoisePublicKey) {
	var sk NoisePrivateKey
	if _, err := rand.Read(sk[:]); err != nil {
		t.Fatal(err)
	}
	sk.clamp()
	return sk, sk.publicKey()
}

func testLogger(name string) *Logger {
	level := LogLevelError
	if testing.Verbose() {
		level = LogLevelVerbose
	}
	return NewLogger(level, name+": ")
}

func genHub(t *testing.T) *hubTest {
	t.Helper()
	h := &hubTest{}
	hubKey, hubPub := newKey(t)

	h.hub = NewDevice(nil, conn.NewDefaultBind(), testLogger("hub"))
	t.Cleanup(h.hub.Close)
	if err := h.hub.IpcSet(uapiCfg("private_key", hex.EncodeToString(hubKey[:]), "listen_port", "0")); err != nil {
		t.Fatal(err)
	}
	if err := h.hub.Up(); err != nil {
		t.Fatal(err)
	}

	for i := range h.remotes {
		key, pub := newKey(t)
		h.remoteKeys[i] = pub

		// A standard device, routing everything to the hub.
		h.remoteTUNs[i] = tuntest.NewChannelTUN()
		r := NewDevice(h.remoteTUNs[i].TUN(), conn.NewDefaultBind(), testLogger(fmt.Sprintf("remote%d", i)))
		h.remotes[i] = r
		t.Cleanup(r.Close)
		err := r.IpcSet(uapiCfg(
			"private_key", hex.EncodeToString(key[:]),
			"listen_port", "0",
			"public_key", hex.EncodeToString(hubPub[:]),
			"endpoint", fmt.Sprintf("127.0.0.1:%d", h.hub.net.port),
			"allowed_ip", "0.0.0.0/0",
			"allowed_ip", "::/0",
		))
		if err != nil {
			t.Fatal(err)
		}
		if err := r.Up(); err != nil {
			t.Fatal(err)
		}

		// The hub side: no allowed_ip at all, its own TUN instead.
		err = h.hub.IpcSet(uapiCfg(
			"public_key", hex.EncodeToString(pub[:]),
			"endpoint", fmt.Sprintf("127.0.0.1:%d", r.net.port),
		))
		if err != nil {
			t.Fatal(err)
		}
		h.hubPeers[i] = h.hub.LookupPeer(pub)
		h.hubTUNs[i] = tuntest.NewChannelTUN()
		h.carriers[i] = &carrierTUN{Device: h.hubTUNs[i].TUN(), states: make(chan bool, 100)}
		if err := h.hubPeers[i].AttachTUN(h.carriers[i]); err != nil {
			t.Fatal(err)
		}
	}
	return h
}

// transit writes msg to from and expects it on to.
func transit(t *testing.T, from, to *tuntest.ChannelTUN, msg []byte) {
	t.Helper()
	from.Outbound <- msg
	select {
	case got := <-to.Inbound:
		if !bytes.Equal(got, msg) {
			t.Errorf("packet did not transit correctly")
		}
	case <-time.After(5 * time.Second):
		t.Errorf("packet did not transit")
	}
}

// silent expects no packet on tun for a short while.
func silent(t *testing.T, tun *tuntest.ChannelTUN, what string) {
	t.Helper()
	select {
	case <-tun.Inbound:
		t.Errorf("unexpected packet: %s", what)
	case <-time.After(300 * time.Millisecond):
	}
}

func TestHubPeerTUNPing(t *testing.T) {
	goroutineLeakCheck(t)
	h := genHub(t)
	for i := range h.hubTUNs {
		other := h.hubTUNs[1-i]
		t.Run(fmt.Sprintf("peer %d", i), func(t *testing.T) {
			// Hub to remote: the packet goes to the peer of the TUN it was
			// written to, although both peers would match its destination.
			transit(t, h.hubTUNs[i], h.remoteTUNs[i], tuntest.Ping(remoteIP, hubIP))
			silent(t, h.remoteTUNs[1-i], "packet sent to the wrong peer")
			// Remote to hub: delivered on this peer's TUN only.
			transit(t, h.remoteTUNs[i], h.hubTUNs[i], tuntest.Ping(hubIP, remoteIP))
			silent(t, other, "packet delivered on the wrong TUN")
		})
	}
}

func TestHubSourceFilter(t *testing.T) {
	h := genHub(t)
	other := netip.MustParseAddr("10.9.9.9")

	// No filter by default: any source is accepted.
	transit(t, h.remoteTUNs[0], h.hubTUNs[0], tuntest.Ping(hubIP, other))

	h.hubPeers[0].SetSourceFilter([]netip.Prefix{netip.PrefixFrom(remoteIP, 32)})
	transit(t, h.remoteTUNs[0], h.hubTUNs[0], tuntest.Ping(hubIP, remoteIP))
	h.remoteTUNs[0].Outbound <- tuntest.Ping(hubIP, other)
	silent(t, h.hubTUNs[0], "filtered source delivered")

	// The filter is per peer.
	transit(t, h.remoteTUNs[1], h.hubTUNs[1], tuntest.Ping(hubIP, other))

	h.hubPeers[0].SetSourceFilter(nil)
	transit(t, h.remoteTUNs[0], h.hubTUNs[0], tuntest.Ping(hubIP, other))

	// The filter never shows up as AllowedIPs (it uses its own trie).
	h.hubPeers[0].SetSourceFilter([]netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")})
	h.hub.allowedips.EntriesForPeer(h.hubPeers[0], func(p netip.Prefix) bool {
		t.Errorf("unexpected AllowedIPs entry %v", p)
		return true
	})
}

func TestHubRemovePeerClosesTUN(t *testing.T) {
	goroutineLeakCheck(t)
	h := genHub(t)
	transit(t, h.hubTUNs[0], h.remoteTUNs[0], tuntest.Ping(remoteIP, hubIP))

	h.hub.RemovePeer(h.remoteKeys[0])
	waitClosed(t, h.hubTUNs[0])
	if err := h.hubPeers[0].AttachTUN(tuntest.NewChannelTUN().TUN()); err == nil {
		t.Error("AttachTUN on a removed peer should fail")
	}

	// The other peer is unaffected.
	transit(t, h.hubTUNs[1], h.remoteTUNs[1], tuntest.Ping(remoteIP, hubIP))
	transit(t, h.remoteTUNs[1], h.hubTUNs[1], tuntest.Ping(hubIP, remoteIP))

	// Closing the device closes the remaining TUN.
	h.hub.Close()
	waitClosed(t, h.hubTUNs[1])
}

func TestAttachTUNTwice(t *testing.T) {
	h := genHub(t)
	if err := h.hubPeers[0].AttachTUN(tuntest.NewChannelTUN().TUN()); err == nil {
		t.Error("second AttachTUN should fail")
	}
}

func TestAttachTUNClosedDevice(t *testing.T) {
	h := genHub(t)
	h.hub.Close()
	if err := h.hubPeers[0].AttachTUN(tuntest.NewChannelTUN().TUN()); err == nil {
		t.Error("AttachTUN on a closed device should fail")
	}
}

// waitClosed waits until a ChannelTUN is closed, which closes its events.
func waitClosed(t *testing.T, tun *tuntest.ChannelTUN) {
	t.Helper()
	timeout := time.After(5 * time.Second)
	for {
		select {
		case _, ok := <-tun.TUN().Events():
			if !ok {
				return
			}
		case <-timeout:
			t.Fatal("TUN was not closed")
		}
	}
}

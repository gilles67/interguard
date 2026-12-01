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
	"encoding/hex"
	"errors"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gilles67/interguard/config"
	"github.com/gilles67/interguard/device"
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

func TestStartMissingVRF(t *testing.T) {
	needRoot(t)
	// No VRF: the first interface fails, and nothing is left behind.
	if _, err := startTestHub(t, integrationConfig); err == nil || !strings.Contains(err.Error(), "VRF ig-test-vrf") {
		t.Fatalf("error = %v, want a VRF error", err)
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

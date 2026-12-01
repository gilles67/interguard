//go:build integration

/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package conn

// InterGuard runs one hub per WAN with `ip vrf exec VRF interguard HUB`. ip vrf
// exec attaches a cgroup BPF program that sets sk_bound_dev_if to the VRF on
// every socket the process creates, which is what SO_BINDTODEVICE does. This
// test reproduces that effect with SO_BINDTODEVICE (cgroup BPF needs real
// root) and checks that StdNetBind works on VRF-bound sockets:
//
//   - two VRF pairs with the same addresses stay apart;
//   - two binds use the same port in two VRFs (two hubs, same ListenPort);
//   - a sticky source (IP_PKTINFO naming the WAN interface, a VRF slave, while
//     the socket is bound to the VRF itself) is accepted by the kernel.
//
// Note: with UDP GRO (Linux 5.12+), upstream StdNetBind does not learn sticky
// sources from received packets (splitCoalescedMessages does not copy the
// control messages), so the sticky path is rarely used; it is forced here.
//
// Run as root in a throwaway netns, e.g.: unshare -Urn go test -tags integration ./conn

import (
	"net"
	"net/netip"
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"
)

// bindDevice, when set, makes new sockets bound to it, like ip vrf exec.
var bindDevice string

func init() {
	controlFns = append(controlFns, func(network, address string, c syscall.RawConn) error {
		var err error
		if bindDevice != "" {
			c.Control(func(fd uintptr) {
				err = unix.BindToDevice(int(fd), bindDevice)
			})
		}
		return err
	})
}

// vrfLink creates VRF name (table) and returns it.
func vrfLink(t *testing.T, name string, table uint32) {
	t.Helper()
	vrf := &netlink.Vrf{LinkAttrs: netlink.LinkAttrs{Name: name}, Table: table}
	if err := netlink.LinkAdd(vrf); err != nil {
		t.Fatalf("add VRF %s: %v", name, err)
	}
	t.Cleanup(func() { netlink.LinkDel(vrf) })
	if err := netlink.LinkSetUp(vrf); err != nil {
		t.Fatal(err)
	}
}

// vethPair links a (in VRF vrfA, address addrA) to b (in vrfB, addrB).
func vethPair(t *testing.T, a, vrfA, addrA, b, vrfB, addrB string) {
	t.Helper()
	veth := &netlink.Veth{LinkAttrs: netlink.LinkAttrs{Name: a}, PeerName: b}
	if err := netlink.LinkAdd(veth); err != nil {
		t.Fatalf("add veth %s: %v", a, err)
	}
	t.Cleanup(func() { netlink.LinkDel(veth) })
	for _, end := range [][3]string{{a, vrfA, addrA}, {b, vrfB, addrB}} {
		link, err := netlink.LinkByName(end[0])
		if err != nil {
			t.Fatal(err)
		}
		vrf, err := netlink.LinkByName(end[1])
		if err != nil {
			t.Fatal(err)
		}
		if err := netlink.LinkSetMasterByIndex(link, vrf.Attrs().Index); err != nil {
			t.Fatal(err)
		}
		addr, err := netlink.ParseAddr(end[2])
		if err != nil {
			t.Fatal(err)
		}
		if err := netlink.AddrAdd(link, addr); err != nil {
			t.Fatal(err)
		}
		if err := netlink.LinkSetUp(link); err != nil {
			t.Fatal(err)
		}
	}
}

// openIn opens a StdNetBind whose sockets are bound to vrf.
func openIn(t *testing.T, vrf string, port uint16) (*StdNetBind, ReceiveFunc, uint16) {
	t.Helper()
	bindDevice = vrf
	defer func() { bindDevice = "" }()
	bind := NewStdNetBind().(*StdNetBind)
	fns, actual, err := bind.Open(port)
	if err != nil {
		t.Fatalf("open bind in %s: %v", vrf, err)
	}
	t.Cleanup(func() { bind.Close() })
	return bind, fns[0], actual // Open returns the IPv4 receive function first
}

type received struct {
	data string
	ep   Endpoint
}

// receive delivers the packets read by fn on a channel.
func receive(t *testing.T, bind *StdNetBind, fn ReceiveFunc) chan received {
	ch := make(chan received, 10)
	go func() {
		// The receive function needs a full batch of buffers.
		n := bind.BatchSize()
		bufs := make([][]byte, n)
		for i := range bufs {
			bufs[i] = make([]byte, 1500)
		}
		sizes := make([]int, n)
		eps := make([]Endpoint, n)
		for {
			count, err := fn(bufs, sizes, eps)
			if err != nil {
				close(ch)
				return
			}
			for i := 0; i < count; i++ {
				if sizes[i] > 0 {
					ch <- received{string(bufs[i][:sizes[i]]), eps[i]}
				}
			}
		}
	}()
	return ch
}

func expect(t *testing.T, ch chan received, want, who string) received {
	t.Helper()
	select {
	case r, ok := <-ch:
		if !ok {
			t.Fatalf("%s: receive failed", who)
		}
		if r.data != want {
			t.Fatalf("%s got %q, want %q", who, r.data, want)
		}
		return r
	case <-time.After(3 * time.Second):
		t.Fatalf("%s did not receive %q", who, want)
	}
	return received{}
}

func silent(t *testing.T, ch chan received, who string) {
	t.Helper()
	select {
	case r := <-ch:
		t.Errorf("%s unexpectedly received %q", who, r.data)
	case <-time.After(300 * time.Millisecond):
	}
}

func TestStdNetBindInVRF(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root: run with unshare -Urn")
	}
	lo, err := netlink.LinkByName("lo")
	if err == nil {
		netlink.LinkSetUp(lo)
	}

	// Two "WANs" with the same addressing: hub side 10.9.0.1, remote 10.9.0.2.
	vrfLink(t, "wan1", 10)
	vrfLink(t, "remote1", 11)
	vrfLink(t, "wan2", 20)
	vrfLink(t, "remote2", 21)
	vethPair(t, "w1", "wan1", "10.9.0.1/24", "r1", "remote1", "10.9.0.2/24")
	vethPair(t, "w2", "wan2", "10.9.0.1/24", "r2", "remote2", "10.9.0.2/24")

	// Two hubs on the same port, one per WAN VRF; one remote per WAN.
	hub1, hub1Recv, _ := openIn(t, "wan1", 51820)
	hub2, hub2Recv, _ := openIn(t, "wan2", 51820)
	rem1, rem1Recv, rem1Port := openIn(t, "remote1", 0)
	rem2, rem2Recv, rem2Port := openIn(t, "remote2", 0)
	hub1Ch, hub2Ch := receive(t, hub1, hub1Recv), receive(t, hub2, hub2Recv)
	rem1Ch, rem2Ch := receive(t, rem1, rem1Recv), receive(t, rem2, rem2Recv)

	// Each hub reaches the remote of its own WAN only, although both remotes
	// have the same address.
	for _, c := range []struct {
		hub      *StdNetBind
		port     uint16
		msg      string
		mine     chan received
		other    chan received
		name     string
		hubCh    chan received
		remote   *StdNetBind
		hubIface string
	}{
		{hub1, rem1Port, "to remote1", rem1Ch, rem2Ch, "remote1", hub1Ch, rem1, "w1"},
		{hub2, rem2Port, "to remote2", rem2Ch, rem1Ch, "remote2", hub2Ch, rem2, "w2"},
	} {
		ep, err := c.hub.ParseEndpoint(netip.AddrPortFrom(netip.MustParseAddr("10.9.0.2"), c.port).String())
		if err != nil {
			t.Fatal(err)
		}
		if err := c.hub.Send([][]byte{[]byte(c.msg)}, ep); err != nil {
			t.Fatalf("send %s: %v", c.msg, err)
		}
		r := expect(t, c.mine, c.msg, c.name)
		silent(t, c.other, "the other WAN's remote")

		// The remote answers to the hub's address and port, in its VRF.
		if err := c.remote.Send([][]byte{[]byte("reply")}, r.ep); err != nil {
			t.Fatalf("%s reply: %v", c.name, err)
		}
		back := expect(t, c.hubCh, "reply", "hub of "+c.name)

		// The hub answers with a sticky source, as it would after learning
		// it: 10.9.0.1 on the WAN interface. IP_PKTINFO then names a VRF
		// slave while the socket is bound to the VRF; it must get through.
		iface, err := net.InterfaceByName(c.hubIface)
		if err != nil {
			t.Fatal(err)
		}
		hubEP := back.ep.(*StdNetEndpoint)
		setSrc(hubEP, netip.MustParseAddr("10.9.0.1"), int32(iface.Index))
		if err := c.hub.Send([][]byte{[]byte("sticky")}, hubEP); err != nil {
			t.Fatalf("hub sticky send to %s: %v", c.name, err)
		}
		expect(t, c.mine, "sticky", c.name)
		silent(t, c.other, "the other WAN's remote")
	}
}

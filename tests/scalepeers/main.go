//go:build linux && interguard_bench

/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

// Command scalepeers runs N standard WireGuard peers of one hub in a single
// process, for tests/scale.sh and tests/soak.sh. Test builds only (go build
// -tags interguard_bench): never shipped.
//
// Each peer is a wireguard-go device (the device package, which behaves as
// upstream for a peer without its own interface) with its own key, its own
// UDP port and an in-memory TUN, so that 200 peers cost one process instead
// of 200 processes and namespaces. Peer i has the tunnel address 10.201.A.B+1
// facing the hub's 10.201.A.B (A = i/128, B = 2 x (i%128)), and answers
// pings to it.
//
//	scalepeers -n 200 -hub 10.99.0.1:51820 -hub-key BASE64 -listen 10.99.0.2 \
//	    -peers-conf peers.conf -traffic ring
//
// It writes the hub's [Peer] sections to -peers-conf (interfaces p0000,
// p0001...), runs until SIGTERM, then prints one line of JSON. SIGUSR1
// starts traffic, SIGUSR2 stops it: each peer sends -rate echo requests per
// second, to the hub (-traffic hub) or to the next peer through the hub
// (-traffic ring), and counts the replies.
package main

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"net/netip"
	"os"
	"os/signal"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/gilles67/interguard/conn"
	"github.com/gilles67/interguard/device"
	"github.com/gilles67/interguard/tun/tuntest"
	"golang.org/x/crypto/curve25519"
)

var stats struct{ sent, replies, answered, other atomic.Uint64 }

type peer struct {
	i      int
	dev    *device.Device
	tun    *tuntest.ChannelTUN
	hubIP  netip.Addr
	selfIP netip.Addr
	pub    [32]byte
	port   int
}

// addrs returns the hub's and the peer's tunnel addresses of peer i.
func addrs(i int) (hub, self netip.Addr) {
	a, b := byte(i/128), byte(2*(i%128))
	return netip.AddrFrom4([4]byte{10, 201, a, b}), netip.AddrFrom4([4]byte{10, 201, a, b + 1})
}

func checksum(b []byte) uint16 {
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

// echo builds an IPv4 ICMP echo (request: typ 8, reply: typ 0).
func echo(typ byte, src, dst netip.Addr, id, seq uint16) []byte {
	pkt := make([]byte, 20+8+32)
	ip, icmp := pkt[:20], pkt[20:]
	ip[0] = 0x45
	binary.BigEndian.PutUint16(ip[2:], uint16(len(pkt)))
	ip[8] = 64
	ip[9] = 1
	s, d := src.As4(), dst.As4()
	copy(ip[12:16], s[:])
	copy(ip[16:20], d[:])
	binary.BigEndian.PutUint16(ip[10:], checksum(ip))
	icmp[0] = typ
	binary.BigEndian.PutUint16(icmp[4:], id)
	binary.BigEndian.PutUint16(icmp[6:], seq)
	copy(icmp[8:], "interguard scale test payload..")
	binary.BigEndian.PutUint16(icmp[2:], checksum(icmp))
	return pkt
}

// reply turns an IPv4 ICMP echo request into its reply, payload unchanged
// (ping reads its send time there).
func reply(req []byte) []byte {
	pkt := append([]byte(nil), req...)
	ihl := int(pkt[0]&0x0f) * 4
	copy(pkt[12:16], req[16:20])
	copy(pkt[16:20], req[12:16])
	pkt[8] = 64
	pkt[10], pkt[11] = 0, 0
	binary.BigEndian.PutUint16(pkt[10:], checksum(pkt[:ihl]))
	icmp := pkt[ihl:]
	icmp[0] = 0
	icmp[2], icmp[3] = 0, 0
	binary.BigEndian.PutUint16(icmp[2:], checksum(icmp))
	return pkt
}

// receive answers echo requests to the peer's address and counts replies.
func (p *peer) receive() {
	for pkt := range p.tun.Inbound {
		if len(pkt) < 28 || pkt[0]>>4 != 4 || pkt[9] != 1 {
			stats.other.Add(1)
			continue
		}
		dst := netip.AddrFrom4([4]byte(pkt[16:20]))
		switch pkt[20] {
		case 8: // request: the reply carries the request's payload back
			if dst == p.selfIP {
				p.tun.Outbound <- reply(pkt)
				stats.answered.Add(1)
			}
		case 0: // reply
			stats.replies.Add(1)
		default:
			stats.other.Add(1)
		}
	}
}

func main() {
	n := flag.Int("n", 10, "number of peers")
	hub := flag.String("hub", "", "hub endpoint, ADDR:PORT")
	hubKey := flag.String("hub-key", "", "hub's public key (base64)")
	listen := flag.String("listen", "", "this namespace's address, for the hub's Endpoint lines")
	basePort := flag.Int("base-port", 52000, "UDP port of peer 0; peer i uses base+i")
	keepalive := flag.Int("keepalive", 1, "PersistentKeepalive, both sides")
	deadTimeout := flag.Int("dead-timeout", 0, "DeadTimeout of the hub's peers, 0: default")
	peersConf := flag.String("peers-conf", "", "file to write the hub's [Peer] sections to")
	traffic := flag.String("traffic", "hub", "hub (to the hub's address) or ring (to the next peer, through the hub)")
	rate := flag.Int("rate", 10, "echo requests per second and peer, while traffic is on")
	flag.Parse()

	fail := func(format string, args ...any) {
		fmt.Fprintf(os.Stderr, "scalepeers: "+format+"\n", args...)
		os.Exit(2)
	}
	hubPub, err := base64.StdEncoding.DecodeString(*hubKey)
	if err != nil || len(hubPub) != 32 || *hub == "" || *listen == "" || *peersConf == "" || *n < 1 || *n > 16384 {
		fail("-n 1..16384, -hub, -hub-key, -listen and -peers-conf are needed")
	}
	logger := device.NewLogger(device.LogLevelError, "")

	peers := make([]*peer, *n)
	var conf strings.Builder
	for i := range peers {
		var sk [32]byte
		if _, err := rand.Read(sk[:]); err != nil {
			fail("%v", err)
		}
		sk[0] &= 248
		sk[31] = (sk[31] & 127) | 64
		pub, err := curve25519.X25519(sk[:], curve25519.Basepoint)
		if err != nil {
			fail("%v", err)
		}
		hubIP, selfIP := addrs(i)
		p := &peer{i: i, tun: tuntest.NewChannelTUN(), hubIP: hubIP, selfIP: selfIP, port: *basePort + i}
		copy(p.pub[:], pub)
		p.dev = device.NewDevice(p.tun.TUN(), conn.NewDefaultBind(), logger)
		err = p.dev.IpcSet(fmt.Sprintf("private_key=%s\nlisten_port=%d\npublic_key=%s\nendpoint=%s\nallowed_ip=0.0.0.0/0\npersistent_keepalive_interval=%d\n",
			hex.EncodeToString(sk[:]), p.port, hex.EncodeToString(hubPub), *hub, *keepalive))
		if err != nil {
			fail("peer %d: %v", i, err)
		}
		if err := p.dev.Up(); err != nil {
			fail("peer %d: %v", i, err)
		}
		go p.receive()
		peers[i] = p
		fmt.Fprintf(&conf, "\n[Peer]\nPublicKey = %s\nEndpoint = %s:%d\nPersistentKeepalive = %d\n",
			base64.StdEncoding.EncodeToString(p.pub[:]), *listen, p.port, *keepalive)
		if *deadTimeout > 0 {
			fmt.Fprintf(&conf, "DeadTimeout = %d\n", *deadTimeout)
		}
		fmt.Fprintf(&conf, "Interface = p%04d\nAddress = %s/31\n", i, hubIP)
	}
	if err := os.WriteFile(*peersConf, []byte(conf.String()), 0o600); err != nil {
		fail("%v", err)
	}

	var on atomic.Bool
	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGINT, syscall.SIGUSR1, syscall.SIGUSR2)
	tick := time.NewTicker(time.Second / time.Duration(max(*rate, 1)))
	defer tick.Stop()
	var seq uint16
	for {
		select {
		case s := <-sigs:
			switch s {
			case syscall.SIGUSR1:
				on.Store(true)
			case syscall.SIGUSR2:
				on.Store(false)
			default:
				out, _ := json.Marshal(map[string]uint64{"requests_sent": stats.sent.Load(), "replies": stats.replies.Load(),
					"requests_answered": stats.answered.Load(), "other_packets": stats.other.Load()})
				fmt.Println(string(out))
				for _, p := range peers {
					p.dev.Close()
				}
				return
			}
		case <-tick.C:
			if !on.Load() {
				continue
			}
			seq++
			for _, p := range peers {
				dst := p.hubIP
				if *traffic == "ring" {
					dst = peers[(p.i+1)%len(peers)].selfIP
				}
				select {
				case p.tun.Outbound <- echo(8, p.selfIP, dst, uint16(p.i), seq):
					stats.sent.Add(1)
				default: // the device is not keeping up: count it as not sent
				}
			}
		}
	}
}

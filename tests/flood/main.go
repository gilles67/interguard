//go:build linux && interguard_bench

/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

// Command flood sends WireGuard handshake initiations (message type 1) to a
// hub, for the flood test of the BGP bench (tests/bgp/run.sh --scenario
// flood). Test builds only (go build -tags interguard_bench): never shipped.
//
//	flood -target 100.64.1.1:51820 -hub-key BASE64 -mode valid-mac1 \
//	    -sources 100.64.1.128/26 -rate 20000 -duration 60s
//
// Modes:
//
//	invalid-mac1  random bytes with a wrong mac1: what anyone can send
//	valid-mac1    a correct mac1 for the hub's public key (which is not
//	              secret) and random content (static key...): the hub
//	              must decrypt to find out; under load, the hub answers
//	              with cookie replies, and the flood then adds a valid mac2
//	              from each source's cookie, as a real attacker would, so
//	              that the per-source rate limiter is exercised too
//
// -sources: one UDP socket bound to each address of the prefix (they must
// be on an interface of this namespace). -spoof PREFIX instead sends from
// random addresses of PREFIX through a raw socket (IP_HDRINCL): such
// sources never get the cookie replies.
//
// At the end, prints one line of JSON: messages sent, cookie replies
// received and used.
package main

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math/rand/v2"
	"net"
	"net/netip"
	"os"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/crypto/blake2s"
	"golang.org/x/crypto/chacha20poly1305"
)

const (
	initiationSize  = 148
	cookieReplySize = 64
	mac1Offset      = initiationSize - 32
	mac2Offset      = initiationSize - 16
	labelMAC1       = "mac1----"
	labelCookie     = "cookie--"
	cookieLifetime  = 120 * time.Second
	mac1History     = 256 // per source: mac1 of recent messages, for cookie replies
)

type stats struct {
	Sent          uint64 `json:"sent"`
	CookieReplies uint64 `json:"cookie_replies"`
	CookiesUsed   uint64 `json:"cookies_used"`
	SendErrors    uint64 `json:"send_errors"`
	// Seconds from the first message to the last: the flood stops at its
	// deadline, but a starved machine may send less, never longer.
	Elapsed float64 `json:"elapsed_seconds"`
}

var st struct{ sent, replies, used, errors atomic.Uint64 }

// keys derived from the hub's public key, as in device/cookie.go.
type keys struct {
	mac1   [32]byte
	cookie [32]byte
}

func deriveKeys(pub []byte) keys {
	var k keys
	h, _ := blake2s.New256(nil)
	h.Write([]byte(labelMAC1))
	h.Write(pub)
	h.Sum(k.mac1[:0])
	h, _ = blake2s.New256(nil)
	h.Write([]byte(labelCookie))
	h.Write(pub)
	h.Sum(k.cookie[:0])
	return k
}

// source is one sending address with its cookie state.
type source struct {
	conn   *net.UDPConn
	mu     sync.Mutex
	mac1s  map[uint32][16]byte // sender index -> mac1 of that message
	order  []uint32
	cookie [16]byte
	since  time.Time // zero: no cookie
}

func (s *source) remember(index uint32, mac1 []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.order) >= mac1History {
		delete(s.mac1s, s.order[0])
		s.order = s.order[1:]
	}
	s.mac1s[index] = [16]byte(mac1)
	s.order = append(s.order, index)
}

// initiation fills msg with a handshake initiation of random content.
func initiation(msg []byte, k *keys, valid bool, s *source) {
	for i := range msg {
		msg[i] = byte(rand.Uint32())
	}
	binary.LittleEndian.PutUint32(msg, 1)
	if !valid {
		return
	}
	mac, _ := blake2s.New128(k.mac1[:])
	mac.Write(msg[:mac1Offset])
	mac.Sum(msg[mac1Offset:mac1Offset])
	for i := mac2Offset; i < initiationSize; i++ {
		msg[i] = 0
	}
	if s == nil {
		return
	}
	s.mu.Lock()
	cookie, since := s.cookie, s.since
	s.mu.Unlock()
	if !since.IsZero() && time.Since(since) < cookieLifetime {
		mac, _ := blake2s.New128(cookie[:])
		mac.Write(msg[:mac2Offset])
		mac.Sum(msg[mac2Offset:mac2Offset])
		st.used.Add(1)
	}
	s.remember(binary.LittleEndian.Uint32(msg[4:]), msg[mac1Offset:mac2Offset])
}

// readReplies decrypts the cookie replies a source receives.
func (s *source) readReplies(k *keys) {
	aead, _ := chacha20poly1305.NewX(k.cookie[:])
	buf := make([]byte, 1500)
	for {
		n, err := s.conn.Read(buf)
		if err != nil {
			return
		}
		if n != cookieReplySize || binary.LittleEndian.Uint32(buf) != 3 {
			continue
		}
		st.replies.Add(1)
		receiver := binary.LittleEndian.Uint32(buf[4:])
		s.mu.Lock()
		mac1, ok := s.mac1s[receiver]
		s.mu.Unlock()
		if !ok {
			continue
		}
		cookie, err := aead.Open(nil, buf[8:32], buf[32:64], mac1[:])
		if err != nil || len(cookie) != 16 {
			continue
		}
		s.mu.Lock()
		s.cookie, s.since = [16]byte(cookie), time.Now()
		s.mu.Unlock()
	}
}

func hosts(prefix netip.Prefix) []netip.Addr {
	var out []netip.Addr
	p := prefix.Masked()
	for a := p.Addr(); p.Contains(a); a = a.Next() {
		if p.Bits() < 31 && (a == p.Addr() || !p.Contains(a.Next())) {
			continue // network and broadcast addresses
		}
		out = append(out, a)
	}
	return out
}

// spoofer sends from random source addresses with a raw socket.
type spoofer struct {
	fd     int
	target netip.AddrPort
	addrs  []netip.Addr
	pkt    []byte
}

func newSpoofer(target netip.AddrPort, prefix netip.Prefix) (*spoofer, error) {
	if !target.Addr().Is4() || !prefix.Addr().Is4() {
		return nil, errors.New("-spoof: IPv4 only")
	}
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_RAW, syscall.IPPROTO_RAW)
	if err != nil {
		return nil, fmt.Errorf("raw socket (needs CAP_NET_RAW): %w", err)
	}
	return &spoofer{fd: fd, target: target, addrs: hosts(prefix), pkt: make([]byte, 20+8+initiationSize)}, nil
}

// send sends msg from a random source; the kernel fills the IP checksum,
// the UDP checksum is left out (optional over IPv4).
func (sp *spoofer) send(msg []byte) error {
	p := sp.pkt
	clear(p[:28])
	p[0] = 0x45
	binary.BigEndian.PutUint16(p[2:], uint16(len(p)))
	p[8] = 64
	p[9] = syscall.IPPROTO_UDP
	src := sp.addrs[rand.IntN(len(sp.addrs))].As4()
	dst := sp.target.Addr().As4()
	copy(p[12:16], src[:])
	copy(p[16:20], dst[:])
	binary.BigEndian.PutUint16(p[20:], uint16(1024+rand.IntN(60000)))
	binary.BigEndian.PutUint16(p[22:], sp.target.Port())
	binary.BigEndian.PutUint16(p[24:], uint16(8+len(msg)))
	copy(p[28:], msg)
	return syscall.Sendto(sp.fd, p, 0, &syscall.SockaddrInet4{Addr: dst})
}

func main() {
	target := flag.String("target", "", "hub address and port, ADDR:PORT")
	hubKey := flag.String("hub-key", "", "hub's public key (base64), for valid-mac1")
	mode := flag.String("mode", "invalid-mac1", "invalid-mac1 or valid-mac1")
	sources := flag.String("sources", "", "prefix of the local source addresses (one socket each)")
	spoof := flag.String("spoof", "", "prefix of spoofed source addresses (raw socket)")
	rate := flag.Int("rate", 1000, "messages per second, all sources together")
	duration := flag.Duration("duration", 10*time.Second, "how long to send")
	flag.Parse()

	fail := func(format string, args ...any) {
		fmt.Fprintf(os.Stderr, "flood: "+format+"\n", args...)
		os.Exit(2)
	}
	dst, err := netip.ParseAddrPort(*target)
	if err != nil {
		fail("-target: %v", err)
	}
	valid := false
	switch *mode {
	case "invalid-mac1":
	case "valid-mac1":
		valid = true
	default:
		fail("-mode: invalid-mac1 or valid-mac1")
	}
	var k keys
	if valid {
		pub, err := base64.StdEncoding.DecodeString(*hubKey)
		if err != nil || len(pub) != 32 {
			fail("-hub-key: a base64 public key is needed with valid-mac1")
		}
		k = deriveKeys(pub)
	}
	if (*sources == "") == (*spoof == "") {
		fail("give -sources or -spoof")
	}

	var srcs []*source
	var sp *spoofer
	if *sources != "" {
		prefix, err := netip.ParsePrefix(*sources)
		if err != nil {
			fail("-sources: %v", err)
		}
		for _, a := range hosts(prefix) {
			c, err := net.DialUDP("udp", net.UDPAddrFromAddrPort(netip.AddrPortFrom(a, 0)), net.UDPAddrFromAddrPort(dst))
			if err != nil {
				fail("source %s: %v (is it an address of this namespace?)", a, err)
			}
			s := &source{conn: c, mac1s: map[uint32][16]byte{}}
			srcs = append(srcs, s)
			go s.readReplies(&k)
		}
	} else {
		prefix, err := netip.ParsePrefix(*spoof)
		if err != nil {
			fail("-spoof: %v", err)
		}
		if sp, err = newSpoofer(dst, prefix); err != nil {
			fail("%v", err)
		}
	}

	// Paced in 1 ms steps, round robin over the sources.
	msg := make([]byte, initiationSize)
	start := time.Now()
	end := start.Add(*duration)
	next := 0
	var due float64
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	last := start
	var first, final time.Time
sending:
	for now := range tick.C {
		if now.After(end) {
			break
		}
		due += float64(*rate) * now.Sub(last).Seconds()
		last = now
		for ; due >= 1; due-- {
			// A starved process catches up in one burst: stop at the
			// deadline all the same, so that the flood never lasts longer
			// than -duration (the bench's bounds depend on it).
			if next%256 == 0 && time.Now().After(end) {
				break sending
			}
			var err error
			if sp != nil {
				initiation(msg, &k, valid, nil)
				err = sp.send(msg)
			} else {
				s := srcs[next%len(srcs)]
				next++
				initiation(msg, &k, valid, s)
				_, err = s.conn.Write(msg)
			}
			if err != nil {
				st.errors.Add(1)
			} else {
				st.sent.Add(1)
				final = time.Now()
				if first.IsZero() {
					first = final
				}
			}
			if sp != nil {
				next++ // counts messages for the deadline check
			}
		}
	}
	time.Sleep(200 * time.Millisecond) // the last cookie replies
	out, _ := json.Marshal(stats{Sent: st.sent.Load(), CookieReplies: st.replies.Load(), CookiesUsed: st.used.Load(),
		SendErrors: st.errors.Load(), Elapsed: final.Sub(first).Seconds()})
	fmt.Println(string(out))
}

//go:build !windows

/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

// Package hubstate reads the state of running hubs from their UAPI sockets
// (get=1) into Go structs, shared by `interguard status`, igctl and the
// metrics. Private and preshared keys are dropped while parsing: they never
// reach these structs.
package hubstate

import (
	"bufio"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gilles67/interguard/config"
	"github.com/gilles67/interguard/ipc"
)

// Hub is the state of one running hub.
type Hub struct {
	Name       string
	PID        int    // 0: unknown
	WANVRF     string // VRF of the hub's process; "": default VRF, or unknown
	PublicKey  string // base64; "": no private key
	ListenPort int
	FwMark     uint32 // 0: off
	Prefix     string
	OverlayVRF string
	// InterGuard is true for an InterGuard hub, false for a standard
	// WireGuard device answering on the same socket directory.
	InterGuard bool
	Counters   *Counters // nil: not reported (a hub before 0.2.0)
	Process    *Process  // nil: not reported (a hub before 0.3.0)
	Peers      []Peer    // sorted by interface name, then public key
}

// Counters are the monitoring counters of a hub, since it started.
type Counters struct {
	InvalidMAC1   uint64        // handshake messages dropped for an invalid mac1
	RateLimited   uint64        // handshake messages refused by the rate limiter
	CookieReplies uint64        // cookie replies sent
	UnknownPeer   uint64        // handshake initiations from a key that is not a peer (0.3.0)
	UnderLoad     time.Duration // total time under load
	UnderLoadNow  bool
}

// Process is the resource use of the hub's process, now.
type Process struct {
	Goroutines    uint64
	HeapBytes     uint64 // Go heap in use
	OpenFDs       uint64 // 0: not reported
	ResidentBytes uint64 // 0: not reported
}

// PeerCounters are the monitoring counters of a peer, since it was added.
type PeerCounters struct {
	HandshakeTimeouts uint64 // initiations without answer
	CarrierUps        uint64 // only for a peer with its own interface
	CarrierDowns      uint64
	InterfaceRestores uint64 // repairs after outside changes (0.3.0); only with Link
}

// Peer is the state of one peer of a hub.
type Peer struct {
	PublicKey           string // base64
	HasPresharedKey     bool
	Interface           string // full name; "": no interface of its own
	Endpoint            string // "": none
	LastHandshake       time.Time
	RxBytes             uint64
	TxBytes             uint64
	PersistentKeepalive int    // seconds, 0: off
	Carrier             string // "up", "down"; "": not reported
	CarrierReason       string
	Link                *Link         // nil: not reported (interface not set through UAPI)
	Counters            *PeerCounters // nil: not reported
}

// Link is the configuration of a peer's interface.
type Link struct {
	MTU          int
	Addresses    []netip.Prefix
	VRF          string // "": none
	VRFInherited bool   // VRF follows the hub's overlay VRF
	DeadTimeout  time.Duration
	AdminDown    bool // set down from outside, left down by the hub (0.3.0)
}

// Parse reads a UAPI get reply, up to the blank line that ends it. name is
// the hub's name; PID and WANVRF are left to the caller.
func Parse(name string, r io.Reader) (*Hub, error) {
	h := &Hub{Name: name}
	var (
		p    *Peer
		hsec int64
	)
	flush := func() {
		if p != nil {
			h.Peers = append(h.Peers, *p)
		}
	}
	link := func() *Link {
		if p.Link == nil {
			p.Link = &Link{}
		}
		return p.Link
	}
	process := func() *Process {
		if h.Process == nil {
			h.Process = &Process{}
		}
		return h.Process
	}
	counters := func() *Counters {
		if h.Counters == nil {
			h.Counters = &Counters{}
		}
		return h.Counters
	}
	peerCounters := func() *PeerCounters {
		if p.Counters == nil {
			p.Counters = &PeerCounters{}
		}
		return p.Counters
	}
	unsigned := func(value string) uint64 {
		n, _ := strconv.ParseUint(value, 10, 64)
		return n
	}
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			flush()
			slices.SortFunc(h.Peers, func(a, b Peer) int {
				return strings.Compare(a.Interface+"\x00"+a.PublicKey, b.Interface+"\x00"+b.PublicKey)
			})
			for _, p := range h.Peers {
				h.InterGuard = h.InterGuard || p.Interface != ""
			}
			return h, nil
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		num := func() int64 {
			n, _ := strconv.ParseInt(value, 10, 64)
			return n
		}
		switch key {
		case "errno":
			if value != "0" {
				return nil, fmt.Errorf("UAPI error %s", value)
			}
			continue
		case "public_key":
			flush()
			p, hsec = &Peer{}, 0
			if b, err := hex.DecodeString(value); err == nil {
				p.PublicKey = base64.StdEncoding.EncodeToString(b)
			}
			continue
		}
		if p == nil {
			switch key {
			case "private_key":
				// Only the public key is kept.
				var sk config.SecretKey
				if b, err := hex.DecodeString(value); err == nil && len(b) == len(sk) {
					copy(sk[:], b)
					if pub, err := sk.PublicKey(); err == nil {
						h.PublicKey = pub.String()
					}
					sk = config.SecretKey{}
				}
			case "listen_port":
				h.ListenPort = int(num())
			case "fwmark":
				fwmark, _ := strconv.ParseUint(value, 10, 32)
				h.FwMark = uint32(fwmark)
			case "prefix":
				h.Prefix, h.InterGuard = value, true
			case "overlay_vrf":
				h.OverlayVRF, h.InterGuard = value, true
			case "invalid_mac1_packets":
				counters().InvalidMAC1 = unsigned(value)
			case "rate_limited_handshakes":
				counters().RateLimited = unsigned(value)
			case "cookie_replies_sent":
				counters().CookieReplies = unsigned(value)
			case "unknown_peer_handshakes":
				counters().UnknownPeer = unsigned(value)
			case "process_goroutines":
				process().Goroutines = unsigned(value)
			case "process_heap_bytes":
				process().HeapBytes = unsigned(value)
			case "process_open_fds":
				process().OpenFDs = unsigned(value)
			case "process_resident_bytes":
				process().ResidentBytes = unsigned(value)
			case "under_load_seconds":
				secs, _ := strconv.ParseFloat(value, 64)
				counters().UnderLoad = time.Duration(secs * float64(time.Second))
			case "under_load":
				counters().UnderLoadNow = value == "true"
			}
			continue
		}
		switch key {
		case "preshared_key":
			// Only whether there is one.
			p.HasPresharedKey = strings.Trim(value, "0") != ""
		case "endpoint":
			p.Endpoint = value
		case "last_handshake_time_sec":
			hsec = num()
			if hsec > 0 {
				p.LastHandshake = time.Unix(hsec, 0)
			}
		case "last_handshake_time_nsec":
			if hsec > 0 {
				p.LastHandshake = time.Unix(hsec, num())
			}
		case "rx_bytes":
			p.RxBytes, _ = strconv.ParseUint(value, 10, 64)
		case "tx_bytes":
			p.TxBytes, _ = strconv.ParseUint(value, 10, 64)
		case "persistent_keepalive_interval":
			p.PersistentKeepalive = int(num())
		case "interface_name":
			p.Interface = value
		case "carrier":
			p.Carrier = value
		case "carrier_reason":
			p.CarrierReason = value
		case "mtu":
			link().MTU = int(num())
		case "address":
			if a, err := netip.ParsePrefix(value); err == nil {
				link().Addresses = append(link().Addresses, a)
			}
		case "vrf":
			link().VRF = value
		case "vrf_inherited":
			link().VRFInherited = value == "true"
		case "dead_timeout":
			link().DeadTimeout = time.Duration(num()) * time.Second
		case "admin_down":
			link().AdminDown = value == "true"
		case "interface_restores":
			peerCounters().InterfaceRestores = unsigned(value)
		case "handshake_timeouts":
			peerCounters().HandshakeTimeouts = unsigned(value)
		case "carrier_up_changes":
			peerCounters().CarrierUps = unsigned(value)
		case "carrier_down_changes":
			peerCounters().CarrierDowns = unsigned(value)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return nil, errors.New("truncated UAPI reply")
}

// Query asks the named hub for its state through its UAPI socket, and finds
// its process and WAN VRF.
// Errors name the hub, and the socket when the hub is not running.
func Query(name string) (*Hub, error) {
	c, err := dial(name)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	if err := c.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return nil, fmt.Errorf("hub %s: %w", name, err)
	}
	if _, err := io.WriteString(c, "get=1\n\n"); err != nil {
		return nil, fmt.Errorf("hub %s: %w", name, err)
	}
	h, err := Parse(name, c)
	if err != nil {
		return nil, fmt.Errorf("hub %s: %w", name, err)
	}
	if pid := peerPID(c); pid > 0 {
		h.PID = pid
		h.WANVRF = ProcessVRF(pid)
	}
	return h, nil
}

// Names lists the UAPI sockets (hubs, and standard WireGuard devices of
// wireguard-go), sorted.
func Names() ([]string, error) {
	paths, err := filepath.Glob(filepath.Join(ipc.SocketDirectory(), "*.sock"))
	if err != nil {
		return nil, err
	}
	names := make([]string, len(paths))
	for i, p := range paths {
		names[i] = strings.TrimSuffix(filepath.Base(p), ".sock")
	}
	return names, nil
}

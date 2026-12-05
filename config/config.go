/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

// Package config reads and validates InterGuard hub configuration files.
//
// The format is wg-quick-like INI, with one [Hub] section and one [Peer]
// section per peer. It is described in docs/configuration.md.
package config

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/netip"
	"time"

	"golang.org/x/crypto/curve25519"
)

const (
	// DefaultMTU is the peer interface MTU when MTU is not set.
	DefaultMTU = 1420

	// MaxInterfaceNameLen is the Linux interface name limit (IFNAMSIZ - 1).
	MaxInterfaceNameLen = 15

	// MinMTU and MaxMTU bound the MTU of a peer interface.
	MinMTU = 68
	MaxMTU = 65535

	// MinIPv6MTU is the smallest MTU on which Linux enables IPv6.
	MinIPv6MTU = 1280
)

// DefaultDeadTimeout is the dead timeout of a peer with the given
// PersistentKeepalive: three missed keepalives plus 5 s, or off without
// keepalives, since an idle but healthy tunnel then receives nothing.
func DefaultDeadTimeout(persistentKeepalive uint16) time.Duration {
	if persistentKeepalive == 0 {
		return 0
	}
	return time.Duration(3*int(persistentKeepalive)+5) * time.Second
}

// Config is a parsed and validated hub configuration.
type Config struct {
	Hub   Hub
	Peers []Peer

	// Warnings are problems that do not prevent the hub from running, in
	// file order.
	Warnings []Problem
}

// Hub is the [Hub] section: the UDP side shared by all peers.
type Hub struct {
	PrivateKey     SecretKey
	PrivateKeyFile string // file PrivateKey was read from, empty: written in the config
	ListenPort     uint16 // 0: random port
	Prefix         string // prepended to every peer interface name
	FwMark         uint32 // 0: off

	// OverlayVRF is the default overlay VRF (where BGP runs) of the peer
	// interfaces, empty: none. Peer.VRF already takes it into account.
	OverlayVRF     string
	OverlayVRFLine int // line of the OverlayVRF key, 0: not set
}

// Peer is one [Peer] section: a remote peer and its own network interface.
type Peer struct {
	Line int // line of the [Peer] header, for messages

	PublicKey           Key
	PresharedKey        SecretKey // zero: none
	PresharedKeyFile    string    // file PresharedKey was read from, empty: none
	Endpoint            string    // "host:port", not resolved; empty: none
	PersistentKeepalive uint16    // seconds, 0: off

	// DeadTimeout is how long the peer may stay silent before the carrier
	// of its interface goes down. 0: off, only the session state counts.
	DeadTimeout time.Duration

	Interface string         // name as written, without the hub prefix
	Name      string         // full interface name: hub Prefix + Interface
	Addresses []netip.Prefix // addresses assigned to the interface
	MTU       int

	// VRF is the overlay VRF the interface ends up in, empty: none. It is
	// the peer's VRF key if set (VRF = off gives none), else the hub's
	// OverlayVRF.
	VRF string
	// VRFInherited is true when the peer has no VRF key, so that VRF
	// follows the hub's OverlayVRF, even an empty one.
	VRFInherited bool
	VRFLine      int // line of the VRF key, 0: not set
}

// KeyLen is the length of a Curve25519 key in bytes.
const KeyLen = 32

// Key is a public key. It prints as base64.
type Key [KeyLen]byte

// SecretKey is a private or preshared key. It never prints its value, so
// that logging a Config cannot leak it.
type SecretKey [KeyLen]byte

// decodeKey accepts exactly the canonical base64 encoding of 32 bytes, as wg
// and igctl print keys: 44 characters, unused bits zero. Go's decoder alone
// would also accept CR and LF anywhere and non-zero unused bits, so that one
// key would have several spellings.
func decodeKey(s string) ([KeyLen]byte, error) {
	var k [KeyLen]byte
	if len(s) != base64.StdEncoding.EncodedLen(KeyLen) {
		return k, errors.New("not a valid key: expected 44 characters of base64 encoding 32 bytes, as printed by `igctl genkey`")
	}
	b, err := base64.StdEncoding.Strict().DecodeString(s)
	if err != nil || len(b) != KeyLen {
		return k, errors.New("not a valid key: expected 44 characters of base64 encoding 32 bytes, as printed by `igctl genkey`")
	}
	copy(k[:], b)
	return k, nil
}

// ParseKey decodes a base64 public key.
func ParseKey(s string) (Key, error) {
	k, err := decodeKey(s)
	return Key(k), err
}

// ParseSecretKey decodes a base64 private or preshared key.
func ParseSecretKey(s string) (SecretKey, error) {
	k, err := decodeKey(s)
	return SecretKey(k), err
}

func (k Key) String() string {
	return base64.StdEncoding.EncodeToString(k[:])
}

func (k SecretKey) String() string   { return "(hidden)" }
func (k SecretKey) GoString() string { return "(hidden)" }

// IsZero reports whether the key is all zeros (unset).
func (k SecretKey) IsZero() bool {
	return k == SecretKey{}
}

// PublicKey derives the public key of a private key.
func (k SecretKey) PublicKey() (Key, error) {
	var pub Key
	b, err := curve25519.X25519(k[:], curve25519.Basepoint)
	if err != nil {
		return pub, fmt.Errorf("invalid private key: %w", err)
	}
	copy(pub[:], b)
	return pub, nil
}

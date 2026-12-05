/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package config

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Valid keys of each section, in documentation order.
var (
	hubKeys  = []string{"PrivateKey", "PrivateKeyFile", "ListenPort", "Prefix", "FwMark", "OverlayVRF"}
	peerKeys = []string{"PublicKey", "PresharedKey", "PresharedKeyFile", "Endpoint", "PersistentKeepalive",
		"DeadTimeout", "Interface", "Address", "MTU", "VRF"}

	// Keys that may appear on several lines; their values add up.
	listKeys = map[string]bool{"Address": true}

	// Explanations for keys people are likely to copy from a wg-quick file.
	perPeer     = "it belongs in each [Peer] section, since every peer has its own interface"
	unsupported = "this wg-quick option is not supported by InterGuard"
	hubHints    = map[string]string{
		"address": perPeer, "mtu": perPeer,
		"dns": unsupported, "table": unsupported, "saveconfig": unsupported,
		"preup": unsupported, "postup": unsupported, "predown": unsupported, "postdown": unsupported,
	}
	peerHints = map[string]string{}

	// Keys removed in a past version, by section and lower-case key: the
	// whole error message, with what to do instead.
	removedKeys = map[string]map[string]string{
		"Peer": {
			"allowedips": "AllowedIPs is no longer supported in [Peer] (removed in 0.2.0): peers with their own interface accept any source; " +
				`see docs/operations.md, "Anti-spoofing"`,
		},
	}
)

// build turns raw sections into a Config, adding every problem found to e.
// Relative key file paths are relative to dir.
func build(sections []section, dir string, e *Error) *Config {
	var hubs, peers []section
	for _, s := range sections {
		switch s.name {
		case "Hub":
			hubs = append(hubs, s)
		case "Peer":
			peers = append(peers, s)
		}
		// Unnamed sections were already reported by readSections.
	}

	cfg := &Config{}
	switch len(hubs) {
	case 0:
		e.add(0, "missing [Hub] section")
	default:
		for _, h := range hubs[1:] {
			e.add(h.line, "second [Hub] section (the first is at line %d): a file describes exactly one hub", hubs[0].line)
		}
		cfg.Hub = buildHub(hubs[0], dir, e)
	}

	if len(peers) == 0 {
		e.add(0, "no [Peer] section: a hub needs at least one peer")
	}
	for _, s := range peers {
		cfg.Peers = append(cfg.Peers, buildPeer(s, &cfg.Hub, dir, e))
	}

	checkUnique(cfg, e)
	return cfg
}

// collect groups a section's entries by canonical key name, reporting
// unknown keys, empty values and keys set twice.
func collect(s section, known []string, hints map[string]string, e *Error) map[string][]entry {
	canon := make(map[string]string, len(known))
	for _, k := range known {
		canon[strings.ToLower(k)] = k
	}
	out := make(map[string][]entry)
	for _, en := range s.entries {
		lower := strings.ToLower(en.key)
		name, ok := canon[lower]
		if !ok {
			if msg, ok := removedKeys[s.name][lower]; ok {
				e.add(en.line, "%s", msg)
			} else if hint, ok := hints[lower]; ok {
				e.add(en.line, "%s is not a [%s] key: %s", en.key, s.name, hint)
			} else {
				e.add(en.line, "unknown key %s in [%s] (valid keys: %s)", en.key, s.name, strings.Join(known, ", "))
			}
			continue
		}
		if en.value == "" {
			e.add(en.line, "%s has no value (remove the line to leave it unset)", name)
			continue
		}
		if prev := out[name]; len(prev) > 0 && !listKeys[name] {
			e.add(en.line, "%s is set twice in this [%s] section (first at line %d)", name, s.name, prev[0].line)
			continue
		}
		out[name] = append(out[name], en)
	}
	return out
}

func buildHub(s section, dir string, e *Error) Hub {
	var h Hub
	keys := collect(s, hubKeys, hubHints, e)

	if k, file, line, ok := secretKey(keys, "PrivateKey", dir, e); ok {
		if _, err := k.PublicKey(); err != nil {
			e.add(line, "PrivateKey: %v", err)
		} else {
			h.PrivateKey, h.PrivateKeyFile = k, file
		}
	} else if line == 0 {
		e.add(s.line, "[Hub] has no PrivateKey or PrivateKeyFile (generate a key with `igctl genkey`)")
	}

	if en, ok := one(keys, "ListenPort"); ok {
		port, err := strconv.ParseUint(en.value, 10, 16)
		if err != nil {
			e.add(en.line, "ListenPort %q: expected a port number from 0 to 65535", en.value)
		}
		h.ListenPort = uint16(port)
	}

	if en, ok := one(keys, "Prefix"); ok {
		if msg := badNameChars(en.value); msg != "" {
			e.add(en.line, "Prefix %q: %s", en.value, msg)
		} else if len(en.value) >= MaxInterfaceNameLen {
			e.add(en.line, "Prefix %q is %d characters long: it leaves no room for peer names (interface names are limited to %d characters)",
				en.value, len(en.value), MaxInterfaceNameLen)
		} else {
			h.Prefix = en.value
		}
	}

	if en, ok := one(keys, "FwMark"); ok {
		if strings.EqualFold(en.value, "off") {
			h.FwMark = 0
		} else if mark, err := strconv.ParseUint(en.value, 0, 32); err != nil {
			e.add(en.line, "FwMark %q: expected off, or a number such as 51820 or 0xca6c", en.value)
		} else {
			h.FwMark = uint32(mark)
		}
	}

	if en, ok := one(keys, "OverlayVRF"); ok {
		if strings.EqualFold(en.value, "off") {
			e.add(en.line, "OverlayVRF = %s: leave the key out for no overlay VRF (a VRF named %q is not allowed: VRF = off in [Peer] means no VRF)", en.value, en.value)
		} else if vrfNameOK(en, "OverlayVRF", e) {
			h.OverlayVRF, h.OverlayVRFLine = en.value, en.line
		}
	}
	return h
}

// secretKey reads the key named key, given either inline (key) or in a file
// (key + "File"). ok is false when the key is missing or invalid; line is
// then 0 if neither key is set, so the caller can report a missing key.
// file is the path the key was read from, empty for an inline key.
func secretKey(keys map[string][]entry, key, dir string, e *Error) (k SecretKey, file string, line int, ok bool) {
	inline, hasInline := one(keys, key)
	fromFile, hasFile := one(keys, key+"File")
	switch {
	case hasInline && hasFile:
		e.add(fromFile.line, "%sFile and %s (line %d) are both set: keep only one", key, key, inline.line)
		return k, "", fromFile.line, false
	case hasInline:
		k, err := ParseSecretKey(inline.value)
		if err != nil {
			e.add(inline.line, "%s: %v", key, err)
			return k, "", inline.line, false
		}
		return k, "", inline.line, true
	case hasFile:
		path := fromFile.value
		if !filepath.IsAbs(path) {
			path = filepath.Join(dir, path)
		}
		k, err := readKeyFile(path)
		if err != nil {
			e.add(fromFile.line, "%sFile %s: %v", key, path, err)
			return k, "", fromFile.line, false
		}
		return k, path, fromFile.line, true
	}
	return k, "", 0, false
}

// maxKeyFileSize bounds what readKeyFile reads: a key file holds one line.
const maxKeyFileSize = 1024

// readKeyFile reads a base64 key from a file written by `igctl genkey` or
// `igctl genpsk` (or wg): surrounding spaces and the trailing newline are ignored.
// Errors never contain the file's content.
func readKeyFile(path string) (SecretKey, error) {
	var k SecretKey
	f, err := os.Open(path) // #nosec G304 -- PrivateKeyFile or PresharedKeyFile of the config file
	if err != nil {
		return k, fmt.Errorf("cannot read it: %w", unwrapPath(err))
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxKeyFileSize+1))
	if err != nil {
		return k, fmt.Errorf("cannot read it: %w", unwrapPath(err))
	}
	if len(b) > maxKeyFileSize {
		return k, errors.New("too large for a key file: it should hold one base64 key, as written by `igctl genkey`")
	}
	text := strings.TrimSpace(string(b))
	if text == "" {
		return k, errors.New("the file is empty: it should hold one base64 key, as written by `igctl genkey`")
	}
	if k, err = ParseSecretKey(text); err != nil {
		return k, errors.New("the file does not hold a valid key: expected only 44 characters of base64 encoding 32 bytes, as written by `igctl genkey`")
	}
	return k, nil
}

// unwrapPath drops the operation and path of an *fs.PathError, which the
// messages already give.
func unwrapPath(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	return err
}

// vrfNameOK checks the name of a VRF, which is an interface name.
func vrfNameOK(en entry, key string, e *Error) bool {
	if msg := badNameChars(en.value); msg != "" {
		e.add(en.line, "%s %q: %s", key, en.value, msg)
		return false
	}
	if len(en.value) > MaxInterfaceNameLen {
		e.add(en.line, "%s %q is %d characters long, Linux allows at most %d", key, en.value, len(en.value), MaxInterfaceNameLen)
		return false
	}
	return true
}

func buildPeer(s section, hub *Hub, dir string, e *Error) Peer {
	prefix := hub.Prefix
	p := Peer{Line: s.line, MTU: DefaultMTU}
	keys := collect(s, peerKeys, peerHints, e)

	if en, ok := one(keys, "PublicKey"); ok {
		k, err := ParseKey(en.value)
		if err != nil {
			e.add(en.line, "PublicKey: %v", err)
		}
		p.PublicKey = k
	} else {
		e.add(s.line, "[Peer] has no PublicKey")
	}

	if k, file, _, ok := secretKey(keys, "PresharedKey", dir, e); ok {
		p.PresharedKey, p.PresharedKeyFile = k, file
	}

	if en, ok := one(keys, "Endpoint"); ok {
		if msg := badEndpoint(en.value); msg != "" {
			e.add(en.line, "Endpoint %q: %s", en.value, msg)
		} else {
			p.Endpoint = en.value
		}
	}

	if en, ok := one(keys, "PersistentKeepalive"); ok && !strings.EqualFold(en.value, "off") {
		secs, err := strconv.ParseUint(en.value, 10, 16)
		if err != nil {
			e.add(en.line, "PersistentKeepalive %q: expected off, or a number of seconds from 0 to 65535", en.value)
		}
		p.PersistentKeepalive = uint16(secs)
	}
	buildDeadTimeout(&p, keys, e)

	if en, ok := one(keys, "Interface"); ok {
		p.Interface = en.value
		p.Name = prefix + en.value
		if msg := badNameChars(en.value); msg != "" {
			e.add(en.line, "Interface %q: %s", en.value, msg)
		} else if len(p.Name) > MaxInterfaceNameLen {
			e.add(en.line, "interface name %q is %d characters long, Linux allows at most %d (Prefix %q + Interface %q)",
				p.Name, len(p.Name), MaxInterfaceNameLen, prefix, en.value)
		} else if p.Name == "." || p.Name == ".." {
			e.add(en.line, "interface name %q is reserved by Linux", p.Name)
		}
	} else {
		e.add(s.line, "[Peer] has no Interface: set the name of its network interface (for example Interface = paris)")
	}

	p.Addresses = parseAddresses(keys["Address"], "Address", e)

	if en, ok := one(keys, "MTU"); ok {
		mtu, err := strconv.Atoi(en.value)
		switch {
		case err != nil || mtu < MinMTU || mtu > MaxMTU:
			e.add(en.line, "MTU %q: expected a number from %d to %d", en.value, MinMTU, MaxMTU)
		case mtu < MinIPv6MTU && hasIPv6(p.Addresses):
			e.add(en.line, "MTU %d is below %d, so Linux would disable IPv6 on this interface, but it has IPv6 addresses", mtu, MinIPv6MTU)
		default:
			p.MTU = mtu
		}
	}

	if en, ok := one(keys, "VRF"); ok {
		p.VRFLine = en.line
		if strings.EqualFold(en.value, "off") {
			p.VRF = "" // no VRF, whatever OverlayVRF says
		} else if vrfNameOK(en, "VRF", e) {
			p.VRF = en.value
		}
	} else {
		p.VRF, p.VRFInherited = hub.OverlayVRF, true
	}
	return p
}

// buildDeadTimeout sets the peer's DeadTimeout, and warns when liveness
// detection cannot work well.
func buildDeadTimeout(p *Peer, keys map[string][]entry, e *Error) {
	pk := p.PersistentKeepalive
	p.DeadTimeout = DefaultDeadTimeout(pk)
	en, set := one(keys, "DeadTimeout")
	if set {
		if strings.EqualFold(en.value, "off") {
			p.DeadTimeout = 0
		} else if secs, err := strconv.ParseUint(en.value, 10, 16); err != nil || secs == 0 {
			e.add(en.line, "DeadTimeout %q: expected off, or a number of seconds from 1 to 65535", en.value)
		} else if pk > 0 && secs <= uint64(pk) {
			e.add(en.line, "DeadTimeout %d must be longer than PersistentKeepalive %d, or the interface goes down between two keepalives (default: %v)",
				secs, pk, DefaultDeadTimeout(pk))
		} else {
			p.DeadTimeout = time.Duration(secs) * time.Second
		}
	}

	switch {
	case pk > 0:
	case set && p.DeadTimeout > 0:
		e.warn(en.line, "DeadTimeout without PersistentKeepalive: the remote peer must send keepalives more often than every %v, or the interface goes down whenever the tunnel is idle",
			p.DeadTimeout)
	default:
		e.warn(p.Line, "PersistentKeepalive is not set: a dead peer is only noticed when its session expires, up to 3 minutes later. Set PersistentKeepalive here and on the remote peer for fast detection")
	}
}

// checkUnique reports public keys and interface names used twice, and peers
// using the hub's own public key.
func checkUnique(cfg *Config, e *Error) {
	var hubPub Key
	hasHubPub := false
	if !cfg.Hub.PrivateKey.IsZero() {
		hubPub, _ = cfg.Hub.PrivateKey.PublicKey()
		hasHubPub = true
	}

	keyLine := make(map[Key]int)
	nameLine := make(map[string]int)
	for _, p := range cfg.Peers {
		if p.PublicKey != (Key{}) {
			if hasHubPub && p.PublicKey == hubPub {
				e.add(p.Line, "[Peer] has the hub's own public key")
			} else if first, dup := keyLine[p.PublicKey]; dup {
				e.add(p.Line, "PublicKey %s is already used by the [Peer] at line %d: each peer of a hub needs its own key", p.PublicKey, first)
			} else {
				keyLine[p.PublicKey] = p.Line
			}
		}
		if p.Interface != "" {
			if first, dup := nameLine[p.Name]; dup {
				e.add(p.Line, "interface name %q is already used by the [Peer] at line %d", p.Name, first)
			} else {
				nameLine[p.Name] = p.Line
			}
		}
	}
}

// one returns the single entry for a non-list key.
func one(keys map[string][]entry, name string) (entry, bool) {
	if v := keys[name]; len(v) > 0 {
		return v[0], true
	}
	return entry{}, false
}

// parseAddresses parses comma separated interface addresses from all lines of
// a list key. Addresses keep their host bits (169.254.10.1/30).
func parseAddresses(entries []entry, key string, e *Error) []netip.Prefix {
	var out []netip.Prefix
	seen := make(map[netip.Addr]bool)
	for _, en := range entries {
		for _, item := range strings.Split(en.value, ",") {
			item = strings.TrimSpace(item)
			if item == "" {
				e.add(en.line, "%s: empty item in list %q", key, en.value)
				continue
			}
			pfx, err := netip.ParsePrefix(item)
			if err != nil {
				e.add(en.line, "%s %q: expected an address with prefix length, such as 169.254.10.1/30 or fe80::1/64", key, item)
				continue
			}
			a := pfx.Addr()
			if a.IsUnspecified() || a.IsMulticast() {
				e.add(en.line, "%s %q: not usable as an interface address", key, item)
				continue
			}
			if seen[a] {
				e.add(en.line, "%s %s is listed twice", key, a)
				continue
			}
			seen[a] = true
			out = append(out, pfx)
		}
	}
	return out
}

func hasIPv6(prefixes []netip.Prefix) bool {
	for _, p := range prefixes {
		if p.Addr().Is6() {
			return true
		}
	}
	return false
}

// NameProblem says why s cannot be part of a Linux interface name, or
// returns "" if it can. Length is not checked.
func NameProblem(s string) string { return badNameChars(s) }

// badNameChars checks a string against the characters the Linux kernel
// refuses in interface names (see dev_valid_name). It returns "" if valid.
func badNameChars(s string) string {
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '/' || c == ':':
			return fmt.Sprintf("the character %q is not allowed in interface names", c)
		case c == ' ' || (c >= '\t' && c <= '\r'):
			return "spaces are not allowed in interface names"
		case c < 0x20 || c == 0x7f:
			return "control characters are not allowed in interface names"
		}
	}
	return ""
}

// badEndpoint checks a "host:port" endpoint without resolving it.
// It returns "" if valid.
func badEndpoint(s string) string {
	host, port, err := net.SplitHostPort(s)
	if err != nil {
		return "expected host:port, such as 203.0.113.10:51820 or [2001:db8::1]:51820"
	}
	if host == "" {
		return "missing host"
	}
	if strings.ContainsAny(host, " \t") {
		return "spaces are not allowed in the host name"
	}
	if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
		return fmt.Sprintf("port %q: expected a number from 1 to 65535", port)
	}
	return ""
}

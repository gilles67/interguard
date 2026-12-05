/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package config

// Setting is one [Peer] key and its value given outside a config file, such
// as by igctl.
type Setting struct {
	Key   string // a [Peer] key: PublicKey, Endpoint, Address...
	Value string
}

// ParsePeer validates one peer given as settings, with the rules of a [Peer]
// section. hub gives the Prefix and OverlayVRF of the hub the peer goes to.
// Relative key file paths are relative to dir. On failure the error is an
// *Error whose File is name (for example "hub wan1, peer paris"). A key may
// be given once, except Address.
func ParsePeer(settings []Setting, hub Hub, name, dir string) (*Peer, []Problem, error) {
	s := section{name: "Peer"}
	for _, kv := range settings {
		s.entries = append(s.entries, entry{key: kv.Key, value: kv.Value})
	}
	e := &Error{File: name}
	p := buildPeer(s, &hub, dir, e)
	if len(e.Problems) > 0 {
		return nil, nil, e
	}
	return &p, e.warnings, nil
}

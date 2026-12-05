/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package config

import (
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParsePeer(t *testing.T) {
	hub := Hub{Prefix: "w1-", OverlayVRF: "vrf-core"}
	dir := t.TempDir()
	psk := "bQqnYKmR7kavybfs3lXxtNSENtnfQGAVJEE3WZ/GyYw="
	if err := os.WriteFile(filepath.Join(dir, "nice.psk"), []byte(psk+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p, warnings, err := ParsePeer([]Setting{
		{"PublicKey", "0hiBD+5/ZbfNdP6uoYHIGd6kS6YYbG9zaWDUlv/zTlA="},
		{"Interface", "nice"},
		{"Endpoint", "198.51.100.30:51820"},
		{"PersistentKeepalive", "10"},
		{"Address", "10.255.1.4/31"},
		{"Address", "fe80::4/64"},
		{"PresharedKeyFile", "nice.psk"},
	}, hub, "hub wan1, peer nice", dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(warnings) != 0 {
		t.Errorf("warnings: %v", warnings)
	}
	want, _ := ParseSecretKey(psk)
	if p.Name != "w1-nice" || p.VRF != "vrf-core" || !p.VRFInherited || p.MTU != DefaultMTU ||
		p.DeadTimeout != 35*time.Second || p.PresharedKey != want ||
		len(p.Addresses) != 2 || p.Addresses[1] != netip.MustParsePrefix("fe80::4/64") {
		t.Errorf("got %+v", p)
	}

	// The same rules and messages as in a file; every problem at once.
	_, _, err = ParsePeer([]Setting{
		{"PublicKey", "0hiBD+5/ZbfNdP6uoYHIGd6kS6YYbG9zaWDUlv/zTlA="},
		{"Interface", "a-name-much-too-long"},
		{"MTU", "20"},
		{"VRF", "off"},
	}, hub, "hub wan1, peer x", dir)
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	for _, s := range []string{
		`hub wan1, peer x: interface name "w1-a-name-much-too-long" is 23 characters long`,
		`hub wan1, peer x: MTU "20": expected a number from 68 to 65535`,
	} {
		if !strings.Contains(msg, s) {
			t.Errorf("error %q lacks %q", msg, s)
		}
	}

	// Warnings come back without failing; VRF = off is no VRF.
	p, warnings, err = ParsePeer([]Setting{
		{"PublicKey", "0hiBD+5/ZbfNdP6uoYHIGd6kS6YYbG9zaWDUlv/zTlA="},
		{"Interface", "nice"},
		{"VRF", "off"},
	}, hub, "x", dir)
	if err != nil || len(warnings) != 1 || !strings.Contains(warnings[0].Msg, "PersistentKeepalive is not set") ||
		p.VRF != "" || p.VRFInherited {
		t.Errorf("got %+v, %v, %v", p, warnings, err)
	}
}

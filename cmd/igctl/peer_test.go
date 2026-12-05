//go:build !windows

/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package main

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	newKey   = "hSDwCYkwp1R0i33ctD73Wg2/Og0mOBr066SpjqqbTmo="
	newHex   = "8520f0098930a754748b7ddcb43ef75a0dbf3a0d26381af4eba4a98eaa9b4e6a"
	lyonKey  = "vpLXa2CL958R9k+OOEylQxrDAE0mEfTdeDFsfHxWAyU="
	lyonHex  = "be92d76b608bf79f11f64f8e384ca5431ac3004d2611f4dd78316c7c7c560325"
	parisHex = "abf7c726d943438e3a54c20e5d6d64ba558a909dd0e2e947d3932174bd4182fb"
	psk      = "bQqnYKmR7kavybfs3lXxtNSENtnfQGAVJEE3WZ/GyYw="
	pskHex   = "6d0aa760a991ee46afc9b7ecde55f1b4d48436d9df406015244137599fc6c98c"
)

// plan parses an `igctl peer` command line and plans it against testHub.
func plan(t *testing.T, dir string, args ...string) (*peerPlan, error) {
	t.Helper()
	sub := args[0]
	var known []option
	for _, o := range peerOptions {
		known = append(known, o.option)
	}
	opts, pos, err := parseOptions(args[1:], known)
	if err == nil {
		err = checkPeerArgs(sub, opts, pos)
	}
	if err != nil {
		t.Fatalf("%v: %v", args, err)
	}
	return planPeer(sub, testHub(t), opts, dir)
}

func TestPeerUAPI(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "nice.psk"), []byte(psk+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	defer func(f func(string, string) (*net.UDPAddr, error)) { resolveUDP = f }(resolveUDP)
	resolveUDP = func(network, address string) (*net.UDPAddr, error) {
		if address == "vpn.nice.example:51820" {
			return net.ResolveUDPAddr(network, "[::ffff:198.51.100.30]:51820")
		}
		return nil, errors.New("no such host")
	}

	for _, tc := range []struct {
		args       []string
		uapi, done string
		note       string
	}{
		{
			args: []string{"add", "wan1", "--public-key", newKey, "--interface", "nice", "--endpoint", "198.51.100.30:51820",
				"--keepalive", "10", "--address", "10.255.1.4/31", "--address=fe80::4/64", "--preshared-key-file", "nice.psk"},
			// As at start (hub.PeerUAPI): no vrf line, so the interface
			// inherits the hub's OverlayVRF; interface_name last.
			uapi: "public_key=" + newHex + "\npreshared_key=" + pskHex + "\nendpoint=198.51.100.30:51820\n" +
				"persistent_keepalive_interval=10\ndead_timeout=35\nmtu=1420\naddress=10.255.1.4/31\naddress=fe80::4/64\ninterface_name=nice\n",
			done: "hub wan1: peer " + newKey + " added, interface w1-nice",
		},
		{
			args: []string{"add", "wan1", "--public-key", newKey, "--interface", "nice", "--endpoint", "vpn.nice.example:51820",
				"--vrf", "off", "--keepalive", "off", "--dead-timeout", "40", "--mtu", "1380"},
			uapi: "public_key=" + newHex + "\nendpoint=198.51.100.30:51820\n" +
				"persistent_keepalive_interval=0\ndead_timeout=40\nmtu=1380\nvrf=off\ninterface_name=nice\n",
			note: "endpoint vpn.nice.example:51820 resolved to 198.51.100.30:51820 by igctl",
		},
		{
			// By short or full interface name; only what changes is sent.
			args: []string{"set", "wan1", "--interface", "lyon", "--mtu", "1380"},
			uapi: "public_key=" + lyonHex + "\nupdate_only=true\nmtu=1380\n",
			done: "hub wan1: peer w1-lyon changed: MTU",
		},
		{
			args: []string{"set", "wan1", "--interface", "w1-lyon", "--address", "10.255.9.1/31", "--vrf", "vrf-core", "--endpoint", "[2001:db8::1]:51820"},
			uapi: "public_key=" + lyonHex + "\nupdate_only=true\nendpoint=[2001:db8::1]:51820\naddress=10.255.9.1/31\nvrf=vrf-core\n",
			done: "hub wan1: peer w1-lyon changed: Endpoint, Address, VRF",
		},
		{
			args: []string{"set", "wan1", "--public-key", lyonKey, "--replace-addresses", "--address", "10.255.9.1/31"},
			uapi: "public_key=" + lyonHex + "\nupdate_only=true\nreplace_addresses=true\naddress=10.255.9.1/31\n",
		},
		{
			args: []string{"set", "wan1", "--interface", "lyon", "--replace-addresses"},
			uapi: "public_key=" + lyonHex + "\nupdate_only=true\nreplace_addresses=true\n",
		},
		{
			// A new keepalive alone resets the dead timeout to its default.
			args: []string{"set", "wan1", "--interface", "paris", "--keepalive", "5", "--preshared-key-file", "nice.psk"},
			uapi: "public_key=" + parisHex + "\nupdate_only=true\npreshared_key=" + pskHex + "\npersistent_keepalive_interval=5\ndead_timeout=20\n",
			done: "hub wan1: peer w1-paris changed: PresharedKey, PersistentKeepalive, DeadTimeout",
		},
		{
			args: []string{"set", "wan1", "--interface", "paris", "--dead-timeout", "off", "--vrf", "off"},
			uapi: "public_key=" + parisHex + "\nupdate_only=true\ndead_timeout=0\nvrf=off\n",
		},
		{
			// Up again after ip link set down: the same name, last.
			args: []string{"set", "wan1", "--interface", "lyon", "--mtu", "1380", "--up"},
			uapi: "public_key=" + lyonHex + "\nupdate_only=true\nmtu=1380\ninterface_name=lyon\n",
			done: "hub wan1: peer w1-lyon changed: MTU, brought up",
		},
		{
			args: []string{"remove", "wan1", "--interface", "paris"},
			uapi: "public_key=" + parisHex + "\nremove=true\n",
			done: "hub wan1: peer w1-paris removed, interface w1-paris deleted",
		},
		{
			args: []string{"remove", "wan1", "--public-key", lyonKey},
			uapi: "public_key=" + lyonHex + "\nremove=true\n",
		},
	} {
		p, err := plan(t, dir, tc.args...)
		if err != nil {
			t.Errorf("%v: %v", tc.args, err)
			continue
		}
		if p.uapi != tc.uapi {
			t.Errorf("%v: UAPI\n%s\nwant\n%s", tc.args, p.uapi, tc.uapi)
		}
		if tc.done != "" && p.done != tc.done {
			t.Errorf("%v: done %q, want %q", tc.args, p.done, tc.done)
		}
		if tc.note != "" && (len(p.notes) != 1 || !strings.HasPrefix(p.notes[0], tc.note)) {
			t.Errorf("%v: notes %q, want %q", tc.args, p.notes, tc.note)
		}
	}
}

// TestPeerErrors: values are checked with the config file's rules, against
// the hub's state; errors name the hub and the peer.
func TestPeerErrors(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct {
		args []string
		err  string
	}{
		{[]string{"add", "wan1", "--public-key", "nope", "--interface", "nice"},
			"hub wan1, peer w1-nice: PublicKey: not a valid key"},
		{[]string{"add", "wan1", "--public-key", newKey, "--interface", "nice", "--mtu", "20", "--address", "10.0.0.1"},
			"hub wan1, peer w1-nice: Address \"10.0.0.1\": expected an address with prefix length"},
		{[]string{"add", "wan1", "--public-key", newKey, "--interface", "nice", "--mtu", "20"},
			"hub wan1, peer w1-nice: MTU \"20\": expected a number from 68 to 65535"},
		{[]string{"add", "wan1", "--public-key", newKey, "--interface", "a-long-interface"},
			"hub wan1, peer w1-a-long-interface: interface name \"w1-a-long-interface\" is 19 characters long"},
		{[]string{"add", "wan1", "--public-key", lyonKey, "--interface", "nice"},
			"hub wan1, peer w1-nice: hub wan1 already has peer " + lyonKey + " (interface w1-lyon)"},
		{[]string{"add", "wan1", "--public-key", newKey, "--interface", "lyon"},
			"hub wan1, peer w1-lyon: interface w1-lyon is already used by peer " + lyonKey},
		{[]string{"add", "wan1", "--public-key", "nBqa9pQZoo82OOXB8+0ZayeIEdcrgbJ1StyINQrVNT8=", "--interface", "nice"},
			"hub wan1, peer w1-nice: the public key is the hub's own"},
		{[]string{"add", "wan1", "--public-key", newKey, "--interface", "nice", "--preshared-key-file", "missing.psk"},
			"hub wan1, peer w1-nice: PresharedKeyFile " + filepath.Join(dir, "missing.psk") + ": cannot read it"},
		{[]string{"add", "wan1", "--public-key", newKey, "--interface", "nice", "--endpoint", "nowhere.example:51820"},
			"hub wan1, peer w1-nice: endpoint nowhere.example:51820 does not resolve"},
		{[]string{"set", "wan1", "--interface", "nice", "--mtu", "1380"}, "hub wan1 has no peer with interface w1-nice"},
		{[]string{"set", "wan1", "--public-key", newKey, "--mtu", "1380"}, "hub wan1 has no peer " + newKey},
		{[]string{"set", "wan1", "--interface", "lyon", "--address", "fe80::1/64"},
			"hub wan1, peer w1-lyon: Address fe80::1 is listed twice"},
		{[]string{"set", "wan1", "--interface", "lyon", "--dead-timeout", "20"},
			"hub wan1, peer w1-lyon: DeadTimeout 20 must be longer than PersistentKeepalive 25"},
		{[]string{"set", "wan1", "--interface", "lyon", "--mtu", "1200"},
			"hub wan1, peer w1-lyon: MTU 1200 is below 1280"},
	} {
		if tc.args[0] == "add" && strings.Contains(strings.Join(tc.args, " "), "nowhere") {
			defer func(f func(string, string) (*net.UDPAddr, error)) { resolveUDP = f }(resolveUDP)
			resolveUDP = func(string, string) (*net.UDPAddr, error) { return nil, errors.New("no such host") }
		}
		_, err := plan(t, dir, tc.args...)
		if err == nil || !strings.Contains(err.Error(), tc.err) {
			t.Errorf("%v: error %v, want %q", tc.args, err, tc.err)
		}
	}
}

func TestPeerUsage(t *testing.T) {
	for _, args := range [][]string{
		{"peer"},
		{"peer", "list"},
		{"peer", "add"},
		{"peer", "add", "wan1", "--interface", "nice"},
		{"peer", "add", "wan1", "--public-key", newKey, "--interface", "nice", "--replace-addresses"},
		{"peer", "add", "wan1", "wan2", "--public-key", newKey, "--interface", "nice"},
		{"peer", "add", "wan1", "--public-key", newKey, "--interface", "nice", "--mtu", "1300", "--mtu", "1400"},
		{"peer", "add", "wan1", "--public-key", newKey, "--interface"},
		{"peer", "add", "a/b", "--public-key", newKey, "--interface", "nice"},
		{"peer", "set", "wan1", "--interface", "nice"},
		{"peer", "set", "wan1", "--mtu", "1300"},
		{"peer", "set", "wan1", "--interface", "nice", "--public-key", newKey, "--mtu", "1300"},
		{"peer", "remove", "wan1", "--interface", "nice", "--mtu", "1300"},
		{"peer", "remove", "wan1", "--interface", "nice", "-f"},
		{"peer", "add", "wan1", "--public-key", newKey, "--interface", "nice", "--up"},
		{"peer", "remove", "wan1", "--interface", "nice", "--up"},
	} {
		if code, _, stderr := igctl("", args...); code != 2 || !strings.Contains(stderr, "Usage: igctl peer") {
			t.Errorf("%v: exit %d, stderr %q", args, code, stderr)
		}
	}
	// A hub that is not running: exit 1, the socket named.
	code, _, stderr := igctl("", "peer", "remove", "ig-no-such-hub", "--interface", "nice")
	if code != 1 || !strings.Contains(stderr, "hub ig-no-such-hub is not running (no socket ") {
		t.Errorf("not running: %d %q", code, stderr)
	}
}

func TestCommands(t *testing.T) {
	for _, tc := range []struct {
		args   []string
		code   int
		stdout string
	}{
		{[]string{"help"}, 0, "Usage: igctl COMMAND"},
		{[]string{"--help"}, 0, "Usage: igctl COMMAND"},
		{[]string{"help", "peer"}, 0, "Usage: igctl peer add|set|remove HUB"},
		{[]string{"peer", "--help"}, 0, "--replace-addresses"},
		{[]string{"peer", "add", "--help"}, 0, "--replace-addresses"},
		{[]string{"show", "-h"}, 0, "--json"},
		{[]string{"genkey", "--help"}, 0, "umask 077"},
		{[]string{"version"}, 0, "igctl v"},
		{[]string{"reload", "--help"}, 0, "interguard reload HUB"},
		{nil, 2, ""},
		{[]string{"nope"}, 2, ""},
		{[]string{"help", "nope"}, 2, ""},
		{[]string{"reload"}, 2, ""},
		{[]string{"reload", "wan1", "wan2"}, 2, ""},
		{[]string{"genkey", "x"}, 2, ""},
	} {
		code, out, _ := igctl("", tc.args...)
		if code != tc.code || !strings.Contains(out, tc.stdout) {
			t.Errorf("%v: exit %d, stdout %q", tc.args, code, out)
		}
	}
	t.Setenv("INTERGUARD_RUN_DIR", t.TempDir())
	if code, _, stderr := igctl("", "reload", "wan1"); code != 1 || !strings.Contains(stderr, "hub wan1 is not running") {
		t.Errorf("reload: %d %q", code, stderr)
	}
}

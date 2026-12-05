/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package config

import (
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"testing"
	"time"
)

// Test keys. hubPub is `echo $hubPriv | wg pubkey`.
const (
	hubPriv = "rjjnSCfLT/Gz6k1y+hfF1uPCh4PP66c/wcEmsYl8/P8="
	hubPub  = "nBqa9pQZoo82OOXB8+0ZayeIEdcrgbJ1StyINQrVNT8="
	peer1   = "q/fHJtlDQ446VMIOXW1kulWKkJ3Q4ulH05MhdL1Bgvs="
	peer2   = "vpLXa2CL958R9k+OOEylQxrDAE0mEfTdeDFsfHxWAyU="
	psk     = "bQqnYKmR7kavybfs3lXxtNSENtnfQGAVJEE3WZ/GyYw="
)

// hub is a valid [Hub] section; it uses lines 1 to 4.
const hub = `[Hub]
PrivateKey = ` + hubPriv + `
ListenPort = 51820
Prefix = w1-
`

func parse(t *testing.T, s string) (*Config, error) {
	t.Helper()
	return Parse(strings.NewReader(s), "test.conf")
}

func mustParse(t *testing.T, s string) *Config {
	t.Helper()
	cfg, err := parse(t, s)
	if err != nil {
		t.Fatalf("unexpected error:\n%v", err)
	}
	return cfg
}

func TestExampleFile(t *testing.T) {
	cfg, err := Load("../examples/wan1.conf")
	if err != nil {
		t.Fatalf("examples/wan1.conf should be valid:\n%v", err)
	}
	if len(cfg.Peers) != 2 || cfg.Peers[0].Name != "w1-paris" || cfg.Peers[1].Name != "w1-lyon" {
		t.Errorf("unexpected peers: %+v", cfg.Peers)
	}
}

func TestMinimal(t *testing.T) {
	cfg := mustParse(t, `
[Hub]
PrivateKey = `+hubPriv+`

[Peer]
PublicKey = `+peer1+`
Interface = paris
`)
	h := cfg.Hub
	if h.ListenPort != 0 || h.Prefix != "" || h.FwMark != 0 {
		t.Errorf("unexpected hub defaults: %+v", h)
	}
	pub, err := h.PrivateKey.PublicKey()
	if err != nil || pub.String() != hubPub {
		t.Errorf("hub public key = %v, %v; want %s", pub, err, hubPub)
	}
	p := cfg.Peers[0]
	if p.Name != "paris" || p.MTU != DefaultMTU || p.VRF != "" || p.Endpoint != "" ||
		len(p.Addresses) != 0 || !p.PresharedKey.IsZero() || p.Line != 5 {
		t.Errorf("unexpected peer defaults: %+v", p)
	}
}

func TestFull(t *testing.T) {
	cfg := mustParse(t, `
# Sections and keys are case-insensitive, comments may end a line.
[hub]
privatekey = `+hubPriv+`   # secret
LISTENPORT = 51820
Prefix = w1-
FwMark = 0xca6c

[Peer]
PublicKey = `+peer1+`
PresharedKey = `+psk+`
Endpoint = [2001:db8::1]:51821
PersistentKeepalive = 25
Interface = paris          # creates w1-paris
Address = 169.254.10.1/30
Address = fe80::1/64       # Address may be repeated
MTU = 1380
VRF = vrf-core

[Peer]
PublicKey = `+peer2+`
Endpoint = vpn.example.com:51820
PersistentKeepalive = off
Interface = abcdefghijkl   # 3 + 12 = 15 characters, the maximum
`)
	if cfg.Hub.ListenPort != 51820 || cfg.Hub.Prefix != "w1-" || cfg.Hub.FwMark != 0xca6c {
		t.Errorf("unexpected hub: %+v", cfg.Hub)
	}
	p := cfg.Peers[0]
	want := []netip.Prefix{netip.MustParsePrefix("169.254.10.1/30"), netip.MustParsePrefix("fe80::1/64")}
	if fmt.Sprint(p.Addresses) != fmt.Sprint(want) {
		t.Errorf("Addresses = %v, want %v", p.Addresses, want)
	}
	if p.PublicKey.String() != peer1 || p.PresharedKey.IsZero() || p.Endpoint != "[2001:db8::1]:51821" ||
		p.PersistentKeepalive != 25 || p.Name != "w1-paris" || p.MTU != 1380 || p.VRF != "vrf-core" {
		t.Errorf("unexpected peer: %+v", p)
	}
	if p := cfg.Peers[1]; p.Name != "w1-abcdefghijkl" || p.PersistentKeepalive != 0 || p.Endpoint != "vpn.example.com:51820" {
		t.Errorf("unexpected peer: %+v", p)
	}
}

func TestSecretsNotPrinted(t *testing.T) {
	cfg := mustParse(t, hub+`
[Peer]
PublicKey = `+peer1+`
PresharedKey = `+psk+`
Interface = paris
`)
	for _, format := range []string{"%v", "%+v", "%#v", "%s"} {
		out := fmt.Sprintf(format, cfg)
		if strings.Contains(out, hubPriv) || strings.Contains(out, psk) {
			t.Errorf("Sprintf(%q) leaks a secret key: %s", format, out)
		}
	}
}

func TestInvalid(t *testing.T) {
	// A valid peer, to append when a test needs one.
	const peer = "[Peer]\nPublicKey = " + peer1 + "\nInterface = paris\n"

	tests := []struct {
		name string
		conf string
		want []string // expected problems, as "line: message part"; line 0 = none
	}{
		// Sections.
		{"empty file", "", []string{"0: missing [Hub] section", "0: no [Peer] section"}},
		{"no peer", hub, []string{"0: no [Peer] section"}},
		{"no hub", peer, []string{"0: missing [Hub] section"}},
		{"two hubs", hub + hub + peer, []string{"5: second [Hub] section (the first is at line 1)"}},
		{"wg-quick section", "[Interface]\nPrivateKey = " + hubPriv + "\n" + peer,
			[]string{"1: InterGuard uses [Hub] instead of [Interface]", "0: missing [Hub] section"}},
		{"unknown section", hub + "[Pear]\n" + peer, []string{"5: unknown section [Pear]"}},
		{"bad header", hub + "[Peer\n", []string{"5: malformed section header", "0: no [Peer] section"}},
		{"key outside section", "ListenPort = 1\n" + hub + peer, []string{"1: ListenPort is outside any section"}},
		{"not key value", hub + peer + "Interface\n", []string{`8: expected "Key = Value"`}},

		// Keys.
		{"unknown key", hub + peer + "Foo = bar\n", []string{"8: unknown key Foo in [Peer]"}},
		{"wg-quick key in hub", hub + "Address = 10.0.0.1/24\n" + peer,
			[]string{"5: Address is not a [Hub] key: it belongs in each [Peer] section"}},
		{"AllowedIPs removed", hub + peer + "AllowedIPs = 10.0.0.0/8\nallowedips = ::/0\n", []string{
			`8: AllowedIPs is no longer supported in [Peer] (removed in 0.2.0): peers with their own interface accept any source; see docs/operations.md, "Anti-spoofing"`,
			`9: AllowedIPs is no longer supported in [Peer]`}},
		{"AllowedIPs in hub", hub + "AllowedIPs = 10.0.0.0/8\n" + peer, []string{"5: unknown key AllowedIPs in [Hub]"}},
		{"duplicate key", hub + peer + "Interface = lyon\n", []string{"8: Interface is set twice in this [Peer] section (first at line 7)"}},
		{"empty value", hub + peer + "VRF =\n", []string{"8: VRF has no value"}},
		{"missing private key", "[Hub]\n" + peer, []string{"1: [Hub] has no PrivateKey"}},
		{"missing public key", hub + "[Peer]\nInterface = paris\n", []string{"5: [Peer] has no PublicKey"}},
		{"missing interface", hub + "[Peer]\nPublicKey = " + peer1 + "\n", []string{"5: [Peer] has no Interface"}},

		// Keys in base64.
		{"bad private key", "[Hub]\nPrivateKey = abc\n" + peer, []string{"2: PrivateKey: not a valid key"}},
		{"short public key", hub + "[Peer]\nPublicKey = AAAA\nInterface = paris\n", []string{"6: PublicKey: not a valid key"}},
		{"bad preshared key", hub + peer + "PresharedKey = not base64!\n", []string{"8: PresharedKey: not a valid key"}},
		{"duplicate public key", hub + peer + "[Peer]\nPublicKey = " + peer1 + "\nInterface = lyon\n",
			[]string{"8: PublicKey " + peer1 + " is already used by the [Peer] at line 5"}},
		{"hub's own key", hub + "[Peer]\nPublicKey = " + hubPub + "\nInterface = paris\n", []string{"5: [Peer] has the hub's own public key"}},

		// Names.
		{"name too long", hub + "[Peer]\nPublicKey = " + peer1 + "\nInterface = abcdefghijklm\n",
			[]string{`7: interface name "w1-abcdefghijklm" is 16 characters long, Linux allows at most 15`}},
		{"prefix too long", "[Hub]\nPrivateKey = " + hubPriv + "\nPrefix = abcdefghijklmno\n" + peer,
			[]string{"3: Prefix \"abcdefghijklmno\" is 15 characters long: it leaves no room"}},
		{"slash in name", hub + "[Peer]\nPublicKey = " + peer1 + "\nInterface = a/b\n", []string{"7: Interface \"a/b\": the character '/' is not allowed"}},
		{"colon in prefix", "[Hub]\nPrivateKey = " + hubPriv + "\nPrefix = w1:\n" + peer, []string{"3: Prefix \"w1:\": the character ':' is not allowed"}},
		{"space in name", hub + "[Peer]\nPublicKey = " + peer1 + "\nInterface = my link\n", []string{"7: Interface \"my link\": spaces are not allowed"}},
		{"reserved name", "[Hub]\nPrivateKey = " + hubPriv + "\n[Peer]\nPublicKey = " + peer1 + "\nInterface = ..\n",
			[]string{`5: interface name ".." is reserved by Linux`}},
		{"duplicate name", hub + peer + "[Peer]\nPublicKey = " + peer2 + "\nInterface = paris\n",
			[]string{`8: interface name "w1-paris" is already used by the [Peer] at line 5`}},
		{"bad VRF", hub + peer + "VRF = vrf/core\n", []string{"8: VRF \"vrf/core\": the character '/' is not allowed"}},

		// Addresses, MTU and numbers.
		{"address without length", hub + peer + "Address = 169.254.10.1\n", []string{"8: Address \"169.254.10.1\": expected an address with prefix length"}},
		{"bad address in list", hub + peer + "Address = 169.254.10.1/30, fe80::1/129\n", []string{"8: Address \"fe80::1/129\""}},
		{"empty list item", hub + peer + "Address = 169.254.10.1/30,\n", []string{"8: Address: empty item in list"}},
		{"duplicate address", hub + peer + "Address = 169.254.10.1/30\nAddress = 169.254.10.1/24\n", []string{"9: Address 169.254.10.1 is listed twice"}},
		{"unspecified address", hub + peer + "Address = 0.0.0.0/0\n", []string{"8: Address \"0.0.0.0/0\": not usable"}},
		{"MTU not a number", hub + peer + "MTU = big\n", []string{"8: MTU \"big\": expected a number from 68 to 65535"}},
		{"MTU too small", hub + peer + "MTU = 67\n", []string{"8: MTU \"67\""}},
		{"MTU too large", hub + peer + "MTU = 65536\n", []string{"8: MTU \"65536\""}},
		{"MTU too small for IPv6", hub + peer + "Address = fe80::1/64\nMTU = 1200\n", []string{"9: MTU 1200 is below 1280"}},
		{"bad port", "[Hub]\nPrivateKey = " + hubPriv + "\nListenPort = 70000\n" + peer, []string{"3: ListenPort \"70000\""}},
		{"bad fwmark", "[Hub]\nPrivateKey = " + hubPriv + "\nFwMark = on\n" + peer, []string{"3: FwMark \"on\""}},
		{"bad keepalive", hub + peer + "PersistentKeepalive = -1\n", []string{"8: PersistentKeepalive \"-1\""}},
		{"endpoint without port", hub + peer + "Endpoint = 203.0.113.10\n", []string{"8: Endpoint \"203.0.113.10\": expected host:port"}},
		{"endpoint port 0", hub + peer + "Endpoint = 203.0.113.10:0\n", []string{"8: Endpoint \"203.0.113.10:0\": port \"0\""}},
		{"endpoint IPv6 unbracketed", hub + peer + "Endpoint = 2001:db8::1:51820\n", []string{"8: Endpoint \"2001:db8::1:51820\": expected host:port"}},

		// Every problem is reported, not only the first one.
		{"several problems", "[Hub]\nPrivateKey = abc\n[Peer]\nMTU = 0\n",
			[]string{"2: PrivateKey", "3: [Peer] has no PublicKey", "3: [Peer] has no Interface", "4: MTU"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := parse(t, tt.conf)
			if err == nil {
				t.Fatalf("expected an error, got %+v", cfg)
			}
			var cerr *Error
			if !errors.As(err, &cerr) {
				t.Fatalf("error is %T, want *config.Error: %v", err, err)
			}
			var got []string
			for _, p := range cerr.Problems {
				got = append(got, fmt.Sprintf("%d: %s", p.Line, p.Msg))
			}
			if len(got) != len(tt.want) {
				t.Errorf("got %d problems, want %d:\n%s", len(got), len(tt.want), strings.Join(got, "\n"))
			}
			for _, w := range tt.want {
				wantLine, wantMsg, _ := strings.Cut(w, ": ")
				found := false
				for _, g := range got {
					line, msg, _ := strings.Cut(g, ": ")
					found = found || (line == wantLine && strings.Contains(msg, wantMsg))
				}
				if !found {
					t.Errorf("missing problem %q in:\n%s", w, strings.Join(got, "\n"))
				}
			}
		})
	}
}

func TestErrorFormat(t *testing.T) {
	_, err := parse(t, "[Hub]\nPrivateKey = abc\n")
	want := "test.conf:2: PrivateKey: not a valid key"
	if err == nil || !strings.HasPrefix(err.Error(), want) {
		t.Errorf("error = %q, want prefix %q", err, want)
	}
	if !strings.Contains(err.Error(), "\ntest.conf: no [Peer] section") {
		t.Errorf("error = %q, want a line without line number for the missing peer", err)
	}
}

func TestLoadMissingFile(t *testing.T) {
	if _, err := Load("does-not-exist.conf"); err == nil {
		t.Error("expected an error for a missing file")
	}
}

func TestProblemsSortedByLine(t *testing.T) {
	_, err := parse(t, "[Hub]\nAddress = 10.0.0.1/24\n[Peer]\nPublicKey = "+peer1+"\nInterface = a\n[Peer]\nPublicKey = "+peer1+"\nInterface = b\n")
	var cerr *Error
	if !errors.As(err, &cerr) {
		t.Fatalf("error = %v", err)
	}
	var lines []int
	for _, p := range cerr.Problems {
		lines = append(lines, p.Line)
	}
	// [Hub] has no PrivateKey (1), Address (2), duplicate key (6).
	if fmt.Sprint(lines) != "[1 2 6]" {
		t.Errorf("problem lines = %v, want [1 2 6]:\n%v", lines, err)
	}
}

func TestDeadTimeout(t *testing.T) {
	const peer = "[Peer]\nPublicKey = " + peer1 + "\nInterface = paris\n" // lines 5-7
	tests := []struct {
		name     string
		extra    string // added to the peer section, from line 8
		want     time.Duration
		warnings []string // as "line: message part"
	}{
		{"default with keepalive", "PersistentKeepalive = 25\n", 80 * time.Second, nil},
		{"explicit", "PersistentKeepalive = 10\nDeadTimeout = 15\n", 15 * time.Second, nil},
		{"off", "PersistentKeepalive = 10\nDeadTimeout = off\n", 0, nil},
		{"no keepalive", "", 0, []string{"5: PersistentKeepalive is not set"}},
		{"keepalive off", "PersistentKeepalive = off\n", 0, []string{"5: PersistentKeepalive is not set"}},
		{"explicit without keepalive", "DeadTimeout = 30\n", 30 * time.Second,
			[]string{"8: DeadTimeout without PersistentKeepalive: the remote peer must send keepalives more often than every 30s"}},
		{"off without keepalive", "DeadTimeout = off\n", 0, []string{"5: PersistentKeepalive is not set"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := mustParse(t, hub+peer+tt.extra)
			if got := cfg.Peers[0].DeadTimeout; got != tt.want {
				t.Errorf("DeadTimeout = %v, want %v", got, tt.want)
			}
			if len(cfg.Warnings) != len(tt.warnings) {
				t.Fatalf("warnings = %+v, want %q", cfg.Warnings, tt.warnings)
			}
			for i, w := range tt.warnings {
				line, msg, _ := strings.Cut(w, ": ")
				got := cfg.Warnings[i]
				if fmt.Sprint(got.Line) != line || !strings.Contains(got.Msg, msg) {
					t.Errorf("warning %d = %d: %s, want %s", i, got.Line, got.Msg, w)
				}
			}
		})
	}
}

func TestDeadTimeoutInvalid(t *testing.T) {
	const peer = "[Peer]\nPublicKey = " + peer1 + "\nInterface = paris\n"
	for extra, want := range map[string]string{
		"DeadTimeout = 0\n":                               `DeadTimeout "0": expected off, or a number of seconds from 1 to 65535`,
		"DeadTimeout = 10s\n":                             `DeadTimeout "10s"`,
		"PersistentKeepalive = 25\nDeadTimeout = 25\n":    "DeadTimeout 25 must be longer than PersistentKeepalive 25",
		"PersistentKeepalive = 25\nDeadTimeout = 20\n":    "(default: 1m20s)",
		"PersistentKeepalive = 25\nDeadTimeout = 70000\n": `DeadTimeout "70000"`,
	} {
		_, err := parse(t, hub+peer+extra)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: error = %v, want %q", extra, err, want)
		}
	}
}

func TestExampleHasNoWarnings(t *testing.T) {
	cfg, err := Load("../examples/wan1.conf")
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Warnings) > 0 {
		t.Errorf("examples/wan1.conf has warnings: %+v", cfg.Warnings)
	}
}

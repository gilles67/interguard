/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOverlayVRF(t *testing.T) {
	cfg := mustParse(t, `[Hub]
PrivateKey = `+hubPriv+`
Prefix = w1-
OverlayVRF = vrf-core

[Peer]
PublicKey = `+peer1+`
Interface = paris
PersistentKeepalive = 25

[Peer]
PublicKey = `+peer2+`
Interface = lyon
PersistentKeepalive = 25
VRF = vrf-other

[Peer]
PublicKey = `+psk+`
Interface = mgmt
PersistentKeepalive = 25
VRF = Off
`)
	if cfg.Hub.OverlayVRF != "vrf-core" || cfg.Hub.OverlayVRFLine != 4 {
		t.Errorf("hub: OverlayVRF %q line %d", cfg.Hub.OverlayVRF, cfg.Hub.OverlayVRFLine)
	}
	for i, want := range []struct {
		vrf       string
		inherited bool
		line      int
	}{
		{"vrf-core", true, 0},    // inherits OverlayVRF
		{"vrf-other", false, 15}, // overrides it
		{"", false, 21},          // VRF = off, case-insensitive
	} {
		p := cfg.Peers[i]
		if p.VRF != want.vrf || p.VRFInherited != want.inherited || p.VRFLine != want.line {
			t.Errorf("%s: VRF %q inherited %v line %d, want %q %v %d",
				p.Name, p.VRF, p.VRFInherited, p.VRFLine, want.vrf, want.inherited, want.line)
		}
	}
}

func TestNoOverlayVRF(t *testing.T) {
	// Without OverlayVRF, a peer without VRF still inherits: none for now,
	// but a reload that sets OverlayVRF moves it.
	cfg := mustParse(t, hub+"[Peer]\nPublicKey = "+peer1+"\nInterface = paris\nPersistentKeepalive = 25\n")
	if p := cfg.Peers[0]; p.VRF != "" || !p.VRFInherited || p.VRFLine != 0 {
		t.Errorf("VRF %q inherited %v line %d", p.VRF, p.VRFInherited, p.VRFLine)
	}
}

// keyFiles writes a config and key files in a temporary directory and loads
// the config. files maps a name relative to the directory to its content.
func keyFiles(t *testing.T, conf string, files map[string]string) (string, *Config, error) {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(dir, "wan1.conf")
	if err := os.WriteFile(path, []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	return dir, cfg, err
}

func TestKeyFiles(t *testing.T) {
	sub := t.TempDir()
	abs := filepath.Join(sub, "paris.psk")
	if err := os.WriteFile(abs, []byte(psk+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	conf := `[Hub]
PrivateKeyFile = wan1.key

[Peer]
PublicKey = ` + peer1 + `
PresharedKeyFile = ` + abs + `
Interface = paris
PersistentKeepalive = 25
`
	// wg genkey writes the key and a newline; spaces around it are ignored too.
	dir, cfg, err := keyFiles(t, conf, map[string]string{"wan1.key": "  " + hubPriv + " \r\n\n"})
	if err != nil {
		t.Fatal(err)
	}
	want, _ := ParseSecretKey(hubPriv)
	if cfg.Hub.PrivateKey != want || cfg.Hub.PrivateKeyFile != filepath.Join(dir, "wan1.key") {
		t.Errorf("private key not read from %s (file %q)", filepath.Join(dir, "wan1.key"), cfg.Hub.PrivateKeyFile)
	}
	wantPSK, _ := ParseSecretKey(psk)
	if p := cfg.Peers[0]; p.PresharedKey != wantPSK || p.PresharedKeyFile != abs {
		t.Errorf("preshared key not read from %s (file %q)", abs, p.PresharedKeyFile)
	}
}

func TestKeyFilesInvalid(t *testing.T) {
	peer := "[Peer]\nPublicKey = " + peer1 + "\nInterface = paris\n"
	// A secret that looks like a key, to check it never shows in messages.
	secret := strings.Repeat("A", 43) + "="
	tests := []struct {
		name  string
		conf  string
		files map[string]string
		want  []string // "line: message part"; FILE is replaced by the key file path
	}{
		{"both private keys", "[Hub]\nPrivateKey = " + hubPriv + "\nPrivateKeyFile = wan1.key\n" + peer,
			map[string]string{"wan1.key": hubPriv}, []string{"3: PrivateKeyFile and PrivateKey (line 2) are both set: keep only one"}},
		{"no private key", "[Hub]\nListenPort = 1\n" + peer, nil, []string{"1: [Hub] has no PrivateKey or PrivateKeyFile"}},
		{"missing file", "[Hub]\nPrivateKeyFile = wan1.key\n" + peer, nil,
			[]string{"2: PrivateKeyFile FILE: cannot read it: no such file or directory"}},
		{"empty file", "[Hub]\nPrivateKeyFile = wan1.key\n" + peer, map[string]string{"wan1.key": "\n"},
			[]string{"2: PrivateKeyFile FILE: the file is empty"}},
		{"two keys in file", "[Hub]\nPrivateKeyFile = wan1.key\n" + peer, map[string]string{"wan1.key": hubPriv + "\n" + secret + "\n"},
			[]string{"2: PrivateKeyFile FILE: the file does not hold a valid key"}},
		{"too large", "[Hub]\nPrivateKeyFile = wan1.key\n" + peer, map[string]string{"wan1.key": strings.Repeat(secret+"\n", 30)},
			[]string{"2: PrivateKeyFile FILE: too large for a key file"}},
		{"both preshared keys", "[Hub]\nPrivateKey = " + hubPriv + "\n" + peer + "PresharedKey = " + psk + "\nPresharedKeyFile = wan1.key\n",
			map[string]string{"wan1.key": psk}, []string{"7: PresharedKeyFile and PresharedKey (line 6) are both set"}},
		{"bad preshared key file", "[Hub]\nPrivateKey = " + hubPriv + "\n" + peer + "PresharedKeyFile = wan1.key\n",
			map[string]string{"wan1.key": "x" + secret}, []string{"6: PresharedKeyFile FILE: the file does not hold a valid key"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir, _, err := keyFiles(t, tt.conf, tt.files)
			var cerr *Error
			if !errors.As(err, &cerr) {
				t.Fatalf("got %v, want a config error", err)
			}
			var got []string
			for _, p := range cerr.Problems {
				got = append(got, fmt.Sprintf("%d: %s", p.Line, p.Msg))
			}
			all := strings.Join(got, "\n")
			if len(got) != len(tt.want) {
				t.Errorf("got %d problems, want %d:\n%s", len(got), len(tt.want), all)
			}
			for _, w := range tt.want {
				w = strings.ReplaceAll(w, "FILE", filepath.Join(dir, "wan1.key"))
				if !strings.Contains(all, w) {
					t.Errorf("missing problem %q in:\n%s", w, all)
				}
			}
			if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), hubPriv) || strings.Contains(err.Error(), psk) {
				t.Errorf("error shows key material:\n%v", err)
			}
		})
	}
}

func TestVRFInvalid(t *testing.T) {
	peer := "[Peer]\nPublicKey = " + peer1 + "\nInterface = paris\n"
	tests := []struct{ name, conf, want string }{
		{"OverlayVRF off", hub + "OverlayVRF = off\n" + peer, `5: OverlayVRF = off: leave the key out for no overlay VRF (a VRF named "off" is not allowed`},
		{"OverlayVRF OFF", hub + "OverlayVRF = OFF\n" + peer, "5: OverlayVRF = OFF: leave the key out"},
		{"OverlayVRF bad name", hub + "OverlayVRF = vrf/core\n" + peer, `5: OverlayVRF "vrf/core": the character '/' is not allowed`},
		{"OverlayVRF too long", hub + "OverlayVRF = vrf-abcdefghijkl\n" + peer, `5: OverlayVRF "vrf-abcdefghijkl" is 16 characters long`},
		{"OverlayVRF in peer", hub + peer + "OverlayVRF = vrf-core\n", "8: unknown key OverlayVRF in [Peer]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := parse(t, tt.conf)
			var cerr *Error
			if !errors.As(err, &cerr) || len(cerr.Problems) != 1 {
				t.Fatalf("want one problem, got %v", err)
			}
			if got := fmt.Sprintf("%d: %s", cerr.Problems[0].Line, cerr.Problems[0].Msg); !strings.HasPrefix(got, tt.want) {
				t.Errorf("got %q, want prefix %q", got, tt.want)
			}
		})
	}
}

func TestEnvPath(t *testing.T) {
	for in, want := range map[string]string{
		"/etc/interguard/wan1.conf": "/etc/interguard/wan1.env",
		"wan1.conf":                 "wan1.env",
		"/etc/interguard/wan1":      "",
		"/etc/interguard/.conf":     "",
	} {
		if got := EnvPath(in); got != want {
			t.Errorf("EnvPath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestReadWANVRF(t *testing.T) {
	dir := t.TempDir()
	for content, want := range map[string]string{
		"WAN_VRF=vrf-wan1\n":                        "vrf-wan1",
		"# comment\n; other\n  WAN_VRF = vrf-a  \n": "vrf-a",
		"WAN_VRF=\"vrf-b\"\n":                       "vrf-b",
		"WAN_VRF='vrf-c'\n":                         "vrf-c",
		"WAN_VRF=vrf-a\nWAN_VRF=vrf-d\n":            "vrf-d", // last one wins
		"WAN_VRF=\n":                                "",
		"OTHER=x\n#WAN_VRF=vrf-e\nWAN_VRFX=y\n":     "",
	} {
		path := filepath.Join(dir, "hub.env")
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if got, err := ReadWANVRF(path); err != nil || got != want {
			t.Errorf("%q: got %q, %v; want %q", content, got, err, want)
		}
	}
	if got, err := ReadWANVRF(filepath.Join(dir, "missing.env")); got != "" || err != nil {
		t.Errorf("missing file: got %q, %v", got, err)
	}
}

func TestWANVRFWarnings(t *testing.T) {
	cfg := mustParse(t, `[Hub]
PrivateKey = `+hubPriv+`
OverlayVRF = vrf-wan1
[Peer]
PublicKey = `+peer1+`
Interface = paris
PersistentKeepalive = 25
[Peer]
PublicKey = `+peer2+`
Interface = lyon
PersistentKeepalive = 25
VRF = vrf-wan1
[Peer]
PublicKey = `+psk+`
Interface = nice
PersistentKeepalive = 25
VRF = vrf-core
`)
	if w := cfg.WANVRFWarnings("", "wan1.env"); len(w) != 0 {
		t.Errorf("no WAN VRF: unexpected warnings %v", w)
	}
	if w := cfg.WANVRFWarnings("vrf-other", "wan1.env"); len(w) != 0 {
		t.Errorf("other WAN VRF: unexpected warnings %v", w)
	}
	w := cfg.WANVRFWarnings("vrf-wan1", "wan1.env")
	// OverlayVRF and lyon's explicit VRF; paris inherits, covered by the first.
	if len(w) != 2 || w[0].Line != 3 || w[1].Line != 12 ||
		!strings.HasPrefix(w[0].Msg, "OverlayVRF vrf-wan1 is also the hub's WAN VRF (WAN_VRF in wan1.env)") ||
		!strings.HasPrefix(w[1].Msg, "VRF vrf-wan1 of lyon is also the hub's WAN VRF") ||
		!strings.Contains(w[0].Msg, "BGP runs") || !strings.Contains(w[0].Msg, "UDP socket") {
		t.Errorf("unexpected warnings: %+v", w)
	}
}

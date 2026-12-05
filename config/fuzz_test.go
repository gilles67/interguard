/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package config

// Fuzz targets: the config file parser and the key decoding. Run one with
//
//	go test -run '^$' -fuzz '^FuzzParse$' -fuzztime 30s ./config
//
// (docs/testing.md, "Fuzzing"). Without -fuzz, go test runs the seeds and
// the inputs saved in testdata/fuzz/.

import (
	"bytes"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// FuzzParse: Parse never panics, ends quickly, gives the same result twice,
// and what it accepts holds the guarantees of a valid config. There is no
// writer of config files, so no round trip.
func FuzzParse(f *testing.F) {
	for _, s := range []string{
		"",
		hub,
		hub + "[Peer]\nPublicKey = " + peer1 + "\nInterface = paris\n",
		hub + "OverlayVRF = vrf-core\nFwMark = 0x10\n[Peer]\nPublicKey = " + peer1 + "\nPresharedKey = " + psk +
			"\nEndpoint = 203.0.113.10:51820\nPersistentKeepalive = 25\nDeadTimeout = 80\nInterface = paris\n" +
			"Address = 10.255.1.0/31, fe80::1/64\nMTU = 1380\nVRF = off\n" +
			"[Peer]\nPublicKey = " + peer2 + "\nEndpoint = vpn.example.com:51820\nInterface = lyon\nVRF = vrf-x\n",
		"[Hub]\nPrivateKeyFile = hub.key\n[Peer]\nPublicKey = " + peer1 + "\nPresharedKeyFile = bad.key\nInterface = a\n",
		"[Interface]\nPrivateKey = " + hubPriv + "\n[Peer]\nAllowedIPs = 0.0.0.0/0\n",
		"# comment\n; other\n[Hub]\n  PrivateKey=" + hubPriv + "  \n[Peer]\nPublicKey=" + peer1 + "\nInterface=a\nAddress=::1/128\n",
	} {
		f.Add([]byte(s))
	}
	examples, _ := filepath.Glob("../examples/*.conf")
	more, _ := filepath.Glob("../examples/*/*.conf")
	for _, path := range append(examples, more...) {
		if b, err := os.ReadFile(path); err == nil && bytes.Contains(b, []byte("[Hub]")) {
			f.Add(b)
		}
	}

	// Key files that inputs may name: only these, in a directory of our own.
	dir := f.TempDir()
	for name, content := range map[string]string{"hub.key": hubPriv + "\n", "bad.key": "not a key\n", "empty.key": ""} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			f.Fatal(err)
		}
	}
	name := filepath.Join(dir, "fuzz.conf")

	f.Fuzz(func(t *testing.T, data []byte) {
		// A key file path could name a FIFO or /dev/stdin and block: only
		// plain names, in dir, are tried.
		for _, line := range strings.Split(string(data), "\n") {
			if strings.Contains(line, "KeyFile") && strings.ContainsAny(line, `/\`) {
				t.Skip("key file outside the test directory")
			}
		}
		start := time.Now()
		cfg, err := Parse(bytes.NewReader(data), name)
		if d := time.Since(start); d > 2*time.Second {
			t.Errorf("Parse took %v for %d bytes", d, len(data))
		}
		cfg2, err2 := Parse(bytes.NewReader(data), name)
		if (err == nil) != (err2 == nil) || (err != nil && err.Error() != err2.Error()) || !reflect.DeepEqual(cfg, cfg2) {
			t.Fatalf("two parses differ:\n%v\n%v", err, err2)
		}
		if err != nil {
			var e *Error
			if errors.As(err, &e) && len(e.Problems) == 0 {
				t.Fatalf("*Error without problems: %v", err)
			}
			if cfg != nil {
				t.Fatal("a config and an error")
			}
			return
		}
		checkValid(t, cfg)
	})
}

// checkValid checks what a parsed config guarantees to the hub.
func checkValid(t *testing.T, cfg *Config) {
	t.Helper()
	if len(cfg.Peers) == 0 || cfg.Hub.PrivateKey.IsZero() {
		t.Fatalf("accepted without peers or private key: %+v", cfg)
	}
	keys, names := map[Key]bool{}, map[string]bool{}
	for _, p := range cfg.Peers {
		switch {
		case keys[p.PublicKey]:
			t.Fatalf("public key %s twice", p.PublicKey)
		case names[p.Name]:
			t.Fatalf("interface %s twice", p.Name)
		case len(p.Name) == 0 || len(p.Name) > MaxInterfaceNameLen || NameProblem(p.Name) != "":
			t.Fatalf("bad interface name %q", p.Name)
		case p.MTU < MinMTU || p.MTU > MaxMTU:
			t.Fatalf("MTU %d accepted", p.MTU)
		case p.VRF != "" && (NameProblem(p.VRF) != "" || strings.EqualFold(p.VRF, "off")):
			t.Fatalf("VRF %q accepted", p.VRF)
		}
		keys[p.PublicKey], names[p.Name] = true, true
		for _, a := range p.Addresses {
			if !a.IsValid() || a.Addr().IsUnspecified() || a.Addr().Zone() != "" {
				t.Fatalf("address %v accepted", a)
			}
		}
	}
}

// FuzzParseKey: ParseKey and ParseSecretKey accept exactly the canonical
// base64 encoding of 32 bytes (44 characters, as wg and igctl print them),
// and give back the same text.
func FuzzParseKey(f *testing.F) {
	for _, s := range []string{hubPriv, hubPub, peer1, psk, "", "=", hubPriv[:43], hubPriv + "=", " " + hubPriv,
		strings.ReplaceAll(hubPriv, "/", "_"), "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="} {
		// The keys once accepted by mistake (non-canonical, CR or LF inside)
		// are in testdata/fuzz/FuzzParseKey.
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		k, err := ParseKey(s)
		sk, serr := ParseSecretKey(s)
		if (err == nil) != (serr == nil) || [KeyLen]byte(k) != [KeyLen]byte(sk) {
			t.Fatalf("ParseKey and ParseSecretKey disagree on %q", s)
		}
		b, decErr := base64.StdEncoding.DecodeString(s)
		canonical := decErr == nil && len(b) == KeyLen && base64.StdEncoding.EncodeToString(b) == s
		if (err == nil) != canonical {
			t.Fatalf("ParseKey(%q): err %v, canonical key %v", s, err, canonical)
		}
		if err == nil && k.String() != s {
			t.Fatalf("ParseKey(%q).String() = %q", s, k)
		}
	})
}

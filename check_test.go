//go:build !windows

/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckExample(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := runCheck([]string{"examples/wan1.conf"}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit code %d, stderr:\n%s", code, stderr.String())
	}
	out := stdout.String()
	for _, want := range []string{
		"examples/wan1.conf: OK",
		"public key     nBqa9pQZoo82OOXB8+0ZayeIEdcrgbJ1StyINQrVNT8=",
		"2 interfaces would be created:",
		"\nw1-paris\n",
		"address        169.254.10.1/30, fe80::1/64",
		"\nw1-lyon\n",
		"dead timeout   1m20s",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "rjjnSCfLT") {
		t.Errorf("output leaks the private key:\n%s", out)
	}
}

func TestCheckInvalid(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bad.conf")
	if err := os.WriteFile(path, []byte("[Hub]\nPrivateKey = abc\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if code := runCheck([]string{path}, &stdout, &stderr); code != 1 {
		t.Errorf("exit code %d, want 1", code)
	}
	if stdout.Len() != 0 || !strings.Contains(stderr.String(), path+":2: PrivateKey") {
		t.Errorf("stdout:\n%s\nstderr:\n%s", stdout.String(), stderr.String())
	}
}

func TestCheckWarnings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nokeepalive.conf")
	conf := "[Hub]\nPrivateKey = rjjnSCfLT/Gz6k1y+hfF1uPCh4PP66c/wcEmsYl8/P8=\n" +
		"[Peer]\nPublicKey = q/fHJtlDQ446VMIOXW1kulWKkJ3Q4ulH05MhdL1Bgvs=\nInterface = paris\n"
	if err := os.WriteFile(path, []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if code := runCheck([]string{path}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit code %d, want 0 (warnings are not errors):\n%s", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), path+":3: warning: PersistentKeepalive is not set") {
		t.Errorf("stderr:\n%s", stderr.String())
	}
	if !strings.Contains(stdout.String(), "dead timeout   off") {
		t.Errorf("stdout:\n%s", stdout.String())
	}
}

func TestCheckUsage(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := runCheck(nil, &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), "Usage:") {
		t.Errorf("exit code %d, stderr:\n%s", code, stderr.String())
	}
}

// writeFile writes a test file with the given mode (WriteFile's mode is
// subject to the umask).
func writeFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func TestCheckVRF(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "wan1.conf")
	writeFile(t, path, `[Hub]
PrivateKey = rjjnSCfLT/Gz6k1y+hfF1uPCh4PP66c/wcEmsYl8/P8=
OverlayVRF = vrf-wan1
[Peer]
PublicKey = q/fHJtlDQ446VMIOXW1kulWKkJ3Q4ulH05MhdL1Bgvs=
Interface = paris
PersistentKeepalive = 25
[Peer]
PublicKey = vpLXa2CL958R9k+OOEylQxrDAE0mEfTdeDFsfHxWAyU=
Interface = lyon
PersistentKeepalive = 25
VRF = vrf-other
[Peer]
PublicKey = bQqnYKmR7kavybfs3lXxtNSENtnfQGAVJEE3WZ/GyYw=
Interface = nice
PersistentKeepalive = 25
VRF = off
`, 0o600)
	writeFile(t, filepath.Join(dir, "wan1.env"), "WAN_VRF=vrf-wan1\n", 0o600)

	var stdout, stderr bytes.Buffer
	if code := runCheck([]string{path}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit code %d, want 0 (warnings are not errors):\n%s", code, stderr.String())
	}
	if want := path + ":3: warning: OverlayVRF vrf-wan1 is also the hub's WAN VRF (WAN_VRF in " + filepath.Join(dir, "wan1.env") + ")"; !strings.Contains(stderr.String(), want) {
		t.Errorf("stderr lacks %q:\n%s", want, stderr.String())
	}
	out := stdout.String()
	for _, want := range []string{
		"wan vrf        vrf-wan1 (WAN_VRF in " + filepath.Join(dir, "wan1.env") + ")",
		"overlay vrf    vrf-wan1",
		"\nparis\n",
		"vrf            vrf-wan1 (from OverlayVRF)",
		"vrf            vrf-other\n",
		"vrf            (none: VRF = off)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

func TestCheckFileWarnings(t *testing.T) {
	dir := t.TempDir()
	other := t.TempDir()
	oldDir, oldEuid := keyDir, geteuid
	keyDir, geteuid = dir, func() int { return 0 } // as if checked by root
	t.Cleanup(func() { keyDir, geteuid = oldDir, oldEuid })

	const priv = "rjjnSCfLT/Gz6k1y+hfF1uPCh4PP66c/wcEmsYl8/P8="
	const psk = "bQqnYKmR7kavybfs3lXxtNSENtnfQGAVJEE3WZ/GyYw="
	key := filepath.Join(dir, "wan1.key")
	pskFile := filepath.Join(other, "paris.psk")
	writeFile(t, key, priv+"\n", 0o640)
	writeFile(t, pskFile, psk+"\n", 0o600)
	path := filepath.Join(dir, "wan1.conf")
	writeFile(t, path, `[Hub]
PrivateKeyFile = wan1.key
[Peer]
PublicKey = q/fHJtlDQ446VMIOXW1kulWKkJ3Q4ulH05MhdL1Bgvs=
PresharedKeyFile = `+pskFile+`
Interface = paris
PersistentKeepalive = 25
`, 0o666)

	var stdout, stderr bytes.Buffer
	if code := runCheck([]string{path}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit code %d, want 0 (warnings are not errors):\n%s", code, stderr.String())
	}
	errs := stderr.String()
	want := []string{
		path + ": warning: the config file can be read and written by group and others (mode 0666): chmod 600 " + path,
		key + ": warning: this key file can be read by group (mode 0640): chmod 600 " + key,
		pskFile + ": warning: key file outside " + dir + "/",
	}
	if os.Getuid() != 0 { // our files are not root's: as root they would be
		want = append(want, key+": warning: this key file is owned by uid ", ", not root: chown root:root "+key)
	}
	for _, w := range want {
		if !strings.Contains(errs, w) {
			t.Errorf("stderr lacks %q:\n%s", w, errs)
		}
	}
	if strings.Contains(errs, key+": warning: key file outside") || strings.Contains(errs, pskFile+": warning: this key file can be") {
		t.Errorf("unexpected warning:\n%s", errs)
	}
	if !strings.Contains(stdout.String(), "private key    read from "+key) ||
		!strings.Contains(stdout.String(), "preshared key  yes, read from "+pskFile) {
		t.Errorf("stdout:\n%s", stdout.String())
	}
	if all := stdout.String() + errs; strings.Contains(all, priv) || strings.Contains(all, psk) {
		t.Errorf("output shows key material:\n%s", all)
	}
}

// TestSecurityCheckWarnings: interguard check warns about a config file or a
// key file that group or others can read, and about a key file outside
// /etc/interguard/; never about a file of mode 600 in its place.
func TestSecurityCheckWarnings(t *testing.T) {
	const priv = "rjjnSCfLT/Gz6k1y+hfF1uPCh4PP66c/wcEmsYl8/P8="
	const psk = "bQqnYKmR7kavybfs3lXxtNSENtnfQGAVJEE3WZ/GyYw="
	peer := "[Peer]\nPublicKey = q/fHJtlDQ446VMIOXW1kulWKkJ3Q4ulH05MhdL1Bgvs=\nInterface = paris\nPersistentKeepalive = 25\n"
	for _, tc := range []struct {
		name       string
		confMode   os.FileMode
		keyMode    os.FileMode
		pskOutside bool
		inlineKey  bool
		want       []string // warning parts, "" if none
	}{
		{name: "all 600", confMode: 0o600, keyMode: 0o600},
		{name: "key read by others", confMode: 0o600, keyMode: 0o604, want: []string{"this key file can be read by others (mode 0604)"}},
		{name: "key read by group", confMode: 0o600, keyMode: 0o640, want: []string{"this key file can be read by group (mode 0640)"}},
		{name: "key read by all", confMode: 0o600, keyMode: 0o644, want: []string{"this key file can be read by group and others (mode 0644)"}},
		{name: "config read by others", confMode: 0o604, keyMode: 0o600, want: []string{"the config file can be read by others (mode 0604)"}},
		{name: "config with an inline key read by group", confMode: 0o640, inlineKey: true,
			want: []string{"the config file can be read by group (mode 0640)"}},
		{name: "key file outside the key directory", confMode: 0o600, keyMode: 0o600, pskOutside: true,
			want: []string{"paris.psk: warning: key file outside "}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, other := t.TempDir(), t.TempDir()
			oldDir, oldEuid := keyDir, geteuid
			keyDir, geteuid = dir, os.Geteuid // owner warnings only as root
			t.Cleanup(func() { keyDir, geteuid = oldDir, oldEuid })

			hub := "[Hub]\nPrivateKeyFile = wan1.key\n"
			if tc.inlineKey {
				hub = "[Hub]\nPrivateKey = " + priv + "\n"
			} else {
				writeFile(t, filepath.Join(dir, "wan1.key"), priv+"\n", tc.keyMode)
			}
			pskDir := dir
			if tc.pskOutside {
				pskDir = other
			}
			pskFile := filepath.Join(pskDir, "paris.psk")
			writeFile(t, pskFile, psk+"\n", 0o600)
			path := filepath.Join(dir, "wan1.conf")
			writeFile(t, path, hub+peer+"PresharedKeyFile = "+pskFile+"\n", tc.confMode)

			var stdout, stderr bytes.Buffer
			if code := runCheck([]string{path}, &stdout, &stderr); code != 0 {
				t.Fatalf("exit %d:\n%s", code, stderr.String())
			}
			errs := stderr.String()
			for _, w := range tc.want {
				if !strings.Contains(errs, w) {
					t.Errorf("no warning %q:\n%s", w, errs)
				}
			}
			if n := strings.Count(errs, "warning:"); n != len(tc.want) {
				t.Errorf("%d warnings, want %d:\n%s", n, len(tc.want), errs)
			}
			if all := stdout.String() + errs; strings.Contains(all, priv) || strings.Contains(all, psk) {
				t.Errorf("output shows key material:\n%s", all)
			}
		})
	}
}

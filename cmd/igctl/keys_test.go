//go:build !windows

/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package main

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// igctl runs igctl with stdin and returns its exit code and output.
func igctl(stdin string, args ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	code := run(args, &env{strings.NewReader(stdin), &stdout, &stderr})
	return code, stdout.String(), stderr.String()
}

func TestGenkeyPubkey(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 20; i++ {
		code, priv, _ := igctl("", "genkey")
		if code != 0 || !strings.HasSuffix(priv, "\n") || len(priv) != 45 || seen[priv] {
			t.Fatalf("genkey: %d %q", code, priv)
		}
		seen[priv] = true
		b, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(priv))
		if b[0]&7 != 0 || b[31]&128 != 0 || b[31]&64 == 0 {
			t.Errorf("genkey: key %x is not clamped", b)
		}
		code, pub, stderr := igctl(priv, "pubkey")
		if code != 0 || len(pub) != 45 || pub == priv || stderr != "" {
			t.Errorf("pubkey: %d %q %q", code, pub, stderr)
		}
	}
	code, psk, _ := igctl("", "genpsk")
	if code != 0 || len(psk) != 45 {
		t.Errorf("genpsk: %d %q", code, psk)
	}
}

// TestPubkeyVector checks the RFC 7748 test vector (section 6.1, Alice), and
// a key of the docs (examples/wan1.conf, whose public key is in
// docs/operations.md).
func TestPubkeyVector(t *testing.T) {
	priv, _ := hex.DecodeString("77076d0a7318a57d3c16c17251b26645df4c2f87ebc0992ab177fba51db92c2a")
	pub, _ := hex.DecodeString("8520f0098930a754748b7ddcb43ef75a0dbf3a0d26381af4eba4a98eaa9b4e6a")
	for in, want := range map[string]string{
		base64.StdEncoding.EncodeToString(priv) + "\n":         base64.StdEncoding.EncodeToString(pub) + "\n",
		"rjjnSCfLT/Gz6k1y+hfF1uPCh4PP66c/wcEmsYl8/P8=":         "nBqa9pQZoo82OOXB8+0ZayeIEdcrgbJ1StyINQrVNT8=\n",
		"  rjjnSCfLT/Gz6k1y+hfF1uPCh4PP66c/wcEmsYl8/P8=\r\n\n": "nBqa9pQZoo82OOXB8+0ZayeIEdcrgbJ1StyINQrVNT8=\n",
	} {
		if code, out, _ := igctl(in, "pubkey"); code != 0 || out != want {
			t.Errorf("pubkey %q: %d %q, want %q", in, code, out, want)
		}
	}
}

func TestPubkeyInvalid(t *testing.T) {
	secretish := "rjjnSCfLT/Gz6k1y+hfF1uPCh4PP66c/wcEmsYl8/P"
	for _, in := range []string{"", "\n", secretish, secretish + "8=x", "not base64 at all!!!!!!!!!!!!!!!!!!!!!!!!!!",
		base64.StdEncoding.EncodeToString(make([]byte, 31)), strings.Repeat("A", 2000)} {
		code, out, stderr := igctl(in, "pubkey")
		if code != 1 || out != "" || !strings.Contains(stderr, "not a private key") {
			t.Errorf("pubkey %q: %d %q %q", in, code, out, stderr)
		}
		if len(in) > 4 && strings.Contains(stderr, in[:len(in)-2]) {
			t.Errorf("pubkey echoes its input: %q", stderr)
		}
	}
	if code, _, _ := igctl("", "pubkey", "extra"); code != 2 {
		t.Errorf("pubkey with an argument: %d", code)
	}
}

// TestGenkeyReadableFile: like wg, warn when the key goes to a file others
// can read.
func TestGenkeyReadableFile(t *testing.T) {
	for _, tc := range []struct {
		mode os.FileMode
		warn bool
	}{{0o644, true}, {0o600, false}, {0o640, false}} {
		path := filepath.Join(t.TempDir(), "key")
		f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, tc.mode)
		if err != nil {
			t.Fatal(err)
		}
		os.Chmod(path, tc.mode) // whatever the umask
		var stderr bytes.Buffer
		for _, cmd := range []string{"genkey", "genpsk"} {
			stderr.Reset()
			if code := run([]string{cmd}, &env{nil, f, &stderr}); code != 0 {
				t.Fatalf("%s: %d", cmd, code)
			}
			if got := strings.Contains(stderr.String(), "Warning: writing to a file that others can read"); got != tc.warn {
				t.Errorf("%s to a %o file: warning %v, stderr %q", cmd, tc.mode, got, stderr.String())
			}
		}
		f.Close()
	}
}

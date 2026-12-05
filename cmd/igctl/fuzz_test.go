//go:build !windows

/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package main

// Fuzz target of igctl pubkey's input. Run it with
//
//	go test -run '^$' -fuzz '^FuzzPubkey$' -fuzztime 30s ./cmd/igctl
//
// (docs/testing.md, "Fuzzing").

import (
	"strings"
	"testing"

	"github.com/gilles67/interguard/config"
)

// FuzzPubkey: igctl pubkey accepts exactly one canonical base64 key, with
// spaces and newlines around it, prints a valid public key, and never prints
// its input.
func FuzzPubkey(f *testing.F) {
	const priv = "rjjnSCfLT/Gz6k1y+hfF1uPCh4PP66c/wcEmsYl8/P8="
	for _, s := range []string{priv + "\n", priv, "  " + priv + " \r\n", "", "\n", priv[:43] + "\n", priv + priv,
		priv[:20] + "\n" + priv[20:], strings.Repeat("A", 2000), "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAB=\n"} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, input []byte) {
		code, stdout, stderr := igctl(string(input), "pubkey")
		_, keyErr := config.ParseSecretKey(strings.TrimSpace(string(input)))
		want := keyErr == nil && len(input) <= maxKeyInput
		if (code == exitOK) != want {
			t.Fatalf("pubkey %q: exit %d, want success %v (stderr %q)", input, code, want, stderr)
		}
		if !want {
			if stdout != "" {
				t.Fatalf("pubkey %q failed but printed %q", input, stdout)
			}
		} else if pub, err := config.ParseKey(strings.TrimSuffix(stdout, "\n")); err != nil || pub.String()+"\n" != stdout {
			t.Fatalf("pubkey %q printed %q, not a public key", input, stdout)
		}
		// The input (a private key, maybe mistyped) is never echoed.
		if in := strings.TrimSpace(string(input)); len(in) >= 16 && (strings.Contains(stdout, in) || strings.Contains(stderr, in)) {
			t.Fatalf("pubkey printed its input %q:\nstdout %q\nstderr %q", in, stdout, stderr)
		}
	})
}

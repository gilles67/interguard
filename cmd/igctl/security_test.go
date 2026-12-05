//go:build !windows

/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package main

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gilles67/interguard/hubstate"
)

// secretsOf returns every non-zero private and preshared key of a get=1
// reply, in hex and in base64, and in shortened forms that would still
// leak them.
func secretsOf(t *testing.T, path string) []string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		k, v, _ := strings.Cut(sc.Text(), "=")
		if (k != "private_key" && k != "preshared_key") || strings.Trim(v, "0") == "" {
			continue
		}
		b, err := hex.DecodeString(v)
		if err != nil {
			t.Fatal(err)
		}
		b64 := base64.StdEncoding.EncodeToString(b)
		out = append(out, v, v[:16], b64, b64[:12], strings.ToUpper(v[:16]))
	}
	if len(out) < 10 {
		t.Fatalf("%s: %d secrets found, want a private and a preshared key", path, len(out)/5)
	}
	return out
}

// TestSecurityNoKeysInOutputs: igctl show (text and JSON) and the metrics
// of a hub whose get=1 holds a private key and a preshared key never show
// them, in any encoding.
func TestSecurityNoKeysInOutputs(t *testing.T) {
	secrets := secretsOf(t, "../../hubstate/testdata/get.txt")
	h := testHub(t)
	var show, metrics bytes.Buffer
	printHub(&show, h, time.Unix(1764540000, 0))
	js, err := hubstate.JSON([]*hubstate.Hub{h}, time.Unix(1764540000, 0))
	if err != nil {
		t.Fatal(err)
	}
	if err := writeMetrics(&metrics, testHubs(t)); err != nil {
		t.Fatal(err)
	}
	for name, out := range map[string]string{"show": show.String(), "show --json": string(js), "metrics": metrics.String()} {
		if len(out) < 100 {
			t.Fatalf("%s: output too short to prove anything", name)
		}
		for _, s := range secrets {
			if strings.Contains(out, s) {
				t.Errorf("%s shows key material %s…", name, s[:6])
			}
		}
	}
	// Error messages of igctl peer for invalid input name the option, not
	// the content of a key file.
	dir := t.TempDir()
	psk := "bQqnYKmR7kavybfs3lXxtNSENtnfQGAVJEE3WZ/GyYw="
	if err := os.WriteFile(dir+"/bad.psk", []byte(psk+"x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = plan(t, dir, "set", "wan1", "--interface", "lyon", "--preshared-key-file", "bad.psk")
	if err == nil || strings.Contains(err.Error(), psk[:12]) {
		t.Errorf("bad preshared key file: error %v", err)
	}
}

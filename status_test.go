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
	"strings"
	"testing"
	"time"

	"github.com/gilles67/interguard/hubstate"
)

// A UAPI get reply from a hub with two peers, as the device writes it
// (private key of examples/wan1.conf).
const statusReply = `private_key=ae38e74827cb4ff1b3ea4d72fa17c5d6e3c28783cfeba73fc1c126b1897cfcff
listen_port=51820
public_key=be92d76b608bf79f11f64f8e384ca5431ac3004d2611f4dd78316c7c7c560325
preshared_key=0000000000000000000000000000000000000000000000000000000000000000
protocol_version=1
endpoint=198.51.100.20:51820
last_handshake_time_sec=0
last_handshake_time_nsec=0
tx_bytes=0
rx_bytes=0
persistent_keepalive_interval=25
interface_name=w1-lyon
carrier=down
carrier_reason=nothing received for 1m20s
public_key=abf7c726d943438e3a54c20e5d6d64ba558a909dd0e2e947d3932174bd4182fb
preshared_key=0000000000000000000000000000000000000000000000000000000000000000
protocol_version=1
endpoint=203.0.113.10:51820
last_handshake_time_sec=1764540000
last_handshake_time_nsec=5000
tx_bytes=3584
rx_bytes=1258291
persistent_keepalive_interval=25
interface_name=w1-paris
carrier=up
carrier_reason=handshake completed
errno=0

`

func TestStatus(t *testing.T) {
	st, err := hubstate.Parse("wan1", strings.NewReader(statusReply))
	if err != nil {
		t.Fatal(err)
	}
	if !st.InterGuard || len(st.Peers) != 2 {
		t.Fatalf("unexpected status: %+v", st)
	}
	var out bytes.Buffer
	printStatus(&out, st, time.Unix(1764540012, 0))
	want := `hub wan1: public key nBqa9pQZoo82OOXB8+0ZayeIEdcrgbJ1StyINQrVNT8=, port 51820
  INTERFACE  STATE                              LAST HANDSHAKE  RECEIVED  SENT     ENDPOINT             PEER
  w1-lyon    down (nothing received for 1m20s)  never           0 B       0 B      198.51.100.20:51820  vpLXa2CL958R9k+OOEylQxrDAE0mEfTdeDFsfHxWAyU=
  w1-paris   up                                 12s ago         1.2 MiB   3.5 KiB  203.0.113.10:51820   q/fHJtlDQ446VMIOXW1kulWKkJ3Q4ulH05MhdL1Bgvs=
`
	if out.String() != want {
		t.Errorf("got:\n%s\nwant:\n%s", out.String(), want)
	}
}

func TestStatusVRF(t *testing.T) {
	st, err := hubstate.Parse("wan1", strings.NewReader(statusReply))
	if err != nil {
		t.Fatal(err)
	}
	st.WANVRF = "vrf-wan1"
	var out bytes.Buffer
	printStatus(&out, st, time.Unix(1764540012, 0))
	if want := "hub wan1 (WAN VRF vrf-wan1): public key "; !strings.HasPrefix(out.String(), want) {
		t.Errorf("got %q, want prefix %q", out.String(), want)
	}
}

func TestStatusNotRunning(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := runStatus([]string{"ig-no-such-hub"}, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "not running") {
		t.Errorf("exit code %d, stderr:\n%s", code, stderr.String())
	}
	// With --json, still a valid document on stdout.
	stdout.Reset()
	if code := runStatus([]string{"--json", "ig-no-such-hub"}, &stdout, &stderr); code != 1 ||
		!strings.Contains(stdout.String(), `"schema": 1`) || !strings.Contains(stdout.String(), `"hubs": []`) {
		t.Errorf("exit code %d, stdout:\n%s", code, stdout.String())
	}
	if code := runStatus([]string{"--jsn"}, &stdout, &stderr); code != 2 {
		t.Errorf("bad option: exit code %d", code)
	}
}

// TestSecurityStatusNoKeys: interguard status and status --json never show
// the private key or a preshared key of the hub they read.
func TestSecurityStatusNoKeys(t *testing.T) {
	get, err := os.ReadFile("hubstate/testdata/get.txt") // private and preshared keys
	if err != nil {
		t.Fatal(err)
	}
	st, err := hubstate.Parse("wan1", bytes.NewReader(get))
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	printStatus(&out, st, time.Unix(1764540012, 0))
	js, err := hubstate.JSON([]*hubstate.Hub{st}, time.Unix(1764540012, 0))
	if err != nil {
		t.Fatal(err)
	}
	var secrets []string
	for _, line := range strings.Split(string(get), "\n") {
		k, v, _ := strings.Cut(line, "=")
		if (k == "private_key" || k == "preshared_key") && strings.Trim(v, "0") != "" {
			b, _ := hex.DecodeString(v)
			b64 := base64.StdEncoding.EncodeToString(b)
			secrets = append(secrets, v[:16], b64[:12])
		}
	}
	if len(secrets) < 4 {
		t.Fatalf("testdata holds %d secrets", len(secrets)/2)
	}
	for _, s := range secrets {
		if strings.Contains(out.String(), s) || strings.Contains(string(js), s) {
			t.Errorf("status shows key material %s…", s[:6])
		}
	}
}

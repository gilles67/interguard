//go:build !windows

/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package hubstate

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

var update = flag.Bool("update", false, "rewrite the golden files")

// Key material in testdata/get.txt, which must never come out.
var secrets = []string{
	"ae38e74827cb4ff1b3ea4d72fa17c5d6e3c28783cfeba73fc1c126b1897cfcff", // private key
	"rjjnSCfLT/Gz6k1y+hfF1uPCh4PP66c/wcEmsYl8/P8=",                     // the same, base64
	"6d0aa760a991ee46afc9b7ecde55f1b4d48436d9df406015244137599fc6c98c", // preshared key
	"bQqnYKmR7kavybfs3lXxtNSENtnfQGAVJEE3WZ/GyYw=",                     // the same, base64
}

func parseTestdata(t *testing.T) *Hub {
	t.Helper()
	f, err := os.Open("testdata/get.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	h, err := Parse("wan1", f)
	if err != nil {
		t.Fatal(err)
	}
	h.PID, h.WANVRF = 4242, "vrf-wan1"
	return h
}

func TestParse(t *testing.T) {
	h := parseTestdata(t)
	if !h.InterGuard || h.PublicKey != "nBqa9pQZoo82OOXB8+0ZayeIEdcrgbJ1StyINQrVNT8=" || h.FwMark != 16 || h.Prefix != "w1-" ||
		h.OverlayVRF != "vrf-core" || len(h.Peers) != 3 {
		t.Fatalf("hub: %+v", h)
	}
	// Sorted by interface: the peer without interface first.
	if h.Peers[0].Interface != "" || h.Peers[1].Interface != "w1-lyon" || h.Peers[2].Interface != "w1-paris" {
		t.Errorf("order: %q %q %q", h.Peers[0].Interface, h.Peers[1].Interface, h.Peers[2].Interface)
	}
	paris := h.Peers[2]
	if !paris.HasPresharedKey || h.Peers[1].HasPresharedKey || paris.Link == nil || paris.Link.MTU != 1380 ||
		!paris.Link.VRFInherited || paris.Link.DeadTimeout != 80*time.Second || !paris.LastHandshake.Equal(time.Unix(1764540000, 5000)) {
		t.Errorf("paris: %+v %+v", paris, paris.Link)
	}
	if lyon := h.Peers[1]; !lyon.LastHandshake.IsZero() || len(lyon.Link.Addresses) != 2 || !lyon.Link.AdminDown || paris.Link.AdminDown {
		t.Errorf("lyon: %+v", lyon)
	}
	if h.Peers[0].Link != nil {
		t.Errorf("peer without interface has a link: %+v", h.Peers[0].Link)
	}
	if p := h.Process; p == nil || *p != (Process{Goroutines: 57, HeapBytes: 3145728, OpenFDs: 14, ResidentBytes: 12582912}) {
		t.Errorf("process: %+v", p)
	}
	want := Counters{InvalidMAC1: 1234, RateLimited: 56, CookieReplies: 78, UnknownPeer: 9, UnderLoad: 12345 * time.Millisecond}
	if h.Counters == nil || *h.Counters != want {
		t.Errorf("counters: %+v, want %+v", h.Counters, want)
	}
	for i, want := range []PeerCounters{{HandshakeTimeouts: 2}, {17, 3, 4, 2}, {0, 5, 4, 0}} {
		if c := h.Peers[i].Counters; c == nil || *c != want {
			t.Errorf("peer %d counters: %+v, want %+v", i, c, want)
		}
	}
	// A hub before 0.2.0 reports no counters.
	old, err := Parse("old", strings.NewReader("listen_port=1\npublic_key=00\nerrno=0\n\n"))
	if err != nil || old.Counters != nil || old.Peers[0].Counters != nil {
		t.Errorf("no counters: %+v, %v", old, err)
	}
	if dump := fmt.Sprintf("%+v %+v %+v %+v", *h, h.Peers, *h.Peers[1].Link, *h.Peers[2].Link); containsSecret(dump) != "" {
		t.Errorf("parsed state holds %s", containsSecret(dump))
	}
}

func containsSecret(s string) string {
	for _, k := range secrets {
		if strings.Contains(s, k) {
			return k
		}
	}
	return ""
}

func TestJSONGolden(t *testing.T) {
	h := parseTestdata(t)
	got, err := JSON([]*Hub{h}, time.Unix(1764540012, 0))
	if err != nil {
		t.Fatal(err)
	}
	if *update {
		if err := os.WriteFile("testdata/status.json", got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile("testdata/status.json")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("JSON differs from testdata/status.json (go test ./hubstate -update to accept):\n%s", got)
	}
	if k := containsSecret(string(got)); k != "" {
		t.Errorf("JSON holds %s", k)
	}
	if empty, _ := JSON(nil, time.Unix(0, 0)); string(empty) != "{\n  \"schema\": 1,\n  \"time\": \"1970-01-01T00:00:00Z\",\n  \"hubs\": []\n}\n" {
		t.Errorf("no hub: %s", empty)
	}
}

func TestParseErrors(t *testing.T) {
	if _, err := Parse("wan1", strings.NewReader("errno=2\n\n")); err == nil || !strings.Contains(err.Error(), "UAPI error 2") {
		t.Errorf("error = %v", err)
	}
	if _, err := Parse("wan1", strings.NewReader("listen_port=1\n")); err == nil || !strings.Contains(err.Error(), "truncated") {
		t.Errorf("error = %v", err)
	}
	// A standard device: no InterGuard keys.
	h, err := Parse("wg0", strings.NewReader("public_key=be92d76b608bf79f11f64f8e384ca5431ac3004d2611f4dd78316c7c7c560325\nerrno=0\n\n"))
	if err != nil || h.InterGuard {
		t.Errorf("standard device: %+v, %v", h, err)
	}
}

func TestVRFFromCgroup(t *testing.T) {
	for cgroup, want := range map[string]string{
		"0::/system.slice/system-interguard.slice/interguard@wan1.service/vrf/vrf-wan1\n": "vrf-wan1",
		"0::/user.slice/user-0.slice/session-3.scope/vrf/wan2\n":                          "wan2",
		"0::/system.slice/interguard@wan1.service\n":                                      "",
		"0::/vrf/\n": "",
	} {
		if got := vrfFromCgroup(cgroup); got != want {
			t.Errorf("vrfFromCgroup(%q) = %q, want %q", cgroup, got, want)
		}
	}
	if got := ProcessVRF(os.Getpid()); got != "" {
		t.Errorf("ProcessVRF(self) = %q, want the default VRF", got)
	}
}

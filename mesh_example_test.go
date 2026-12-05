//go:build !windows

/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package main

// Checks of examples/mesh: the generated files are up to date with gen.sh,
// every hub config is valid, and the 12 tunnels and 24 BGP sessions agree
// from both ends (checked here independently of gen.sh).

import (
	"bufio"
	"bytes"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/gilles67/interguard/config"
)

const meshDir = "examples/mesh"

var (
	meshRouters = []string{"paris", "lyon", "nantes"}
	meshWAN     = map[string][2]string{
		"paris":  {"192.0.2.1", "198.51.100.1"},
		"lyon":   {"192.0.2.2", "198.51.100.2"},
		"nantes": {"192.0.2.3", "198.51.100.3"},
	}
	meshAS = map[string]string{"paris": "65001", "lyon": "65002", "nantes": "65003"}
)

// TestMeshExampleUpToDate runs gen.sh into a temporary directory and
// compares with the committed files.
func TestMeshExampleUpToDate(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not found")
	}
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go not found")
	}
	tmp := t.TempDir()
	igctl := filepath.Join(tmp, "igctl")
	if out, err := exec.Command("go", "build", "-o", igctl, "./cmd/igctl").CombinedOutput(); err != nil {
		t.Fatalf("go build igctl: %v\n%s", err, out)
	}
	gen := filepath.Join(tmp, "gen")
	cmd := exec.Command("bash", filepath.Join(meshDir, "gen.sh"), gen)
	cmd.Env = append(os.Environ(), "IGCTL="+igctl)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("gen.sh: %v\n%s", err, out)
	}
	for _, r := range meshRouters {
		for _, f := range []string{"wan1.conf", "wan2.conf", "wan1.env", "wan2.env", "frr.conf",
			"wan1-unnumbered.conf", "wan2-unnumbered.conf", "frr-unnumbered.conf"} {
			want, err := os.ReadFile(filepath.Join(gen, r, f))
			if err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(filepath.Join(meshDir, r, f))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, want) {
				t.Errorf("%s/%s/%s is not what gen.sh makes: run examples/mesh/gen.sh", meshDir, r, f)
			}
		}
	}
}

type meshHub struct {
	router string
	wan    int // 1 or 2
	cfg    *config.Config
	pub    config.Key
}

func loadMesh(t *testing.T) map[string]*meshHub {
	t.Helper()
	hubs := map[string]*meshHub{}
	for _, r := range meshRouters {
		for w := 1; w <= 2; w++ {
			path := filepath.Join(meshDir, r, "wan"+string(rune('0'+w))+".conf")
			cfg, err := config.Load(path) // what interguard check does, key file included
			if err != nil {
				t.Fatalf("%s: %v", path, err)
			}
			pub, err := cfg.Hub.PrivateKey.PublicKey()
			if err != nil {
				t.Fatal(err)
			}
			hubs[r+string(rune('0'+w))] = &meshHub{r, w, cfg, pub}
		}
	}
	return hubs
}

func TestMeshExampleTunnels(t *testing.T) {
	hubs := loadMesh(t)
	keys := map[config.Key]string{}
	for name, h := range hubs {
		if other, dup := keys[h.pub]; dup {
			t.Errorf("hubs %s and %s share a private key", name, other)
		}
		keys[h.pub] = name
		if h.cfg.Hub.ListenPort != 51820 || h.cfg.Hub.OverlayVRF != "vrf-core" ||
			h.cfg.Hub.Prefix != "w"+string(rune('0'+h.wan))+"-" || len(h.cfg.Peers) != 4 {
			t.Errorf("%s: hub settings %+v, %d peers", name, h.cfg.Hub, len(h.cfg.Peers))
		}
	}

	// Each [Peer] names a remote hub; the remote hub has the matching peer.
	tunnels := 0
	for name, h := range hubs {
		for _, p := range h.cfg.Peers {
			remote := hubs[keys[p.PublicKey]]
			if remote == nil {
				t.Errorf("%s: peer %s has the key of no hub of the mesh", name, p.Name)
				continue
			}
			if remote.router == h.router {
				t.Errorf("%s: peer %s is a hub of the same router", name, p.Name)
			}
			wantIface := remote.router + "-w" + string(rune('0'+remote.wan))
			if p.Interface != wantIface || p.PersistentKeepalive != 10 ||
				p.Endpoint != meshWAN[remote.router][remote.wan-1]+":51820" || len(p.Addresses) != 1 {
				t.Errorf("%s: peer %s: interface %s, keepalive %d, endpoint %s, addresses %v (want %s, 10, the remote WAN address)",
					name, p.Name, p.Interface, p.PersistentKeepalive, p.Endpoint, p.Addresses, wantIface)
				continue
			}
			var back *config.Peer
			for i := range remote.cfg.Peers {
				if remote.cfg.Peers[i].PublicKey == h.pub {
					back = &remote.cfg.Peers[i]
				}
			}
			if back == nil {
				t.Errorf("%s: %s has no peer for this hub", name, keys[remote.pub])
				continue
			}
			a, b := p.Addresses[0], back.Addresses[0]
			if a.Bits() != 31 || b.Bits() != 31 || a.Masked() != b.Masked() || a.Addr() == b.Addr() {
				t.Errorf("%s %s (%v) and %s %s (%v) are not the two ends of one /31", name, p.Name, a, keys[remote.pub], back.Name, b)
			}
			tunnels++
		}
	}
	if tunnels != 24 { // 12 tunnels, seen from both ends
		t.Errorf("%d tunnel ends, want 24", tunnels)
	}
}

// TestMeshExampleFRR checks each frr.conf against the hub configs: one
// neighbor per tunnel, at the other end's address, with the remote AS.
func TestMeshExampleFRR(t *testing.T) {
	hubs := loadMesh(t)
	// Address of every tunnel end -> its router.
	owner := map[netip.Addr]string{}
	for _, h := range hubs {
		for _, p := range h.cfg.Peers {
			owner[p.Addresses[0].Addr()] = h.router
		}
	}
	peerGroupRE := regexp.MustCompile(`^ neighbor (\S+) peer-group (\S+)$`)
	remoteASRE := regexp.MustCompile(`^ neighbor (\S+) remote-as (\d+)$`)
	for _, r := range meshRouters {
		f, err := os.Open(filepath.Join(meshDir, r, "frr.conf"))
		if err != nil {
			t.Fatal(err)
		}
		groupAS := map[string]string{}
		neighbors := map[netip.Addr]string{} // -> peer-group
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			line := sc.Text()
			if m := remoteASRE.FindStringSubmatch(line); m != nil {
				groupAS[m[1]] = m[2]
			}
			if m := peerGroupRE.FindStringSubmatch(line); m != nil {
				neighbors[netip.MustParseAddr(m[1])] = m[2]
			}
		}
		f.Close()

		// The neighbors are exactly the remote ends of this router's tunnels.
		want := map[netip.Addr]string{}
		for _, h := range hubs {
			if h.router != r {
				continue
			}
			for _, p := range h.cfg.Peers {
				pfx := p.Addresses[0]
				other := pfx.Addr().Prev()
				if pfx.Addr().As4()[3]%2 == 0 {
					other = pfx.Addr().Next()
				}
				want[other] = owner[other]
			}
		}
		if len(neighbors) != 8 || len(want) != 8 {
			t.Errorf("%s: %d neighbors, %d tunnels, want 8", r, len(neighbors), len(want))
		}
		for addr, remote := range want {
			group, ok := neighbors[addr]
			if !ok {
				t.Errorf("%s: no BGP neighbor %s (%s)", r, addr, remote)
				continue
			}
			if !strings.HasPrefix(group, strings.ToUpper(remote)+"-") || groupAS[group] != meshAS[remote] {
				t.Errorf("%s: neighbor %s in group %s (AS %s), but it is %s (AS %s)", r, addr, group, groupAS[group], remote, meshAS[remote])
			}
		}
	}
}

// TestMeshExampleUnnumbered checks the BGP unnumbered variant: each
// wanN-unnumbered.conf is wanN.conf without tunnel addresses, and each
// frr-unnumbered.conf has one interface neighbor per tunnel of the router,
// in the peer-group of the router at the other end.
func TestMeshExampleUnnumbered(t *testing.T) {
	hubs := loadMesh(t)
	neighborRE := regexp.MustCompile(`^ neighbor (\S+) interface peer-group (\S+)$`)
	remoteASRE := regexp.MustCompile(`^ neighbor (\S+) remote-as (\d+)$`)
	for _, r := range meshRouters {
		ifaces := map[string]string{} // interface -> remote router
		for w := 1; w <= 2; w++ {
			path := filepath.Join(meshDir, r, "wan"+string(rune('0'+w))+"-unnumbered.conf")
			cfg, err := config.Load(path)
			if err != nil {
				t.Fatalf("%s: %v", path, err)
			}
			numbered := hubs[r+string(rune('0'+w))].cfg
			if cfg.Hub.PrivateKey != numbered.Hub.PrivateKey || cfg.Hub.Prefix != numbered.Hub.Prefix ||
				len(cfg.Peers) != len(numbered.Peers) {
				t.Fatalf("%s differs from wan%d.conf beyond the addresses", path, w)
			}
			for i, p := range cfg.Peers {
				n := numbered.Peers[i]
				if len(p.Addresses) != 0 || p.PublicKey != n.PublicKey || p.Endpoint != n.Endpoint || p.Name != n.Name {
					t.Errorf("%s: peer %s differs from wan%d.conf beyond the addresses", path, p.Name, w)
				}
				remote := strings.Split(p.Interface, "-")[0]
				ifaces[p.Name] = remote
			}
		}

		f, err := os.Open(filepath.Join(meshDir, r, "frr-unnumbered.conf"))
		if err != nil {
			t.Fatal(err)
		}
		groupAS, neighbors := map[string]string{}, map[string]string{}
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			if m := remoteASRE.FindStringSubmatch(sc.Text()); m != nil {
				groupAS[m[1]] = m[2]
			}
			if m := neighborRE.FindStringSubmatch(sc.Text()); m != nil {
				neighbors[m[1]] = m[2]
			}
		}
		f.Close()
		if len(neighbors) != 8 || len(ifaces) != 8 {
			t.Errorf("%s: %d interface neighbors, %d tunnels, want 8", r, len(neighbors), len(ifaces))
		}
		for iface, remote := range ifaces {
			group, ok := neighbors[iface]
			if !ok {
				t.Errorf("%s: no BGP neighbor on %s (%s)", r, iface, remote)
				continue
			}
			if !strings.HasPrefix(group, strings.ToUpper(remote)+"-") || groupAS[group] != meshAS[remote] {
				t.Errorf("%s: neighbor %s in group %s (AS %s), but it is %s (AS %s)", r, iface, group, groupAS[group], remote, meshAS[remote])
			}
		}
	}
}

/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package hub

import (
	"encoding/hex"
	"strings"
	"testing"
	"time"

	"github.com/gilles67/interguard/config"
)

const (
	rlHub = `[Hub]
PrivateKey = rjjnSCfLT/Gz6k1y+hfF1uPCh4PP66c/wcEmsYl8/P8=
ListenPort = 51820
Prefix = w1-
OverlayVRF = vrf-core
`
	rlParis = `
[Peer]
PublicKey = q/fHJtlDQ446VMIOXW1kulWKkJ3Q4ulH05MhdL1Bgvs=
Endpoint = 203.0.113.10:51820
PersistentKeepalive = 25
Interface = paris
Address = 10.255.1.0/31
`
	rlLyon = `
[Peer]
PublicKey = vpLXa2CL958R9k+OOEylQxrDAE0mEfTdeDFsfHxWAyU=
Endpoint = 198.51.100.20:51820
PersistentKeepalive = 25
Interface = lyon
Address = 10.255.1.2/31, fe80::1/64
`
	parisHex = "abf7c726d943438e3a54c20e5d6d64ba558a909dd0e2e947d3932174bd4182fb"
	lyonHex  = "be92d76b608bf79f11f64f8e384ca5431ac3004d2611f4dd78316c7c7c560325"
	niceKey  = "0hiBD+5/b2bo+rXTT9i+zBJO43z9f+kps7/YxmICPW4="
	niceHex  = "d218810fee7f6f66e8fab5d34fd8becc124ee37cfd7fe929b3bfd8c662023d6e"
	pskB64   = "bQqnYKmR7kavybfs3lXxtNSENtnfQGAVJEE3WZ/GyYw="
	pskHex   = "6d0aa760a991ee46afc9b7ecde55f1b4d48436d9df406015244137599fc6c98c"
)

func rlConfig(t *testing.T, s string) *config.Config {
	t.Helper()
	cfg, err := config.Parse(strings.NewReader(s), "test.conf")
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// runningAs is the running state of a hub started from cfg and never
// changed live.
func runningAs(cfg *config.Config) *runningState {
	rs := &runningState{fwmark: cfg.Hub.FwMark, overlayVRF: cfg.Hub.OverlayVRF, peers: map[config.Key]peerState{}}
	for i := range cfg.Peers {
		rs.peers[cfg.Peers[i].PublicKey] = stateOf(&cfg.Peers[i])
	}
	return rs
}

// planText renders a plan as "desc\nuapi" blocks, for comparison.
func planText(p *reloadPlan) string {
	var b strings.Builder
	for _, a := range p.actions {
		b.WriteString("# " + a.String() + "\n" + a.uapi)
	}
	return b.String()
}

func mustPlan(t *testing.T, old, new *config.Config, run *runningState) *reloadPlan {
	t.Helper()
	return planReload(old, new, run)
}

func checkPlan(t *testing.T, oldText, newText, want string) *reloadPlan {
	t.Helper()
	old, new := rlConfig(t, oldText), rlConfig(t, newText)
	p := mustPlan(t, old, new, runningAs(old))
	if got := planText(p); got != want {
		t.Errorf("plan:\n%s\nwant:\n%s", got, want)
	}
	return p
}

func TestReloadNothingChanged(t *testing.T) {
	// Comments, order of peers and of addresses do not matter.
	p := checkPlan(t, rlHub+rlParis+rlLyon,
		"# edited\n"+rlHub+strings.Replace(rlLyon, "10.255.1.2/31, fe80::1/64", "fe80::1/64, 10.255.1.2/31", 1)+rlParis, "")
	if p.untouched != 2 || p.summary() != "no change (2 peers untouched)" {
		t.Errorf("untouched %d, summary %q", p.untouched, p.summary())
	}
}

func TestReloadPeerRemovedAndAdded(t *testing.T) {
	checkPlan(t, rlHub+rlParis+rlLyon, rlHub+rlParis, `# peer removed interface=w1-lyon peer=vpLXa2CL reason="removed from the config file"
public_key=`+lyonHex+`
remove=true
`)
	p := checkPlan(t, rlHub+rlParis, rlHub+rlParis+rlLyon, `# peer added interface=w1-lyon peer=vpLXa2CL
public_key=`+lyonHex+`
endpoint=198.51.100.20:51820
persistent_keepalive_interval=25
dead_timeout=80
mtu=1420
address=10.255.1.2/31
address=fe80::1/64
interface_name=lyon
`)
	if p.summary() != "1 added; 1 peer untouched" {
		t.Errorf("summary %q", p.summary())
	}
}

func TestReloadPeerChanged(t *testing.T) {
	changed := strings.NewReplacer(
		"Endpoint = 198.51.100.20:51820", "Endpoint = 198.51.100.21:51820\nPresharedKey = "+pskB64+"\nMTU = 1380\nVRF = off",
		"PersistentKeepalive = 25", "PersistentKeepalive = 10\nDeadTimeout = 60",
		"Address = 10.255.1.2/31, fe80::1/64", "Address = 10.255.1.4/31\nAddress = fe80::1/64",
	).Replace(rlLyon)
	p := checkPlan(t, rlHub+rlParis+rlLyon, rlHub+rlParis+changed,
		`# peer changed interface=w1-lyon peer=vpLXa2CL changed="Endpoint, PresharedKey, PersistentKeepalive, DeadTimeout, MTU, Address, VRF"
public_key=`+lyonHex+`
endpoint=198.51.100.21:51820
preshared_key=`+pskHex+`
persistent_keepalive_interval=10
dead_timeout=60
mtu=1380
replace_addresses=true
address=10.255.1.4/31
address=fe80::1/64
vrf=off
`)
	if p.untouched != 1 || p.summary() != "1 changed; 1 peer untouched" {
		t.Errorf("untouched %d, summary %q", p.untouched, p.summary())
	}

	// And back: the preshared key is cleared with zeros, VRF inherits again.
	checkPlan(t, rlHub+changed, rlHub+rlLyon, `# peer changed interface=w1-lyon peer=vpLXa2CL changed="Endpoint, PresharedKey, PersistentKeepalive, DeadTimeout, MTU, Address, VRF"
public_key=`+lyonHex+`
endpoint=198.51.100.20:51820
preshared_key=`+strings.Repeat("0", 64)+`
persistent_keepalive_interval=25
dead_timeout=80
mtu=1420
replace_addresses=true
address=10.255.1.2/31
address=fe80::1/64
vrf=
`)

	// To another VRF: the VRF is checked before the reload.
	p = checkPlan(t, rlHub+rlLyon, rlHub+rlLyon+"VRF = vrf-other\n", `# peer changed interface=w1-lyon peer=vpLXa2CL changed=VRF
public_key=`+lyonHex+`
vrf=vrf-other
`)
	if v := p.actions[0].vrfs; len(v) != 1 || v[0] != "vrf-other" {
		t.Errorf("VRFs to check: %q", v)
	}
}

func TestReloadEndpointRemoved(t *testing.T) {
	// UAPI cannot clear an endpoint: logged, nothing sent.
	p := checkPlan(t, rlHub+rlLyon, rlHub+strings.Replace(rlLyon, "Endpoint = 198.51.100.20:51820\n", "", 1),
		"# peer changed interface=w1-lyon peer=vpLXa2CL changed=Endpoint note=\"Endpoint removed: the last endpoint is kept until a restart\"\n")
	if p.actions[0].uapi != "" {
		t.Errorf("UAPI lines: %q", p.actions[0].uapi)
	}
}

func TestReloadRecreated(t *testing.T) {
	// Same key, new interface name: remove and add.
	p := checkPlan(t, rlHub+rlLyon, rlHub+strings.Replace(rlLyon, "Interface = lyon", "Interface = lyon2", 1),
		`# interface recreated, peer removed interface=w1-lyon peer=vpLXa2CL from=w1-lyon to=w1-lyon2
public_key=`+lyonHex+`
remove=true
# interface recreated, peer added interface=w1-lyon2 peer=vpLXa2CL from=w1-lyon to=w1-lyon2
public_key=`+lyonHex+`
endpoint=198.51.100.20:51820
persistent_keepalive_interval=25
dead_timeout=80
mtu=1420
address=10.255.1.2/31
address=fe80::1/64
interface_name=lyon2
`)
	if p.actions[0].removes != "w1-lyon" || p.actions[1].creates != "w1-lyon2" || p.summary() != "1 recreated; 0 peers untouched" {
		t.Errorf("removes %q, creates %q, summary %q", p.actions[0].removes, p.actions[1].creates, p.summary())
	}

	// Same interface name, new key: the old peer goes, the new one comes.
	p = checkPlan(t, rlHub+rlLyon, rlHub+strings.Replace(rlLyon, "vpLXa2CL958R9k+OOEylQxrDAE0mEfTdeDFsfHxWAyU=", niceKey, 1),
		`# peer removed interface=w1-lyon peer=vpLXa2CL reason="removed from the config file"
public_key=`+lyonHex+`
remove=true
# peer added interface=w1-lyon peer=0hiBD+5/
public_key=`+niceHex+`
endpoint=198.51.100.20:51820
persistent_keepalive_interval=25
dead_timeout=80
mtu=1420
address=10.255.1.2/31
address=fe80::1/64
interface_name=lyon
`)
	// The name is freed by the removal, so it need not be free beforehand.
	if p.actions[0].removes != "w1-lyon" || p.actions[1].creates != "w1-lyon" {
		t.Errorf("removes %q, creates %q", p.actions[0].removes, p.actions[1].creates)
	}
}

func TestReloadHubSettings(t *testing.T) {
	p := checkPlan(t, rlHub+rlParis+rlLyon+"VRF = vrf-own\n",
		strings.Replace(rlHub, "OverlayVRF = vrf-core", "OverlayVRF = vrf-new\nFwMark = 0x10", 1)+rlParis+rlLyon+"VRF = vrf-own\n",
		`# FwMark changed from=0 to=16
fwmark=16
# OverlayVRF changed, inherited interfaces move from=vrf-core to=vrf-new
overlay_vrf=vrf-new
`)
	if p.untouched != 2 || p.actions[1].vrfs[0] != "vrf-new" {
		t.Errorf("untouched %d, VRFs %q", p.untouched, p.actions[1].vrfs)
	}
	checkPlan(t, rlHub+rlParis, strings.Replace(rlHub, "OverlayVRF = vrf-core\n", "", 1)+rlParis,
		"# OverlayVRF changed, inherited interfaces move from=vrf-core to=none\noverlay_vrf=\n")
}

func TestReloadOrder(t *testing.T) {
	// Removals, then hub settings, then changes, then additions.
	old := rlHub + rlParis + rlLyon
	new := strings.Replace(rlHub, "vrf-core", "vrf-new", 1) +
		strings.Replace(rlParis, "Address = 10.255.1.0/31", "Address = 10.255.1.8/31", 1) +
		strings.Replace(rlLyon, "vpLXa2CL958R9k+OOEylQxrDAE0mEfTdeDFsfHxWAyU=", niceKey, 1)
	p := checkPlan(t, old, new, `# peer removed interface=w1-lyon peer=vpLXa2CL reason="removed from the config file"
public_key=`+lyonHex+`
remove=true
# OverlayVRF changed, inherited interfaces move from=vrf-core to=vrf-new
overlay_vrf=vrf-new
# peer changed interface=w1-paris peer=q/fHJtlD changed=Address
public_key=`+parisHex+`
replace_addresses=true
address=10.255.1.8/31
# peer added interface=w1-lyon peer=0hiBD+5/
public_key=`+niceHex+`
endpoint=198.51.100.20:51820
persistent_keepalive_interval=25
dead_timeout=80
mtu=1420
address=10.255.1.2/31
address=fe80::1/64
interface_name=lyon
`)
	if p.summary() != "1 added, 1 removed, 1 changed, 1 hub settings changed; 0 peers untouched" {
		t.Errorf("summary %q", p.summary())
	}
}

func TestReloadRestoresLiveChanges(t *testing.T) {
	cfg := rlConfig(t, rlHub+rlParis+rlLyon)
	run := runningAs(cfg)
	var parisKey, lyonKey, niceK config.Key
	parisKey, _ = config.ParseKey("q/fHJtlDQ446VMIOXW1kulWKkJ3Q4ulH05MhdL1Bgvs=")
	lyonKey, _ = config.ParseKey("vpLXa2CL958R9k+OOEylQxrDAE0mEfTdeDFsfHxWAyU=")
	niceK, _ = config.ParseKey(niceKey)

	// Changed live: paris's MTU and VRF; lyon removed; nice added; the
	// overlay VRF. A roamed endpoint is not visible here: it is never
	// compared with the running state.
	paris := run.peers[parisKey]
	paris.mtu, paris.vrf = 1300, "off"
	run.peers[parisKey] = paris
	delete(run.peers, lyonKey)
	run.peers[niceK] = peerState{name: "nice", mtu: 1420}
	run.overlayVRF = "vrf-live"

	p := mustPlan(t, cfg, cfg, run)
	want := `# peer removed interface=w1-nice peer=0hiBD+5/ reason="added outside the config file"
public_key=` + niceHex + `
remove=true
# OverlayVRF changed, inherited interfaces move from=vrf-live to=vrf-core
overlay_vrf=vrf-core
# peer changed interface=w1-paris peer=q/fHJtlD restored="MTU, VRF" reason="changed outside the config file"
public_key=` + parisHex + `
mtu=1420
vrf=
# peer added interface=w1-lyon peer=vpLXa2CL reason="removed outside the config file"
public_key=` + lyonHex + `
endpoint=198.51.100.20:51820
persistent_keepalive_interval=25
dead_timeout=80
mtu=1420
address=10.255.1.2/31
address=fe80::1/64
interface_name=lyon
`
	if got := planText(p); got != want {
		t.Errorf("plan:\n%s\nwant:\n%s", got, want)
	}

	// A field changed both live and in the file counts as changed.
	new := rlConfig(t, rlHub+strings.Replace(rlParis, "Interface = paris", "Interface = paris\nMTU = 1280", 1)+rlLyon)
	run = runningAs(cfg)
	paris = run.peers[parisKey]
	paris.mtu, paris.keepalive = 1300, 5
	run.peers[parisKey] = paris
	p = mustPlan(t, cfg, new, run)
	if got := p.actions[0].String(); got != `peer changed interface=w1-paris peer=q/fHJtlD changed=MTU restored=PersistentKeepalive reason="changed outside the config file"` {
		t.Errorf("desc %q", got)
	}
}

func TestReloadFixedFields(t *testing.T) {
	old := rlConfig(t, rlHub+rlParis)
	if got := fixedFieldsChanged(old, rlConfig(t, rlHub+rlParis)); len(got) != 0 {
		t.Errorf("unchanged: %q", got)
	}
	new := rlConfig(t, strings.NewReplacer("ListenPort = 51820", "ListenPort = 51821", "Prefix = w1-", "Prefix = w9-",
		"rjjnSCfLT/Gz6k1y+hfF1uPCh4PP66c/wcEmsYl8/P8=", "2DFRstD/hhqN6oh07oAI+0803MWyCZzb32PkWCTH2Hw=").Replace(rlHub)+rlParis)
	if got := strings.Join(fixedFieldsChanged(old, new), ", "); got != "PrivateKey, ListenPort, Prefix" {
		t.Errorf("got %q", got)
	}
}

func TestReloadHostEndpoint(t *testing.T) {
	// A host name is never resolved by the plan: the resolver sets it after
	// the reload, so a DNS problem never fails a reload.
	host := strings.Replace(rlParis, "203.0.113.10:51820", "vpn.example.com:51820", 1)
	p := checkPlan(t, rlHub+rlParis, rlHub+host, "# peer changed interface=w1-paris peer=q/fHJtlD changed=Endpoint note=\"Endpoint resolved after the reload\"\n")
	if p.actions[0].uapi != "" {
		t.Errorf("UAPI lines: %q", p.actions[0].uapi)
	}
	// Back to an address: set by the plan.
	checkPlan(t, rlHub+host, rlHub+rlParis, "# peer changed interface=w1-paris peer=q/fHJtlD changed=Endpoint\npublic_key="+parisHex+"\nendpoint=203.0.113.10:51820\n")
	// A new peer with a host name: created without endpoint.
	p = checkPlan(t, rlHub+rlLyon, rlHub+rlLyon+host, `# peer added interface=w1-paris peer=q/fHJtlD
public_key=`+parisHex+`
persistent_keepalive_interval=25
dead_timeout=80
mtu=1420
address=10.255.1.0/31
interface_name=paris
`)
	if p.actions[0].key.String() != "q/fHJtlDQ446VMIOXW1kulWKkJ3Q4ulH05MhdL1Bgvs=" {
		t.Errorf("added key %v", p.actions[0].key)
	}
}

func TestParseRunning(t *testing.T) {
	get := `private_key=ae38e74827cb4ff1b3ea4d72fa17c5d6e3c28783cfeba73fc1c126b1897cfcff
listen_port=51820
fwmark=16
prefix=w1-
overlay_vrf=vrf-core
public_key=` + parisHex + `
preshared_key=` + pskHex + `
protocol_version=1
endpoint=203.0.113.99:4242
last_handshake_time_sec=0
persistent_keepalive_interval=25
interface_name=w1-paris
carrier=up
carrier_reason=handshake completed
mtu=1380
address=fe80::1/64
address=10.255.1.0/31
vrf=vrf-core
vrf_inherited=true
dead_timeout=80
public_key=` + lyonHex + `
preshared_key=` + strings.Repeat("0", 64) + `
persistent_keepalive_interval=0
interface_name=w1-lyon
mtu=1420
vrf=
vrf_inherited=false
dead_timeout=0
errno=0
`
	rs, err := parseRunning(get)
	if err != nil {
		t.Fatal(err)
	}
	if rs.fwmark != 16 || rs.overlayVRF != "vrf-core" || len(rs.peers) != 2 {
		t.Fatalf("got %+v", rs)
	}
	var k config.Key
	b, _ := hex.DecodeString(parisHex)
	copy(k[:], b)
	p := rs.peers[k]
	psk, _ := config.ParseSecretKey(pskB64)
	if p.psk != psk || p.keepalive != 25 || p.deadTimeout != 80*time.Second || p.name != "paris" || p.mtu != 1380 ||
		p.vrf != "" || len(p.addrs) != 2 || p.addrs[0].String() != "10.255.1.0/31" {
		t.Errorf("paris: %+v", p)
	}
	b, _ = hex.DecodeString(lyonHex)
	copy(k[:], b)
	if p := rs.peers[k]; p.vrf != "off" || p.name != "lyon" || !p.psk.IsZero() {
		t.Errorf("lyon: %+v", p)
	}
}

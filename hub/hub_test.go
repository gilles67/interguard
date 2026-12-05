/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package hub

import (
	"errors"
	"net"
	"strings"
	"testing"

	"github.com/gilles67/interguard/config"
)

const testConfig = `
[Hub]
PrivateKey = rjjnSCfLT/Gz6k1y+hfF1uPCh4PP66c/wcEmsYl8/P8=
ListenPort = 51820
FwMark = 0x10
Prefix = w1-
OverlayVRF = vrf-core

[Peer]
PublicKey = q/fHJtlDQ446VMIOXW1kulWKkJ3Q4ulH05MhdL1Bgvs=
PresharedKey = bQqnYKmR7kavybfs3lXxtNSENtnfQGAVJEE3WZ/GyYw=
Endpoint = vpn.example.com:51820
PersistentKeepalive = 25
Interface = paris
Address = 169.254.10.1/30, fe80::1/64
MTU = 1380

[Peer]
PublicKey = vpLXa2CL958R9k+OOEylQxrDAE0mEfTdeDFsfHxWAyU=
Endpoint = [2001:db8::1]:51821
Interface = lyon
VRF = vrf-other

[Peer]
PublicKey = 0hiBD+5/b2bo+rXTT9i+zBJO43z9f+kps7/YxmICPW4=
Interface = nice
VRF = off
`

// fakeResolve resolves every name to 203.0.113.10, in the 16-byte form
// returned by the real resolver.
func fakeResolve(network, address string) (*net.UDPAddr, error) {
	host, _, _ := net.SplitHostPort(address)
	if host == "unknown.example.com" {
		return nil, errors.New("no such host")
	}
	return &net.UDPAddr{IP: net.ParseIP("203.0.113.10"), Port: 51820}, nil
}

func TestUAPIConfig(t *testing.T) {
	cfg, err := config.Parse(strings.NewReader(testConfig), "test.conf")
	if err != nil {
		t.Fatal(err)
	}
	got, err := uapiConfig(cfg, fakeResolve)
	if err != nil {
		t.Fatal(err)
	}
	want := `private_key=ae38e74827cb4ff1b3ea4d72fa17c5d6e3c28783cfeba73fc1c126b1897cfcff
listen_port=51820
fwmark=16
replace_peers=true
prefix=w1-
overlay_vrf=vrf-core
public_key=abf7c726d943438e3a54c20e5d6d64ba558a909dd0e2e947d3932174bd4182fb
preshared_key=6d0aa760a991ee46afc9b7ecde55f1b4d48436d9df406015244137599fc6c98c
endpoint=203.0.113.10:51820
persistent_keepalive_interval=25
dead_timeout=80
mtu=1380
address=169.254.10.1/30
address=fe80::1/64
interface_name=paris
public_key=be92d76b608bf79f11f64f8e384ca5431ac3004d2611f4dd78316c7c7c560325
endpoint=[2001:db8::1]:51821
persistent_keepalive_interval=0
dead_timeout=0
mtu=1420
vrf=vrf-other
interface_name=lyon
public_key=d218810fee7f6f66e8fab5d34fd8becc124ee37cfd7fe929b3bfd8c662023d6e
persistent_keepalive_interval=0
dead_timeout=0
mtu=1420
vrf=off
interface_name=nice
`
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestUAPIConfigUnresolvable(t *testing.T) {
	cfg, err := config.Parse(strings.NewReader(strings.Replace(testConfig, "vpn.example.com", "unknown.example.com", 1)), "test.conf")
	if err != nil {
		t.Fatal(err)
	}
	_, err = uapiConfig(cfg, fakeResolve)
	if err == nil || !strings.Contains(err.Error(), "interface w1-paris: unable to resolve endpoint unknown.example.com:51820") {
		t.Errorf("error = %v", err)
	}
}

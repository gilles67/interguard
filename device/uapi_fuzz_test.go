/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package device

// Fuzz target of the UAPI set=1 parser, InterGuard keys included. Run it with
//
//	go test -run '^$' -fuzz '^FuzzIpcSet$' -fuzztime 30s ./device
//
// (docs/testing.md, "Fuzzing").

import (
	"bytes"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/gilles67/interguard/conn"
)

// FuzzIpcSet sends a set=1 body to a device with the fake interface manager
// and checks it never panics and that get=1 still prints the whole state.
func FuzzIpcSet(f *testing.F) {
	k1, k2 := hex.EncodeToString(ifTestKey1[:]), hex.EncodeToString(ifTestKey2[:])
	priv := "a8dd8a7be2b2e0d5c1e5b77d5f4d7a8f8a2a6a8e6b1a2c3d4e5f60718293a4b5"
	for _, s := range []string{
		"",
		"private_key=" + priv + "\nlisten_port=0\nfwmark=0\nreplace_peers=true\n",
		"prefix=w1-\noverlay_vrf=vrf-core\npublic_key=" + k1 + "\nmtu=1380\naddress=169.254.10.1/30\naddress=fe80::1/64\n" +
			"dead_timeout=80\ninterface_name=paris\npublic_key=" + k2 + "\nvrf=off\ninterface_name=lyon\n",
		"public_key=" + k1 + "\ninterface_name=paris\npublic_key=" + k1 + "\nreplace_addresses=true\naddress=10.0.0.1/31\nvrf=x\nvrf=\nmtu=9000\n",
		"public_key=" + k1 + "\nupdate_only=true\ninterface_name=paris\nremove=true\n",
		"public_key=" + k1 + "\npreshared_key=" + priv + "\nendpoint=[2001:db8::1]:51820\npersistent_keepalive_interval=25\n" +
			"replace_allowed_ips=true\nallowed_ip=0.0.0.0/0\nprotocol_version=1\ninterface_name=a\n",
		"prefix=a/b\nprefix=" + strings.Repeat("x", 15) + "\npublic_key=" + k1 + "\ninterface_name=" + strings.Repeat("y", 16) + "\n",
		"public_key=" + k1 + "\nmtu=67\naddress=0.0.0.0/0\naddress=fe80::1%eth0/64\ndead_timeout=-1\nvrf=OFF\ninterface_name=\n",
		"overlay_vrf=off\npublic_key=" + priv + "\ninterface_name=self\n",
	} {
		f.Add([]byte(s))
	}

	f.Fuzz(func(t *testing.T, data []byte) {
		dev := NewDevice(nil, conn.NewDefaultBind(), NewLogger(LogLevelSilent, ""))
		defer dev.Close()
		fl := newFakeLinks()
		fl.missingVRFs["vrf-gone"] = true
		dev.SetInterfaceManager(fl)

		_ = dev.IpcSet(string(data)) // errors are fine; the state must stay printable
		get, err := dev.IpcGet()
		if err != nil {
			t.Fatalf("get=1 fails after set=1 %q: %v", data, err)
		}
		for _, line := range strings.Split(strings.TrimSuffix(get, "\n"), "\n") {
			k, _, ok := strings.Cut(line, "=")
			if !ok || k == "" || strings.ContainsAny(k, " \t") {
				t.Fatalf("get=1 prints %q after set=1 %q:\n%s", line, data, get)
			}
		}
		// Each peer is printed once.
		seen := map[string]bool{}
		for _, line := range strings.Split(get, "\n") {
			if v, ok := strings.CutPrefix(line, "public_key="); ok {
				if seen[v] {
					t.Fatalf("peer %s printed twice:\n%s", v, get)
				}
				seen[v] = true
			}
		}
		if bytes.Contains([]byte(get), []byte("\n\n")) {
			t.Fatalf("blank line inside get=1:\n%s", get)
		}
	})
}

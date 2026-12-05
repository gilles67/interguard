/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package hub

import (
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gilles67/interguard/device"
	"github.com/gilles67/interguard/iglog"
)

func prefixes(s ...string) []netip.Prefix {
	var out []netip.Prefix
	for _, p := range s {
		out = append(out, netip.MustParsePrefix(p))
	}
	return out
}

// TestPlanRepair: what is restored and what is respected, for each kind of
// outside change.
func TestPlanRepair(t *testing.T) {
	want := device.LinkConfig{MTU: 1420, Addresses: prefixes("10.255.1.0/31", "fe80::1/64"), VRF: "vrf-core"}
	ok := observed{exists: true, index: 7, up: true, mtu: 1420, master: "vrf-core", vrfExists: true,
		addrs: prefixes("10.255.1.0/31", "fe80::1/64")}
	with := func(f func(o *observed)) observed {
		o := ok
		o.addrs = slices.Clone(ok.addrs)
		f(&o)
		return o
	}
	missing := device.LinkStatus{VRFMissing: "vrf-core"}
	for _, tc := range []struct {
		name      string
		st        device.LinkStatus
		obs       observed
		recreate  bool
		configure bool
		del       []netip.Prefix
		adminDown bool
		restored  string
		found     string
	}{
		{name: "as wanted", obs: ok},
		{name: "kernel link-local kept", obs: with(func(o *observed) { o.addrs = append(o.addrs, prefixes("fe80::1234/64")...) })},
		{name: "deleted", obs: observed{vrfExists: true}, recreate: true, restored: "interface", found: "interface deleted"},
		{name: "address removed", obs: with(func(o *observed) { o.addrs = o.addrs[1:] }),
			configure: true, restored: "address", found: "address 10.255.1.0/31 missing"},
		{name: "address added", obs: with(func(o *observed) { o.addrs = append(o.addrs, prefixes("192.0.2.1/24")...) }),
			del: prefixes("192.0.2.1/24"), restored: "address", found: "address 192.0.2.1/24 added"},
		{name: "address replaced, mtu", obs: with(func(o *observed) { o.addrs[0] = netip.MustParsePrefix("10.9.9.9/31"); o.mtu = 1500 }),
			configure: true, del: prefixes("10.9.9.9/31"), restored: "mtu,address",
			found: "mtu 1500, address 10.255.1.0/31 missing, address 10.9.9.9/31 added"},
		{name: "out of its VRF", obs: with(func(o *observed) { o.master = "" }), configure: true, restored: "vrf", found: "vrf none"},
		{name: "in another VRF", obs: with(func(o *observed) { o.master = "vrf-other" }), configure: true, restored: "vrf", found: "vrf vrf-other"},
		{name: "down by hand", obs: with(func(o *observed) { o.up = false; o.addrs = o.addrs[:1] }), adminDown: true},
		{name: "down by hand, mtu changed", obs: with(func(o *observed) { o.up = false; o.mtu = 9000 }),
			configure: true, adminDown: true, restored: "mtu", found: "mtu 9000"},
		{name: "still down", st: device.LinkStatus{AdminDown: true}, obs: with(func(o *observed) { o.up = false }), adminDown: true},
		{name: "up again by hand", st: device.LinkStatus{AdminDown: true}, obs: ok},
		{name: "VRF deleted", obs: with(func(o *observed) { o.master = ""; o.vrfExists = false }), configure: true},
		{name: "VRF still missing", st: missing, obs: with(func(o *observed) { o.up = false; o.master = ""; o.vrfExists = false; o.addrs = nil })},
		{name: "VRF missing, brought up by hand", st: missing,
			obs: with(func(o *observed) {
				o.master = ""
				o.vrfExists = false
				o.addrs = prefixes("10.255.1.0/31", "fe80::99/64")
			}),
			configure: true, restored: "down,address", found: "up while VRF vrf-core is missing, address 10.255.1.0/31"},
		{name: "VRF back", st: missing, obs: with(func(o *observed) { o.up = false; o.master = ""; o.addrs = nil }), configure: true},
		{name: "deleted while VRF missing", st: missing, obs: observed{}, recreate: true, restored: "interface", found: "interface deleted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := planRepair(want, tc.st, tc.obs)
			if p.recreate != tc.recreate || p.configure != tc.configure || !slices.Equal(p.delAddrs, tc.del) || p.adminDown != tc.adminDown ||
				strings.Join(p.restored, ",") != tc.restored || strings.Join(p.found, ", ") != tc.found {
				t.Errorf("plan: recreate %v configure %v del %v adminDown %v restored %q found %q\n"+
					"want: recreate %v configure %v del %v adminDown %v restored %q found %q",
					p.recreate, p.configure, p.delAddrs, p.adminDown, strings.Join(p.restored, ","), strings.Join(p.found, ", "),
					tc.recreate, tc.configure, tc.del, tc.adminDown, tc.restored, tc.found)
			}
		})
	}

	// Without VRF, any master is wrong.
	p := planRepair(device.LinkConfig{MTU: 1420}, device.LinkStatus{}, observed{exists: true, up: true, mtu: 1420, master: "vrf-x", vrfExists: true})
	if !p.configure || strings.Join(p.restored, ",") != "vrf" {
		t.Errorf("no VRF wanted: %+v", p)
	}
}

// fakeRepair records what the restorer asks for.
type fakeRepair struct {
	st    device.LinkStatus
	calls []string
	err   error
	// onConfigure sets the VRF status as the device would.
	vrfMissing string
}

func (f *fakeRepair) status() device.LinkStatus { return f.st }
func (f *fakeRepair) configure() error {
	f.calls = append(f.calls, "configure")
	f.st.VRFMissing = f.vrfMissing
	return f.err
}
func (f *fakeRepair) recreate() error {
	f.calls = append(f.calls, "recreate")
	f.st.AdminDown = false
	return f.err
}
func (f *fakeRepair) delAddrs(a []netip.Prefix) error {
	f.calls = append(f.calls, fmt.Sprint("del ", a))
	return nil
}
func (f *fakeRepair) countRestore()       { f.calls = append(f.calls, "count") }
func (f *fakeRepair) setAdminDown(b bool) { f.st.AdminDown = b }

func (f *fakeRepair) take() []string {
	c := f.calls
	f.calls = nil
	return c
}

func TestRestorerLogs(t *testing.T) {
	logs := &logBuf{}
	rs := newRestorer("wan1", iglog.New(logs, iglog.LevelInfo, "wan1"))
	want := device.LinkConfig{MTU: 1420, Addresses: prefixes("10.255.1.0/31"), VRF: "vrf-core"}
	good := observed{exists: true, up: true, mtu: 1420, master: "vrf-core", vrfExists: true, addrs: prefixes("10.255.1.0/31")}
	now := time.Unix(1764540000, 0)
	f := &fakeRepair{}

	step := func(obs observed, calls ...string) {
		t.Helper()
		rs.step("w1-paris", want, obs, now, f)
		if got := f.take(); !slices.Equal(got, calls) {
			t.Errorf("calls %q, want %q", got, calls)
		}
	}
	expectLog := func(want ...string) {
		t.Helper()
		got := logs.take()
		if !slices.Equal(got, want) {
			t.Errorf("logs:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}

	step(good)
	expectLog()

	bad := good
	bad.mtu, bad.addrs = 1500, prefixes("10.255.1.0/31", "192.0.2.1/24")
	step(bad, "configure", "del [192.0.2.1/24]", "count")
	expectLog(`INFO: interface restored hub=wan1 interface=w1-paris restored=mtu,address found="mtu 1500, address 192.0.2.1/24 added"`)

	step(observed{vrfExists: true}, "recreate", "count")
	expectLog(`INFO: interface restored hub=wan1 interface=w1-paris restored=interface found="interface deleted"`)

	down := good
	down.up = false
	step(down)
	expectLog(`WARNING: interface set down by hand: left down hub=wan1 interface=w1-paris hint="igctl peer set wan1 --interface w1-paris --up, a reload or a restart brings it up"`)
	step(down)
	expectLog()
	step(good)
	expectLog(`INFO: interface up again hub=wan1 interface=w1-paris`)

	// The VRF is deleted, then created again.
	gone := good
	gone.master, gone.vrfExists = "", false
	f.vrfMissing = "vrf-core"
	step(gone, "configure")
	expectLog(`WARNING: VRF missing: interface kept down hub=wan1 interface=w1-paris vrf=vrf-core`)
	gone.up, gone.addrs = false, nil
	step(gone)
	expectLog()
	f.vrfMissing = ""
	back := gone
	back.vrfExists = true
	step(back, "configure")
	expectLog(`INFO: VRF present: interface enslaved and up hub=wan1 interface=w1-paris vrf=vrf-core`)

	// A failed restore is logged and not counted.
	f.err = fmt.Errorf("no luck")
	step(bad, "configure")
	expectLog(`ERROR: interface restore failed hub=wan1 interface=w1-paris restored=mtu,address found="mtu 1500, address 192.0.2.1/24 added" error="no luck"`)
	f.err = nil
}

// TestRestorerFight: after 5 restores in 60 s, the 6th is refused, an
// error is logged, and restores resume after 5 minutes.
func TestRestorerFight(t *testing.T) {
	logs := &logBuf{}
	rs := newRestorer("wan1", iglog.New(logs, iglog.LevelInfo, "wan1"))
	want := device.LinkConfig{MTU: 1420}
	bad := observed{exists: true, up: true, mtu: 1500, vrfExists: true}
	f := &fakeRepair{}
	start := time.Unix(1764540000, 0)

	for i := 0; i < restoreLimit; i++ {
		if next := rs.step("w1-paris", want, bad, start.Add(time.Duration(i)*10*time.Second), f); !next.IsZero() {
			t.Fatalf("restore %d: held until %v", i+1, next)
		}
	}
	if got := f.take(); len(got) != 2*restoreLimit {
		t.Fatalf("calls %q", got)
	}
	logs.take()

	at := start.Add(50 * time.Second)
	next := rs.step("w1-paris", want, bad, at, f)
	if got := f.take(); len(got) != 0 {
		t.Errorf("6th restore ran: %q", got)
	}
	if !next.Equal(at.Add(restoreHold)) {
		t.Errorf("held until %v, want %v", next, at.Add(restoreHold))
	}
	if got := logs.take(); len(got) != 1 || !strings.HasPrefix(got[0], `ERROR: interface keeps changing: restores stopped hub=wan1 interface=w1-paris restores="more than 5 in 1m0s" retry=5m0s cause="another program probably manages it`) {
		t.Errorf("logs %q", got)
	}

	// Held: nothing, silently.
	rs.step("w1-paris", want, bad, at.Add(4*time.Minute), f)
	if got := f.take(); len(got) != 0 || len(logs.take()) != 0 {
		t.Errorf("restore while held: %q", got)
	}
	// Admin down is still followed while held.
	down := bad
	down.up = false
	rs.step("w1-paris", want, down, at.Add(4*time.Minute), f)
	if !f.st.AdminDown {
		t.Error("admin down not recorded while held")
	}
	logs.take()

	// After the hold.
	if next := rs.step("w1-paris", want, bad, at.Add(restoreHold), f); !next.IsZero() {
		t.Errorf("still held: %v", next)
	}
	if got := f.take(); !slices.Equal(got, []string{"configure", "count"}) {
		t.Errorf("calls %q", got)
	}
	got := logs.take()
	if len(got) != 3 || got[0] != "INFO: interface restores resumed hub=wan1 interface=w1-paris" {
		t.Errorf("logs %q", got)
	}

	// Restores spread out over time are never held.
	rs2 := newRestorer("wan1", iglog.New(logs, iglog.LevelInfo, "wan1"))
	for i := 0; i < 20; i++ {
		if next := rs2.step("w1-lyon", want, bad, start.Add(time.Duration(i)*13*time.Second), f); !next.IsZero() {
			t.Fatalf("restore %d held", i+1)
		}
	}
}

// TestRestorerPrune: interfaces no longer seen are forgotten.
func TestRestorerPrune(t *testing.T) {
	rs := newRestorer("wan1", iglog.New(&logBuf{}, iglog.LevelInfo, "wan1"))
	rs.step("w1-paris", device.LinkConfig{MTU: 1420}, observed{exists: true, up: true, mtu: 1420, vrfExists: true}, time.Now(), &fakeRepair{})
	rs.prune()
	if rs.links["w1-paris"] == nil {
		t.Fatal("pruned too early")
	}
	rs.prune()
	if rs.links["w1-paris"] != nil {
		t.Error("not pruned")
	}
}

// TestReloadBringsAdminDownUp: an interface set down by hand comes up again
// with a reload.
func TestReloadBringsAdminDownUp(t *testing.T) {
	cfg := rlConfig(t, rlHub+rlParis+rlLyon)
	run := runningAs(cfg)
	k := cfg.Peers[0].PublicKey
	ps := run.peers[k]
	ps.adminDown = true
	run.peers[k] = ps
	p := planReload(cfg, cfg, run)
	want := `# peer changed interface=w1-paris peer=q/fHJtlD restored=up reason="changed outside the config file"
public_key=` + parisHex + `
interface_name=paris
`
	if got := planText(p); got != want {
		t.Errorf("plan:\n%s\nwant:\n%s", got, want)
	}
	rs, err := parseRunning("prefix=w1-\npublic_key=" + parisHex + "\ninterface_name=w1-paris\nadmin_down=true\n")
	if err != nil || !rs.peers[k].adminDown {
		t.Errorf("parseRunning: %+v, %v", rs, err)
	}
}

// logBuf collects log lines.
type logBuf struct{ all []string }

func (l *logBuf) Write(b []byte) (int, error) {
	l.all = append(l.all, strings.TrimSuffix(string(b), "\n"))
	return len(b), nil
}

// take returns the lines since the last take.
func (l *logBuf) take() []string {
	out := l.all
	l.all = nil
	return out
}

/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package hub

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gilles67/interguard/config"
	"github.com/gilles67/interguard/iglog"
)

// resolverTest drives a resolver with a fake clock, DNS and device.
type resolverTest struct {
	t   *testing.T
	r   *resolver
	now time.Time

	mu      sync.Mutex
	dns     map[string]any // "host:port" -> "ip:port" or error
	lookups []string
	hs      map[config.Key]time.Time
	sets    []string
	setErr  error
	logs    []string
	during  func() // called during each lookup, unlocked
}

func newResolverTest(t *testing.T, wanVRF string) *resolverTest {
	rt := &resolverTest{t: t, now: time.Unix(1_800_000_000, 0), dns: map[string]any{}, hs: map[config.Key]time.Time{}}
	rt.r = newResolver(rt, rt.resolve, func() time.Time { return rt.now }, iglog.New(lineWriter{rt}, iglog.LevelDebug, ""), wanVRF)
	return rt
}

func (rt *resolverTest) resolve(network, address string) (*net.UDPAddr, error) {
	rt.mu.Lock()
	rt.lookups = append(rt.lookups, address)
	v := rt.dns[address]
	during := rt.during
	rt.mu.Unlock()
	if during != nil {
		during()
	}
	switch v := v.(type) {
	case string:
		return net.UDPAddrFromAddrPort(netip.MustParseAddrPort(v)), nil
	case error:
		return nil, v
	}
	return nil, &net.DNSError{Err: "no such host", Name: address, IsNotFound: true}
}

func (rt *resolverTest) handshakes() (map[config.Key]time.Time, error) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	out := map[config.Key]time.Time{}
	for k, v := range rt.hs {
		out[k] = v
	}
	return out, nil
}

func (rt *resolverTest) setEndpoint(k config.Key, ep netip.AddrPort) error {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.setErr != nil {
		return rt.setErr
	}
	rt.sets = append(rt.sets, fmt.Sprintf("%s %v", k.String()[:4], ep))
	return nil
}

// lineWriter collects the resolver's log lines.
type lineWriter struct{ rt *resolverTest }

func (w lineWriter) Write(b []byte) (int, error) {
	w.rt.mu.Lock()
	defer w.rt.mu.Unlock()
	w.rt.logs = append(w.rt.logs, strings.TrimSuffix(string(b), "\n"))
	return len(b), nil
}

// at moves the clock to start + d and ticks.
func (rt *resolverTest) at(d time.Duration) {
	rt.now = time.Unix(1_800_000_000, 0).Add(d)
	rt.r.tick()
}

// take returns and clears what happened since the last take.
func (rt *resolverTest) take() (lookups, sets, logs []string) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	lookups, sets, logs = rt.lookups, rt.sets, rt.logs
	rt.lookups, rt.sets, rt.logs = nil, nil, nil
	return
}

func (rt *resolverTest) expect(what string, lookups, sets int, logs ...string) {
	rt.t.Helper()
	l, s, g := rt.take()
	if len(l) != lookups || len(s) != sets {
		rt.t.Errorf("%s: %d lookups %q, %d endpoint sets %q; want %d and %d", what, len(l), l, len(s), s, lookups, sets)
	}
	all := strings.Join(g, "\n")
	for _, want := range logs {
		if !strings.Contains(all, want) {
			rt.t.Errorf("%s: logs lack %q:\n%s", what, want, all)
		}
	}
	if len(logs) == 0 && len(g) != 0 {
		rt.t.Errorf("%s: unexpected logs:\n%s", what, all)
	}
}

const (
	resHub   = "[Hub]\nPrivateKey = rjjnSCfLT/Gz6k1y+hfF1uPCh4PP66c/wcEmsYl8/P8=\nPrefix = w1-\n"
	resParis = "[Peer]\nPublicKey = q/fHJtlDQ446VMIOXW1kulWKkJ3Q4ulH05MhdL1Bgvs=\nInterface = paris\nPersistentKeepalive = 25\nEndpoint = paris.example:51820\n"
	resLyon  = "[Peer]\nPublicKey = vpLXa2CL958R9k+OOEylQxrDAE0mEfTdeDFsfHxWAyU=\nInterface = lyon\nPersistentKeepalive = 25\nEndpoint = 198.51.100.20:51820\n"
)

func (rt *resolverTest) sync(conf string, fresh ...string) *config.Config {
	cfg := rlConfig(rt.t, conf)
	f := map[config.Key]bool{}
	for _, k := range fresh {
		key, _ := config.ParseKey(k)
		f[key] = true
	}
	rt.r.sync(cfg, f)
	return cfg
}

var parisKeyRes, _ = config.ParseKey("q/fHJtlDQ446VMIOXW1kulWKkJ3Q4ulH05MhdL1Bgvs=")

func TestResolverBackoff(t *testing.T) {
	rt := newResolverTest(t, "")
	rt.sync(resHub + resParis + resLyon) // lyon's literal address is never resolved
	rt.at(0)
	rt.expect("startup", 1, 0, "WARNING: endpoint does not resolve, the peer has no endpoint until it does interface=w1-paris peer=q/fHJtlD endpoint=paris.example:51820 error=", "retry_in=5s")
	rt.at(4 * time.Second)
	rt.expect("before the retry", 0, 0)
	// 5 s, doubling, capped at 2 min.
	at := time.Duration(0)
	for _, retry := range []time.Duration{5, 10, 20, 40, 80, 120, 120} {
		at += retry * time.Second
		rt.at(at)
		next := min(2*retry, 120) * time.Second
		rt.expect(fmt.Sprintf("retry after %ds", retry), 1, 0, fmt.Sprintf("retry_in=%v", next))
	}

	// It resolves: set at the next attempt, then checked every 30 s.
	rt.dns["paris.example:51820"] = "203.0.113.10:51820"
	at += 2 * time.Minute
	rt.at(at)
	rt.expect("resolved", 1, 1, "INFO: endpoint resolved interface=w1-paris peer=q/fHJtlD endpoint=paris.example:51820 to=203.0.113.10:51820")
	rt.at(at + 29*time.Second)
	rt.expect("before the recheck", 0, 0)
}

func TestResolverRecheck(t *testing.T) {
	rt := newResolverTest(t, "")
	rt.dns["paris.example:51820"] = "203.0.113.10:51820"
	rt.sync(resHub + resParis)
	rt.at(0)
	rt.expect("startup", 1, 1, "endpoint resolved", "to=203.0.113.10:51820")

	// Never a handshake: resolved again every 30 s; same address, no change.
	rt.at(30 * time.Second)
	rt.expect("no handshake yet", 1, 0)

	// Recent handshake: left alone, even if the name now points elsewhere
	// (the peer may have roamed; it works).
	rt.dns["paris.example:51820"] = "203.0.113.99:51820"
	rt.hs[parisKeyRes] = rt.now.Add(10 * time.Second)
	rt.at(60 * time.Second)
	rt.expect("recent handshake", 0, 0)
	rt.at(90 * time.Second)
	rt.expect("still recent (80 s)", 0, 0)
	rt.at(180 * time.Second) // handshake 140 s old
	rt.expect("stale handshake: address changed", 1, 1, "INFO: endpoint changed interface=w1-paris peer=q/fHJtlD endpoint=paris.example:51820 from=203.0.113.10:51820 to=203.0.113.99:51820")
	if _, sets, _ := rt.take(); len(sets) != 0 {
		t.Errorf("sets: %q", sets)
	}

	// The name stops resolving: the endpoint is kept, logged once.
	delete(rt.dns, "paris.example:51820")
	rt.at(210 * time.Second)
	rt.expect("no longer resolves", 1, 0, "WARNING: endpoint does not resolve any more, keeping the last address interface=w1-paris", "address=203.0.113.99:51820")
	rt.at(240 * time.Second)
	rt.expect("still failing: logged once", 1, 0)
	rt.dns["paris.example:51820"] = "203.0.113.99:51820"
	rt.at(270 * time.Second)
	rt.expect("back, same address", 1, 0)
}

func TestResolverSync(t *testing.T) {
	rt := newResolverTest(t, "")
	rt.dns["paris.example:51820"] = "203.0.113.10:51820"
	rt.dns["paris2.example:51820"] = "203.0.113.20:51820"
	rt.sync(resHub + resParis)
	rt.at(0)
	rt.expect("startup", 1, 1, "endpoint resolved", "to=203.0.113.10:51820")

	// Same Endpoint line: the state is kept (next check in 30 s).
	rt.sync(resHub + resParis + resLyon)
	rt.at(time.Second)
	rt.expect("reload, unchanged", 0, 0)

	// Endpoint line changed: reset, resolved at once.
	rt.sync(resHub + strings.Replace(resParis, "paris.example", "paris2.example", 1))
	rt.at(2 * time.Second)
	rt.expect("reload, new name", 1, 1, "endpoint=paris2.example:51820 to=203.0.113.20:51820")

	// Recreated peer (fresh): it has no endpoint, so resolved again.
	rt.sync(resHub+strings.Replace(resParis, "paris.example", "paris2.example", 1), "q/fHJtlDQ446VMIOXW1kulWKkJ3Q4ulH05MhdL1Bgvs=")
	rt.at(3 * time.Second)
	rt.expect("recreated", 1, 1, "to=203.0.113.20:51820")

	// Literal address or removed: no longer resolved.
	rt.sync(resHub + strings.Replace(resParis, "paris.example:51820", "203.0.113.30:51820", 1))
	rt.at(time.Hour)
	rt.expect("literal address", 0, 0)
	rt.sync(resHub + resParis)
	rt.sync(resHub + resLyon)
	rt.at(2 * time.Hour)
	rt.expect("removed", 0, 0)
}

func TestResolverStaleResult(t *testing.T) {
	// A reload during a lookup: the result of the old name is dropped.
	rt := newResolverTest(t, "")
	rt.dns["paris.example:51820"] = "203.0.113.10:51820"
	rt.dns["paris2.example:51820"] = "203.0.113.20:51820"
	rt.sync(resHub + resParis)
	rt.during = func() {
		rt.during = nil
		rt.r.sync(rlConfig(t, resHub+strings.Replace(resParis, "paris.example", "paris2.example", 1)), nil)
	}
	rt.at(0)
	rt.expect("stale", 1, 0)
	rt.at(time.Second)
	rt.expect("new name", 1, 1, "endpoint=paris2.example:51820 to=203.0.113.20:51820")
}

func TestResolverSetEndpointError(t *testing.T) {
	rt := newResolverTest(t, "")
	rt.dns["paris.example:51820"] = "203.0.113.10:51820"
	rt.setErr = errors.New("peer gone")
	rt.sync(resHub + resParis)
	rt.at(0)
	rt.expect("set fails", 1, 0, "WARNING: unable to set the endpoint interface=w1-paris peer=q/fHJtlD endpoint=paris.example:51820 to=203.0.113.10:51820 error=\"peer gone\"")
	// Not recorded as set: tried again at the next check.
	rt.setErr = nil
	rt.at(30 * time.Second)
	rt.expect("set again", 1, 1, "endpoint resolved", "to=203.0.113.10:51820")
}

func TestResolverDNSUnreachable(t *testing.T) {
	rt := newResolverTest(t, "vrf-wan1")
	refused := &net.DNSError{Err: "read udp 127.0.0.1:4242->127.0.0.53:53: read: connection refused", Name: "paris.example", Server: "127.0.0.53:53"}
	timeout := &net.DNSError{Err: "i/o timeout", Name: "paris.example", IsTimeout: true}
	rt.dns["paris.example:51820"] = refused
	rt.sync(resHub + resParis)
	rt.at(0)
	_, _, logs := rt.take()
	if strings.Contains(strings.Join(logs, "\n"), "DNS servers") {
		t.Errorf("one failure is not enough: %q", logs)
	}
	rt.dns["paris.example:51820"] = timeout
	rt.at(5 * time.Second)
	rt.expect("second failure", 1, 0, "WARNING: DNS servers in /etc/resolv.conf unreachable from VRF vrf-wan1 error=", "127.0.0.53", "docs/multi-wan.md")
	rt.at(15 * time.Second)
	if _, _, logs := rt.take(); strings.Contains(strings.Join(logs, "\n"), "DNS servers") {
		t.Errorf("said twice: %q", logs)
	}
	// An answer, even "no such host", ends the streak.
	delete(rt.dns, "paris.example:51820")
	rt.at(35 * time.Second)
	rt.take()
	if rt.r.unreachable != 0 || rt.r.warnedDNS {
		t.Errorf("streak not reset: %d %v", rt.r.unreachable, rt.r.warnedDNS)
	}
}

func TestDNSUnreachable(t *testing.T) {
	for _, tt := range []struct {
		err  error
		want bool
	}{
		{&net.DNSError{Err: "read: connection refused"}, true},
		{&net.DNSError{Err: "i/o timeout", IsTimeout: true}, true},
		{&net.DNSError{Err: "dial udp 192.0.2.53:53: connect: network is unreachable"}, true},
		{&net.DNSError{Err: "no such host", IsNotFound: true}, false},
		{&net.DNSError{Err: "server misbehaving"}, false},
	} {
		if got := dnsUnreachable(tt.err); got != tt.want {
			t.Errorf("%v: got %v", tt.err, got)
		}
	}
}

func TestIsHostEndpoint(t *testing.T) {
	for ep, want := range map[string]bool{
		"": false, "203.0.113.10:51820": false, "[2001:db8::1]:51820": false,
		"vpn.example.com:51820": true, "localhost:1": true,
	} {
		if got := isHostEndpoint(ep); got != want {
			t.Errorf("%q: got %v", ep, got)
		}
	}
}

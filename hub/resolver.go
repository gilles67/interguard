/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package hub

// Endpoints given as host names, like wireguard-tools' reresolve-dns.sh: a
// name that does not resolve never stops the hub; it is retried with a
// backoff, and once resolved, it is resolved again while the peer has no
// recent handshake, so that a site whose address changed is found again.

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/gilles67/interguard/config"
	"github.com/gilles67/interguard/iglog"
)

const (
	resolveRetryFirst = 5 * time.Second  // first retry of a name that does not resolve
	resolveRetryMax   = 2 * time.Minute  // backoff cap
	resolveRecheck    = 30 * time.Second // how often a resolved name is checked
	// resolveStale: a peer whose last handshake is older than this (or that
	// never had one) has its name resolved again. Sessions are renewed every
	// 2 minutes while traffic flows, so a working peer stays below it.
	resolveStale = 135 * time.Second
	// dnsUnreachableAfter consecutive queries failing with a timeout or a
	// refusal, without any answer in between, mean the DNS servers cannot
	// be reached at all.
	dnsUnreachableAfter = 2
)

// endpointDevice is what the resolver needs from the device.
type endpointDevice interface {
	// handshakes returns the last handshake of each peer; zero: never.
	handshakes() (map[config.Key]time.Time, error)
	// setEndpoint sets the endpoint of an existing peer.
	setEndpoint(key config.Key, ep netip.AddrPort) error
}

// resolver keeps the endpoints of peers given by host name up to date.
type resolver struct {
	now     func() time.Time
	resolve resolveFunc
	dev     endpointDevice
	log     *iglog.Logger
	wanVRF  string // for the DNS message; empty: default VRF

	mu          sync.Mutex
	peers       map[config.Key]*resolveEntry
	gen         uint64
	unreachable int  // consecutive queries that could not reach a DNS server
	warnedDNS   bool // the unreachable message was logged for this streak

	kick chan struct{}
}

// resolveEntry is the state of one peer whose Endpoint is a host name.
type resolveEntry struct {
	name    string         // interface name, for messages
	host    string         // the Endpoint line, "host:port"
	addr    netip.AddrPort // last address set; zero: not resolved yet
	next    time.Time      // when to look at it again; zero: now
	retry   time.Duration  // backoff while not resolved
	failing bool           // a re-resolution failed: logged once until it works
	gen     uint64         // changes on reset, to drop results of older lookups
}

func newResolver(dev endpointDevice, resolve resolveFunc, now func() time.Time, log *iglog.Logger, wanVRF string) *resolver {
	return &resolver{
		now: now, resolve: resolve, dev: dev, log: log, wanVRF: wanVRF,
		peers: map[config.Key]*resolveEntry{},
		kick:  make(chan struct{}, 1),
	}
}

// isHostEndpoint reports whether an Endpoint is a host name, not an IP
// address. Literal addresses are set once and never touched again.
func isHostEndpoint(ep string) bool {
	if ep == "" {
		return false
	}
	_, err := netip.ParseAddrPort(ep)
	return err != nil
}

// sync makes the resolver follow cfg: peers with a host name are added,
// peers whose Endpoint line changed are reset, and the others dropped.
// Peers in fresh (just created or recreated) are reset too, since they have
// no endpoint yet. Reset peers are resolved at the next tick.
func (r *resolver) sync(cfg *config.Config, fresh map[config.Key]bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	keep := map[config.Key]bool{}
	for i := range cfg.Peers {
		p := &cfg.Peers[i]
		if !isHostEndpoint(p.Endpoint) {
			continue
		}
		keep[p.PublicKey] = true
		e := r.peers[p.PublicKey]
		if e != nil && e.host == p.Endpoint && !fresh[p.PublicKey] {
			e.name = p.Name
			continue
		}
		r.gen++
		r.peers[p.PublicKey] = &resolveEntry{name: p.Name, host: p.Endpoint, gen: r.gen}
	}
	for k := range r.peers {
		if !keep[k] {
			delete(r.peers, k)
		}
	}
	r.wake()
}

// wake makes run tick now.
func (r *resolver) wake() {
	select {
	case r.kick <- struct{}{}:
	default:
	}
}

// run ticks every second, or when woken, until stop is closed.
func (r *resolver) run(stop <-chan struct{}) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		r.tick()
		select {
		case <-stop:
			return
		case <-t.C:
		case <-r.kick:
		}
	}
}

// job is one entry due at a tick, copied so that lookups run unlocked.
type job struct {
	key   config.Key
	entry resolveEntry
	addr  netip.AddrPort
	err   error
	skip  bool // recent handshake: nothing to do
}

// tick handles every entry that is due. Lookups run concurrently and without
// the lock, so that a slow DNS server delays nothing else.
func (r *resolver) tick() {
	now := r.now()
	r.mu.Lock()
	var jobs []*job
	needHandshakes := false
	for k, e := range r.peers {
		if !e.next.After(now) {
			jobs = append(jobs, &job{key: k, entry: *e})
			needHandshakes = needHandshakes || e.addr.IsValid()
		}
	}
	r.mu.Unlock()
	if len(jobs) == 0 {
		return
	}

	var hs map[config.Key]time.Time
	if needHandshakes {
		var err error
		if hs, err = r.dev.handshakes(); err != nil {
			r.log.Warn("unable to read the peers' handshakes", "error", err)
		}
	}
	var wg sync.WaitGroup
	for _, j := range jobs {
		if j.entry.addr.IsValid() {
			// Do not overwrite a roamed endpoint while the peer works.
			if last := hs[j.key]; !last.IsZero() && now.Sub(last) < resolveStale {
				j.skip = true
				continue
			}
		}
		wg.Add(1)
		go func(j *job) {
			defer wg.Done()
			j.addr, j.err = resolveEndpoint(j.entry.host, r.resolve)
		}(j)
	}
	wg.Wait()

	r.mu.Lock()
	defer r.mu.Unlock()
	for _, j := range jobs {
		e := r.peers[j.key]
		if e == nil || e.gen != j.entry.gen {
			continue // removed or reset meanwhile: its result is stale
		}
		r.apply(j.key, e, j, now)
	}
}

// apply records the result of one job. Called with r.mu held.
func (r *resolver) apply(key config.Key, e *resolveEntry, j *job, now time.Time) {
	if j.skip {
		e.next = now.Add(resolveRecheck)
		return
	}
	if j.err != nil {
		r.noteDNS(j.err)
		if !e.addr.IsValid() {
			if e.retry == 0 {
				e.retry = resolveRetryFirst
			} else {
				e.retry = min(2*e.retry, resolveRetryMax)
			}
			e.next = now.Add(e.retry)
			r.log.Warn("endpoint does not resolve, the peer has no endpoint until it does", "interface", e.name,
				"peer", iglog.ShortKey(key.String()), "endpoint", e.host, "error", j.err, "retry_in", e.retry)
			return
		}
		e.next = now.Add(resolveRecheck)
		if !e.failing {
			e.failing = true
			r.log.Warn("endpoint does not resolve any more, keeping the last address", "interface", e.name,
				"peer", iglog.ShortKey(key.String()), "endpoint", e.host, "error", j.err, "address", e.addr)
		}
		return
	}
	r.unreachable, r.warnedDNS = 0, false
	e.next, e.retry, e.failing = now.Add(resolveRecheck), 0, false
	if j.addr == e.addr {
		return
	}
	if err := r.dev.setEndpoint(key, j.addr); err != nil {
		r.log.Warn("unable to set the endpoint", "interface", e.name, "peer", iglog.ShortKey(key.String()),
			"endpoint", e.host, "to", j.addr, "error", err)
		return
	}
	if e.addr.IsValid() {
		r.log.Info("endpoint changed", "interface", e.name, "peer", iglog.ShortKey(key.String()),
			"endpoint", e.host, "from", e.addr, "to", j.addr)
	} else {
		r.log.Info("endpoint resolved", "interface", e.name, "peer", iglog.ShortKey(key.String()),
			"endpoint", e.host, "to", j.addr)
	}
	e.addr = j.addr
}

// noteDNS counts lookups that could not reach any DNS server, and says once
// per streak when nothing answers at all: the usual cause is a resolver the
// hub's WAN VRF cannot reach. Called with r.mu held.
func (r *resolver) noteDNS(err error) {
	if !dnsUnreachable(err) {
		r.unreachable, r.warnedDNS = 0, false // a server answered, if only "no such host"
		return
	}
	r.unreachable++
	if r.unreachable < dnsUnreachableAfter || r.warnedDNS {
		return
	}
	r.warnedDNS = true
	where := "the default VRF"
	if r.wanVRF != "" {
		where = "VRF " + r.wanVRF
	}
	r.log.Warn("DNS servers in /etc/resolv.conf unreachable from "+where, "error", err,
		"hint", "the hub's DNS queries go through its WAN VRF: a resolver on 127.0.0.53 (systemd-resolved) or only "+
			"reachable from another VRF does not answer; use a resolver reachable in each WAN VRF, or IP endpoints (docs/multi-wan.md)")
}

// dnsUnreachable reports whether a lookup failed because no DNS server could
// be reached (timeout, refused, no route), rather than because of the name.
func dnsUnreachable(err error) bool {
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) && dnsErr.IsNotFound {
		return false
	}
	if errors.As(err, &dnsErr) && dnsErr.IsTimeout {
		return true
	}
	s := err.Error()
	for _, m := range []string{"connection refused", "network is unreachable", "no route to host", "i/o timeout"} {
		if strings.Contains(s, m) {
			return true
		}
	}
	return false
}

// String describes an entry, for tests and debugging.
func (e *resolveEntry) String() string {
	return fmt.Sprintf("%s %s addr=%v retry=%v next=%v", e.name, e.host, e.addr, e.retry, e.next)
}

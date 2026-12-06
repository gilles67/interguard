//go:build !windows

/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package main

// Prometheus metrics of the hubs, from their UAPI sockets (get=1). The hub
// itself serves no HTTP: it runs in its WAN VRF, where a TCP socket would
// only be reachable from the WAN. The text exposition format is written
// here, without a dependency.

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/gilles67/interguard/hubctl"
	"github.com/gilles67/interguard/hubstate"
)

const metricsHelp = `Prints the Prometheus metrics of the hubs, in the text exposition format,
for the node_exporter textfile collector (docs/operations.md, "Metrics").

Without HUB, every hub found: running (UAPI socket) or run since boot (lock
file in /run/interguard); a stopped hub shows as interguard_hub_up 0. Name the
hubs to always export them.

  --output FILE   write FILE atomically (a temporary file renamed over it),
                  instead of stdout
`

// hubResult is the state of one hub, or why it could not be read.
type hubResult struct {
	name string
	hub  *hubstate.Hub // nil: not readable, interguard_hub_up 0
	err  error
}

// queryHubs reads the named hubs, or every hub found.
func queryHubs(names []string) []hubResult {
	var known []string
	discover := len(names) == 0
	if discover {
		known, _ = hubctl.KnownNames()
		sockets, _ := hubstate.Names()
		names = append(slices.Clone(known), sockets...)
		slices.Sort(names)
		names = slices.Compact(names)
	}
	var out []hubResult
	for _, name := range names {
		h, err := hubstate.Query(name)
		switch {
		case discover && err == nil && !h.InterGuard && !slices.Contains(known, name):
			continue // found by its socket: a standard WireGuard device
		case discover && err != nil && !slices.Contains(known, name):
			continue // a socket left over by something else
		}
		out = append(out, hubResult{name, h, err})
	}
	return out
}

// metric is one metric family.
type metric struct {
	name, typ, help string
	hub             func(h *hubstate.Hub) (float64, bool)  // hub-level value
	peer            func(p *hubstate.Peer) (float64, bool) // peer-level value
}

func boolValue(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

// metrics are the families, in output order. A value function returns false
// when the hub or peer does not report the value.
var metrics = []metric{
	{name: "interguard_hub_up", typ: "gauge", help: "1 if the hub answers on its UAPI socket, 0 if not (stopped, or not responding)."},
	{name: "interguard_hub_info", typ: "gauge", help: "Always 1, with the hub's public key, WAN VRF and overlay VRF as labels."},
	{name: "interguard_hub_peers", typ: "gauge", help: "Number of peers of the hub.",
		hub: func(h *hubstate.Hub) (float64, bool) { return float64(len(h.Peers)), true }},
	{name: "interguard_hub_invalid_mac1_packets_total", typ: "counter", help: "Handshake messages dropped for an invalid mac1 (not made for this hub's key).",
		hub: func(h *hubstate.Hub) (float64, bool) {
			return hubCounter(h, func(c *hubstate.Counters) float64 { return float64(c.InvalidMAC1) })
		}},
	{name: "interguard_hub_rate_limited_handshakes_total", typ: "counter", help: "Handshake messages refused by the rate limiter (only active under load).",
		hub: func(h *hubstate.Hub) (float64, bool) {
			return hubCounter(h, func(c *hubstate.Counters) float64 { return float64(c.RateLimited) })
		}},
	{name: "interguard_hub_cookie_replies_sent_total", typ: "counter", help: "Cookie replies sent to handshake messages without a valid mac2, under load.",
		hub: func(h *hubstate.Hub) (float64, bool) {
			return hubCounter(h, func(c *hubstate.Counters) float64 { return float64(c.CookieReplies) })
		}},
	{name: "interguard_hub_unknown_peer_handshakes_total", typ: "counter", help: "Handshake initiations, valid for the hub's key, from a key that is not one of its peers (a site with a wrong key, or a probe).",
		hub: func(h *hubstate.Hub) (float64, bool) {
			return hubCounter(h, func(c *hubstate.Counters) float64 { return float64(c.UnknownPeer) })
		}},
	{name: "interguard_hub_under_load_seconds_total", typ: "counter", help: "Time spent under load (handshake queue filling), in seconds.",
		hub: func(h *hubstate.Hub) (float64, bool) {
			return hubCounter(h, func(c *hubstate.Counters) float64 { return c.UnderLoad.Seconds() })
		}},
	{name: "interguard_hub_under_load", typ: "gauge", help: "1 while the hub is under load (cookies required for handshakes), else 0.",
		hub: func(h *hubstate.Hub) (float64, bool) {
			return hubCounter(h, func(c *hubstate.Counters) float64 { return boolValue(c.UnderLoadNow) })
		}},
	{name: "interguard_process_goroutines", typ: "gauge", help: "Goroutines of the hub's process.",
		hub: func(h *hubstate.Hub) (float64, bool) {
			return processValue(h, func(p *hubstate.Process) uint64 { return p.Goroutines })
		}},
	{name: "interguard_process_heap_bytes", typ: "gauge", help: "Go heap in use by the hub's process, in bytes.",
		hub: func(h *hubstate.Hub) (float64, bool) {
			return processValue(h, func(p *hubstate.Process) uint64 { return p.HeapBytes })
		}},
	{name: "interguard_process_open_fds", typ: "gauge", help: "Open file descriptors of the hub's process.",
		hub: func(h *hubstate.Hub) (float64, bool) {
			return processValue(h, func(p *hubstate.Process) uint64 { return p.OpenFDs })
		}},
	{name: "interguard_process_resident_memory_bytes", typ: "gauge", help: "Resident memory of the hub's process, in bytes.",
		hub: func(h *hubstate.Hub) (float64, bool) {
			return processValue(h, func(p *hubstate.Process) uint64 { return p.ResidentBytes })
		}},
	{name: "interguard_peer_receive_bytes_total", typ: "counter", help: "Bytes received from the peer (UDP payload).",
		peer: func(p *hubstate.Peer) (float64, bool) { return float64(p.RxBytes), true }},
	{name: "interguard_peer_transmit_bytes_total", typ: "counter", help: "Bytes sent to the peer (UDP payload).",
		peer: func(p *hubstate.Peer) (float64, bool) { return float64(p.TxBytes), true }},
	{name: "interguard_peer_last_handshake_timestamp_seconds", typ: "gauge", help: "Unix time of the last completed handshake, 0 if none yet.",
		peer: func(p *hubstate.Peer) (float64, bool) {
			if p.LastHandshake.IsZero() {
				return 0, true
			}
			return float64(p.LastHandshake.UnixNano()) / 1e9, true
		}},
	{name: "interguard_peer_handshake_timeouts_total", typ: "counter", help: "Handshake initiations sent to the peer that got no answer in time.",
		peer: func(p *hubstate.Peer) (float64, bool) {
			if p.Counters == nil {
				return 0, false
			}
			return float64(p.Counters.HandshakeTimeouts), true
		}},
	{name: "interguard_peer_carrier_up", typ: "gauge", help: "1 if the peer's interface has carrier (the tunnel works), else 0.",
		peer: func(p *hubstate.Peer) (float64, bool) { return boolValue(p.Carrier == "up"), p.Carrier != "" }},
	{name: "interguard_peer_carrier_up_changes_total", typ: "counter", help: "Times the carrier of the peer's interface went up.",
		peer: func(p *hubstate.Peer) (float64, bool) {
			return float64(carrierCounters(p).CarrierUps), p.Carrier != "" && p.Counters != nil
		}},
	{name: "interguard_peer_carrier_down_changes_total", typ: "counter", help: "Times the carrier of the peer's interface went down.",
		peer: func(p *hubstate.Peer) (float64, bool) {
			return float64(carrierCounters(p).CarrierDowns), p.Carrier != "" && p.Counters != nil
		}},
	{name: "interguard_interface_restores_total", typ: "counter", help: "Times the hub restored the peer's interface after an outside change (deleted, address, MTU or VRF changed).",
		peer: func(p *hubstate.Peer) (float64, bool) {
			return float64(carrierCounters(p).InterfaceRestores), p.Link != nil && p.Counters != nil
		}},
	{name: "interguard_interface_admin_down", typ: "gauge", help: "1 if the peer's interface was set down by hand and is left down, else 0.",
		peer: func(p *hubstate.Peer) (float64, bool) {
			return boolValue(p.Link != nil && p.Link.AdminDown), p.Link != nil
		}},
}

func hubCounter(h *hubstate.Hub, f func(c *hubstate.Counters) float64) (float64, bool) {
	if h.Counters == nil {
		return 0, false
	}
	return f(h.Counters), true
}

// processValue is a value of the hub's process, if reported (0.3.0 and
// later; open fds and resident memory need /proc).
func processValue(h *hubstate.Hub, f func(p *hubstate.Process) uint64) (float64, bool) {
	if h.Process == nil {
		return 0, false
	}
	v := f(h.Process)
	return float64(v), v > 0
}

func carrierCounters(p *hubstate.Peer) hubstate.PeerCounters {
	if p.Counters == nil {
		return hubstate.PeerCounters{}
	}
	return *p.Counters
}

// writeMetrics writes the metrics of the hubs in the Prometheus text format.
func writeMetrics(w io.Writer, hubs []hubResult) error {
	var b bytes.Buffer
	for _, m := range metrics {
		fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s %s\n", m.name, m.help, m.name, m.typ)
		for _, r := range hubs {
			hubLabel := []string{"hub", r.name}
			switch {
			case m.name == "interguard_hub_up":
				sample(&b, m.name, hubLabel, boolValue(r.hub != nil))
			case r.hub == nil:
			case m.name == "interguard_hub_info":
				h := r.hub
				sample(&b, m.name, append(hubLabel, "public_key", h.PublicKey, "wan_vrf", h.WANVRF,
					"overlay_vrf", h.OverlayVRF, "prefix", h.Prefix, "listen_port", strconv.Itoa(h.ListenPort)), 1)
			case m.hub != nil:
				if v, ok := m.hub(r.hub); ok {
					sample(&b, m.name, hubLabel, v)
				}
			case m.peer != nil:
				for i := range r.hub.Peers {
					p := &r.hub.Peers[i]
					if v, ok := m.peer(p); ok {
						sample(&b, m.name, append(slices.Clone(hubLabel), "interface", p.Interface, "peer", p.PublicKey), v)
					}
				}
			}
		}
	}
	_, err := w.Write(b.Bytes())
	return err
}

// sample writes one line: name{labels} value.
func sample(b *bytes.Buffer, name string, labels []string, v float64) {
	b.WriteString(name)
	b.WriteByte('{')
	for i := 0; i+1 < len(labels); i += 2 {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(labels[i])
		b.WriteString(`="`)
		b.WriteString(labelEscaper.Replace(labels[i+1]))
		b.WriteByte('"')
	}
	b.WriteString("} ")
	b.WriteString(strconv.FormatFloat(v, 'f', -1, 64))
	b.WriteByte('\n')
}

// labelEscaper escapes label values as the text format requires.
var labelEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)

func runMetrics(args []string, e *env) int {
	opts, names, err := parseOptions(args, []option{{name: "output", hasValue: true}})
	if err == nil {
		for _, n := range names {
			if err = hubctl.CheckName(n); err != nil {
				break
			}
		}
	}
	if err != nil {
		fmt.Fprintf(e.stderr, "igctl metrics: %v\n", err)
		return usage(e, lookup("metrics"))
	}
	hubs := queryHubs(names)
	for _, r := range hubs {
		if r.err != nil {
			fmt.Fprintln(e.stderr, r.err)
		}
	}
	if !opts.has("output") {
		if err := writeMetrics(e.stdout, hubs); err != nil {
			fmt.Fprintf(e.stderr, "igctl metrics: %v\n", err)
			return exitError
		}
		return exitOK
	}
	if err := writeFileAtomic(opts.get("output"), func(w io.Writer) error { return writeMetrics(w, hubs) }); err != nil {
		fmt.Fprintf(e.stderr, "igctl metrics: %v\n", err)
		return exitError
	}
	return exitOK
}

// writeFileAtomic writes path through a temporary file in the same
// directory, renamed over it, so that readers never see a partial file.
func writeFileAtomic(path string, write func(io.Writer) error) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }() // #nosec G703 -- our temporary file, next to --output; no-op after the rename
	if err := write(tmp); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path) // #nosec G703 -- path is --output, chosen by the user running igctl
}

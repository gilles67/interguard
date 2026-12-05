//go:build !windows

/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package main

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/gilles67/interguard/hubctl"
	"github.com/gilles67/interguard/hubstate"
)

const showHelp = `Shows the running hubs, all of them by default: keys, endpoints, handshakes,
transfer, and for each peer its interface, carrier, VRF, MTU and addresses.
Private and preshared keys are never shown.

  --json   the same as one JSON document, exactly as interguard status --json
           (docs/operations.md, "Status")
`

func runShow(args []string, e *env) int {
	opts, names, err := parseOptions(args, []option{{name: "json"}})
	if err != nil {
		fmt.Fprintf(e.stderr, "igctl show: %v\n", err)
		return usage(e, lookup("show"))
	}
	for _, n := range names {
		if err := hubctl.CheckName(n); err != nil {
			fmt.Fprintf(e.stderr, "igctl show: %v\n", err)
			return exitUsage
		}
	}
	code := exitOK
	hubs, errs := hubstate.QueryHubs(names)
	for _, err := range errs {
		if errors.Is(err, hubstate.ErrNoHub) {
			fmt.Fprintln(e.stderr, "No running hub.")
		} else {
			fmt.Fprintln(e.stderr, err)
		}
		code = exitError
	}
	now := time.Now()
	if opts.has("json") {
		b, err := hubstate.JSON(hubs, now)
		if err != nil {
			fmt.Fprintln(e.stderr, err)
			return exitError
		}
		if _, err := e.stdout.Write(b); err != nil {
			fmt.Fprintln(e.stderr, err)
			return exitError
		}
		return code
	}
	for i, h := range hubs {
		if i > 0 {
			fmt.Fprintln(e.stdout)
		}
		printHub(e.stdout, h, now)
	}
	return code
}

// printHub prints a hub like wg show prints an interface, with the
// InterGuard fields.
func printHub(w io.Writer, h *hubstate.Hub, now time.Time) {
	field := func(indent, name, value string) {
		if value != "" {
			fmt.Fprintf(w, "%s%s: %s\n", indent, name, value)
		}
	}
	fmt.Fprintf(w, "hub: %s\n", h.Name)
	field("  ", "public key", h.PublicKey)
	if h.PublicKey != "" {
		field("  ", "private key", "(hidden)")
	}
	if h.ListenPort != 0 {
		field("  ", "listening port", fmt.Sprint(h.ListenPort))
	}
	if h.FwMark != 0 {
		field("  ", "fwmark", fmt.Sprintf("0x%x", h.FwMark))
	}
	field("  ", "prefix", h.Prefix)
	field("  ", "overlay vrf", h.OverlayVRF)
	field("  ", "wan vrf", or(h.WANVRF, "default"))
	if h.PID != 0 {
		field("  ", "pid", fmt.Sprint(h.PID))
	}
	for i := range h.Peers {
		p := &h.Peers[i]
		fmt.Fprintf(w, "\npeer: %s\n", p.PublicKey)
		field("  ", "interface", or(p.Interface, "none"))
		if p.Carrier != "" {
			c := p.Carrier
			if p.CarrierReason != "" && c != "up" {
				c += " (" + p.CarrierReason + ")"
			}
			field("  ", "carrier", c)
		}
		if l := p.Link; l != nil && l.AdminDown {
			field("  ", "link", "admin down (set down by hand; igctl peer set --up brings it up)")
		}
		if l := p.Link; l != nil {
			vrf := or(l.VRF, "none")
			if l.VRFInherited {
				vrf += " (inherited)"
			}
			field("  ", "vrf", vrf)
			field("  ", "mtu", fmt.Sprint(l.MTU))
			var addrs []string
			for _, a := range l.Addresses {
				addrs = append(addrs, a.String())
			}
			field("  ", "addresses", or(strings.Join(addrs, ", "), "(none)"))
		}
		if p.HasPresharedKey {
			field("  ", "preshared key", "(hidden)")
		}
		field("  ", "endpoint", p.Endpoint)
		if !p.LastHandshake.IsZero() {
			field("  ", "latest handshake", ago(now.Sub(p.LastHandshake)))
		}
		if p.RxBytes != 0 || p.TxBytes != 0 {
			field("  ", "transfer", byteCount(p.RxBytes)+" received, "+byteCount(p.TxBytes)+" sent")
		}
		if p.PersistentKeepalive != 0 {
			field("  ", "persistent keepalive", fmt.Sprintf("every %s", duration(time.Duration(p.PersistentKeepalive)*time.Second)))
		}
		if l := p.Link; l != nil {
			field("  ", "dead timeout", or(duration(l.DeadTimeout), "off"))
		}
	}
}

func or(s, dflt string) string {
	if s == "" {
		return dflt
	}
	return s
}

// ago prints a past duration as wg show does: "1 minute, 2 seconds ago".
func ago(d time.Duration) string {
	if d < time.Second {
		return "Now"
	}
	return duration(d) + " ago"
}

// duration prints whole seconds as "1 hour, 2 minutes, 3 seconds"; zero
// gives "".
func duration(d time.Duration) string {
	secs := int64(d / time.Second)
	var parts []string
	for _, u := range []struct {
		name string
		secs int64
	}{{"year", 365 * 24 * 3600}, {"day", 24 * 3600}, {"hour", 3600}, {"minute", 60}, {"second", 1}} {
		if n := secs / u.secs; n > 0 {
			s := fmt.Sprintf("%d %s", n, u.name)
			if n > 1 {
				s += "s"
			}
			parts = append(parts, s)
			secs %= u.secs
		}
	}
	return strings.Join(parts, ", ")
}

// byteCount prints a byte count as wg show does: "1.20 MiB".
func byteCount(n uint64) string {
	switch {
	case n < 1024:
		return fmt.Sprintf("%d B", n)
	case n < 1024*1024:
		return fmt.Sprintf("%.2f KiB", float64(n)/1024)
	case n < 1024*1024*1024:
		return fmt.Sprintf("%.2f MiB", float64(n)/(1024*1024))
	case n < 1024*1024*1024*1024:
		return fmt.Sprintf("%.2f GiB", float64(n)/(1024*1024*1024))
	}
	return fmt.Sprintf("%.2f TiB", float64(n)/(1024*1024*1024*1024))
}

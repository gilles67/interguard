//go:build !windows

/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package main

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/gilles67/interguard/config"
)

// runCheck implements `interguard check CONFIG-FILE`. It returns the process
// exit code: 0 if the file is valid, 1 if not, 2 on wrong usage.
func runCheck(args []string, stdout, stderr io.Writer) int {
	if len(args) != 1 {
		fmt.Fprintf(stderr, "Usage: %s check CONFIG-FILE\n", os.Args[0])
		return 2
	}
	cfg, err := config.Load(args[0])
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	printWarnings(stderr, args[0], cfg)
	fmt.Fprintf(stdout, "%s: OK\n\n", args[0])
	printSummary(stdout, cfg)
	return 0
}

// printWarnings prints the config warnings as file:line: warning: message.
func printWarnings(w io.Writer, file string, cfg *config.Config) {
	for _, p := range cfg.Warnings {
		if p.Line > 0 {
			fmt.Fprintf(w, "%s:%d: warning: %s\n", file, p.Line, p.Msg)
		} else {
			fmt.Fprintf(w, "%s: warning: %s\n", file, p.Msg)
		}
	}
}

// printSummary describes the hub and the interfaces it would create.
func printSummary(w io.Writer, cfg *config.Config) {
	row := func(label, format string, args ...any) {
		fmt.Fprintf(w, "  %-14s %s\n", label, fmt.Sprintf(format, args...))
	}

	h := cfg.Hub
	pub, _ := h.PrivateKey.PublicKey() // already checked by config.Load
	fmt.Fprintln(w, "Hub")
	row("public key", "%s", pub)
	if h.ListenPort == 0 {
		row("listen port", "random")
	} else {
		row("listen port", "%d", h.ListenPort)
	}
	if h.Prefix == "" {
		row("prefix", "(none)")
	} else {
		row("prefix", "%s", h.Prefix)
	}
	if h.FwMark == 0 {
		row("fwmark", "off")
	} else {
		row("fwmark", "0x%x", h.FwMark)
	}

	n := len(cfg.Peers)
	fmt.Fprintf(w, "\n%d interface%s would be created:\n", n, plural(n))
	for _, p := range cfg.Peers {
		fmt.Fprintf(w, "\n%s\n", p.Name)
		row("peer", "%s", p.PublicKey)
		if p.Endpoint == "" {
			row("endpoint", "(none, waits for the peer)")
		} else {
			row("endpoint", "%s", p.Endpoint)
		}
		if p.PersistentKeepalive == 0 {
			row("keepalive", "off")
		} else {
			row("keepalive", "every %d s", p.PersistentKeepalive)
		}
		if p.DeadTimeout == 0 {
			row("dead timeout", "off (down only when the session expires)")
		} else {
			row("dead timeout", "%v", p.DeadTimeout)
		}
		row("preshared key", "%s", yesNo(!p.PresharedKey.IsZero()))
		if len(p.Addresses) == 0 {
			row("address", "(none)")
		} else {
			row("address", "%s", joinPrefixes(p.Addresses))
		}
		row("mtu", "%d", p.MTU)
		if p.VRF == "" {
			row("vrf", "(none)")
		} else {
			row("vrf", "%s", p.VRF)
		}
		if p.SourceFilter() {
			row("source filter", "%s", joinPrefixes(p.AllowedIPs))
		} else {
			row("source filter", "off (any source accepted)")
		}
	}
}

func joinPrefixes[T fmt.Stringer](items []T) string {
	s := make([]string, len(items))
	for i, it := range items {
		s[i] = it.String()
	}
	return strings.Join(s, ", ")
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

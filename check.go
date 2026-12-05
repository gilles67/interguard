//go:build !windows

/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package main

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/gilles67/interguard/config"
)

// runCheck implements `interguard check CONFIG-FILE`. It returns the process
// exit code: 0 if the file is valid, even with warnings, 1 if not, 2 on wrong
// usage. Warnings go to stderr, prefixed with "warning:".
func runCheck(args []string, stdout, stderr io.Writer) int {
	if len(args) != 1 {
		fmt.Fprintf(stderr, "Usage: %s check CONFIG-FILE\n", os.Args[0])
		return 2
	}
	path := args[0]
	cfg, err := config.Load(path)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}

	wan := wanVRF{env: config.EnvPath(path)}
	if wan.env != "" {
		if wan.name, err = config.ReadWANVRF(wan.env); err != nil {
			fmt.Fprintf(stderr, "%s: warning: cannot read the WAN VRF: %v\n", wan.env, err)
		}
	}
	printProblems(stderr, path, cfg.Warnings)
	printProblems(stderr, path, cfg.WANVRFWarnings(wan.name, wan.env))
	for _, f := range fileWarnings(cfg, path) {
		fmt.Fprintln(stderr, f)
	}

	fmt.Fprintf(stdout, "%s: OK\n\n", path)
	printSummary(stdout, cfg, wan)
	return 0
}

// wanVRF is the hub's WAN VRF, read from its environment file.
type wanVRF struct {
	name string // empty: default VRF
	env  string // HUB.env path, empty if the config is not named HUB.conf
}

// printWarnings prints the config warnings as file:line: warning: message.
func printWarnings(w io.Writer, file string, cfg *config.Config) {
	printProblems(w, file, cfg.Warnings)
}

func printProblems(w io.Writer, file string, problems []config.Problem) {
	for _, p := range problems {
		if p.Line > 0 {
			fmt.Fprintf(w, "%s:%d: warning: %s\n", file, p.Line, p.Msg)
		} else {
			fmt.Fprintf(w, "%s: warning: %s\n", file, p.Msg)
		}
	}
}

// keyDir is where key files belong: the AppArmor profile planned for 0.3.0
// only allows the hub to read this directory.
var keyDir = "/etc/interguard"

// geteuid is os.Geteuid, replaced in tests.
var geteuid = os.Geteuid

// fileWarnings checks the modes and owners of the config file and of the key
// files it names, and where key files are. Each warning names its file.
func fileWarnings(cfg *config.Config, confPath string) []string {
	var out []string
	check := func(path, what string, isKey bool) {
		st, err := os.Stat(path) // #nosec G703 -- the config file and the key files it names, read by the administrator's own command
		if err != nil {
			return // already read by config.Load; a race is not worth a warning
		}
		if mode := st.Mode().Perm(); mode&0o077 != 0 {
			out = append(out, fmt.Sprintf("%s: warning: %s can be %s by %s (mode %04o): chmod 600 %s",
				path, what, accessWords(mode), whoWords(mode), mode, path))
		}
		if sys, ok := st.Sys().(*syscall.Stat_t); ok && geteuid() == 0 && sys.Uid != 0 {
			out = append(out, fmt.Sprintf("%s: warning: %s is owned by uid %d, not root: chown root:root %s",
				path, what, sys.Uid, path))
		}
		if isKey {
			abs, err := filepath.Abs(path)
			if err == nil && !strings.HasPrefix(abs, keyDir+"/") {
				out = append(out, fmt.Sprintf("%s: warning: key file outside %s/: the AppArmor profile planned for InterGuard 0.3.0 will only let the hub read that directory",
					path, keyDir))
			}
		}
	}
	check(confPath, "the config file", false)
	seen := map[string]bool{}
	key := func(path string) {
		if path != "" && !seen[path] {
			seen[path] = true
			check(path, "this key file", true)
		}
	}
	key(cfg.Hub.PrivateKeyFile)
	for _, p := range cfg.Peers {
		key(p.PresharedKeyFile)
	}
	return out
}

// accessWords says how group and others may access a file: "read",
// "written" or "read and written".
func accessWords(mode fs.FileMode) string {
	r, w := mode&0o044 != 0, mode&0o022 != 0
	switch {
	case r && w:
		return "read and written"
	case w:
		return "written"
	case r:
		return "read"
	}
	return "executed" // only x bits: still not 600
}

func whoWords(mode fs.FileMode) string {
	g, o := mode&0o070 != 0, mode&0o007 != 0
	switch {
	case g && o:
		return "group and others"
	case g:
		return "group"
	}
	return "others"
}

// printSummary describes the hub and the interfaces it would create.
func printSummary(w io.Writer, cfg *config.Config, wan wanVRF) {
	row := func(label, format string, args ...any) {
		fmt.Fprintf(w, "  %-14s %s\n", label, fmt.Sprintf(format, args...))
	}

	h := cfg.Hub
	pub, _ := h.PrivateKey.PublicKey() // already checked by config.Load
	fmt.Fprintln(w, "Hub")
	row("public key", "%s", pub)
	if h.PrivateKeyFile != "" {
		row("private key", "read from %s", h.PrivateKeyFile)
	}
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
	switch {
	case wan.name != "":
		row("wan vrf", "%s (WAN_VRF in %s)", wan.name, wan.env)
	case wan.env != "":
		row("wan vrf", "(default VRF)")
	}
	if h.OverlayVRF == "" {
		row("overlay vrf", "(none)")
	} else {
		row("overlay vrf", "%s", h.OverlayVRF)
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
		if p.PresharedKeyFile != "" {
			row("preshared key", "yes, read from %s", p.PresharedKeyFile)
		} else {
			row("preshared key", "%s", yesNo(!p.PresharedKey.IsZero()))
		}
		if len(p.Addresses) == 0 {
			row("address", "(none)")
		} else {
			row("address", "%s", joinPrefixes(p.Addresses))
		}
		row("mtu", "%d", p.MTU)
		switch {
		case p.VRF != "" && p.VRFInherited:
			row("vrf", "%s (from OverlayVRF)", p.VRF)
		case p.VRF != "":
			row("vrf", "%s", p.VRF)
		case !p.VRFInherited && h.OverlayVRF != "":
			row("vrf", "(none: VRF = off)")
		default:
			row("vrf", "(none)")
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

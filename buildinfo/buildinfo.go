/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

// Package buildinfo prints the version of the InterGuard commands
// (interguard, igctl). Each command keeps its own Version, Commit and Date
// variables in package main, set with -ldflags (see the Makefile).
package buildinfo

import (
	"fmt"
	"io"
	"runtime"
	"runtime/debug"
)

// Commit returns commit and date, or the VCS stamp of the build when they
// were not set with -ldflags.
func Commit(commit, date string) (string, string) {
	if commit != "" {
		return commit, date
	}
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return "", date
	}
	modified := false
	for _, s := range bi.Settings {
		switch s.Key {
		case "vcs.revision":
			commit = s.Value
		case "vcs.time":
			if date == "" {
				date = s.Value
			}
		case "vcs.modified":
			modified = s.Value == "true"
		}
	}
	if len(commit) > 12 {
		commit = commit[:12]
	}
	if commit != "" && modified {
		commit += "-dirty"
	}
	return commit, date
}

// Print writes the `version` output of the command named program.
func Print(w io.Writer, program, version, commit, date string) {
	commit, date = Commit(commit, date)
	unknown := func(s string) string {
		if s == "" {
			return "unknown"
		}
		return s
	}
	fmt.Fprintf(w, "%s v%s\n", program, version)
	fmt.Fprintf(w, "commit:  %s\n", unknown(commit))
	fmt.Fprintf(w, "date:    %s\n", unknown(date))
	fmt.Fprintf(w, "go:      %s %s/%s\n", runtime.Version(), runtime.GOOS, runtime.GOARCH)
	fmt.Fprintln(w)
	fmt.Fprintln(w, "InterGuard, a fork of wireguard-go: https://github.com/gilles67/interguard")
	fmt.Fprintln(w, "Not affiliated with the WireGuard project. See LICENSE and NOTICE.")
}

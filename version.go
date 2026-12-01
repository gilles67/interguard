/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package main

import (
	"fmt"
	"io"
	"runtime"
	"runtime/debug"
)

// Version, Commit and Date describe the build. Release builds set them with
//
//	-ldflags "-X main.Version=0.1.0 -X main.Commit=e1af656 -X main.Date=2026-12-01T10:00:00Z"
//
// (see the Makefile and .goreleaser.yaml). Date is the commit date, so that
// building the same commit twice gives the same binary. A plain `go build`
// keeps the Version below and takes Commit and Date from the VCS stamp that
// Go embeds in the binary.
var (
	Version = "0.1.0-dev"
	Commit  = ""
	Date    = ""
)

// buildCommit returns Commit and Date, or the VCS stamp of the build when
// they were not set with -ldflags.
func buildCommit() (commit, date string) {
	commit, date = Commit, Date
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

// printVersion implements `interguard version`.
func printVersion(w io.Writer) {
	commit, date := buildCommit()
	unknown := func(s string) string {
		if s == "" {
			return "unknown"
		}
		return s
	}
	fmt.Fprintf(w, "interguard v%s\n", Version)
	fmt.Fprintf(w, "commit:  %s\n", unknown(commit))
	fmt.Fprintf(w, "date:    %s\n", unknown(date))
	fmt.Fprintf(w, "go:      %s %s/%s\n", runtime.Version(), runtime.GOOS, runtime.GOARCH)
	fmt.Fprintln(w)
	fmt.Fprintln(w, "InterGuard, a fork of wireguard-go: https://github.com/gilles67/interguard")
	fmt.Fprintln(w, "Not affiliated with the WireGuard project. See LICENSE and NOTICE.")
}

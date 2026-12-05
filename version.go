/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package main

import (
	"io"

	"github.com/gilles67/interguard/buildinfo"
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
	Version = "0.2.0-dev"
	Commit  = ""
	Date    = ""
)

// printVersion implements `interguard version`.
func printVersion(w io.Writer) {
	buildinfo.Print(w, "interguard", Version, Commit, Date)
}

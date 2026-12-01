/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestPrintVersion(t *testing.T) {
	defer func(v, c, d string) { Version, Commit, Date = v, c, d }(Version, Commit, Date)
	Version, Commit, Date = "0.1.0", "e1af6565cf78", "2026-12-01T10:00:00Z"

	var b bytes.Buffer
	printVersion(&b)
	out := b.String()
	for _, want := range []string{
		"interguard v0.1.0\n",
		"commit:  e1af6565cf78\n",
		"date:    2026-12-01T10:00:00Z\n",
		"Not affiliated with the WireGuard project",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("version output lacks %q:\n%s", want, out)
		}
	}
}

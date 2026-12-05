//go:build !windows

/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package main

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/gilles67/interguard/config"
)

// TestExampleConfigs loads every hub config of examples/ (files with a [Hub]
// section), as interguard check does from its directory: key files
// included, so the examples stay valid.
func TestExampleConfigs(t *testing.T) {
	n := 0
	err := filepath.WalkDir("examples", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || filepath.Ext(path) != ".conf" {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if !bytes.Contains(b, []byte("\n[Hub]")) {
			return nil // a standard WireGuard file of a remote site, or FRR
		}
		n++
		if _, err := config.Load(path); err != nil {
			t.Errorf("%v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if n < 9 { // examples/wan1.conf, multi-wan (2), mesh (6)
		t.Errorf("only %d hub configs found in examples/", n)
	}
}

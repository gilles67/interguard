/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package config

import (
	"bufio"
	"cmp"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Problem is one error found in a config file.
type Problem struct {
	Line int // 0 when the problem is not tied to a line
	Msg  string
}

// Error lists every problem found in a config file. Load and Parse return
// it, so that all problems can be fixed in one go.
type Error struct {
	File     string
	Problems []Problem

	warnings []Problem // moved to Config.Warnings when the config is valid
}

func (e *Error) Error() string {
	var b strings.Builder
	for i, p := range e.Problems {
		if i > 0 {
			b.WriteByte('\n')
		}
		if p.Line > 0 {
			fmt.Fprintf(&b, "%s:%d: %s", e.File, p.Line, p.Msg)
		} else {
			fmt.Fprintf(&b, "%s: %s", e.File, p.Msg)
		}
	}
	return b.String()
}

func (e *Error) add(line int, format string, args ...any) {
	e.Problems = append(e.Problems, Problem{Line: line, Msg: fmt.Sprintf(format, args...)})
}

// warn records a problem that does not make the config invalid.
func (e *Error) warn(line int, format string, args ...any) {
	e.warnings = append(e.warnings, Problem{Line: line, Msg: fmt.Sprintf(format, args...)})
}

func sortProblems(p []Problem) {
	// File order; problems without a line come last.
	slices.SortStableFunc(p, func(a, b Problem) int {
		return cmp.Compare(sortLine(a.Line), sortLine(b.Line))
	})
}

// entry is one "Key = Value" line.
type entry struct {
	key   string // as written, for messages
	value string
	line  int
}

// section is one [Name] block and its entries, in file order.
type section struct {
	name    string // canonical name: "Hub" or "Peer"
	line    int
	entries []entry
}

// Load reads and validates the config file at path.
func Load(path string) (*Config, error) {
	f, err := os.Open(path) // #nosec G304 -- the config file, chosen by the administrator
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return Parse(f, path)
}

// Parse reads and validates a config. name is used in error messages, and
// relative key file paths are relative to its directory. On failure the
// error is an *Error listing every problem found.
func Parse(r io.Reader, name string) (*Config, error) {
	e := &Error{File: name}
	sections, err := readSections(r, e)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	cfg := build(sections, filepath.Dir(name), e)
	if len(e.Problems) > 0 {
		sortProblems(e.Problems)
		return nil, e
	}
	sortProblems(e.warnings)
	cfg.Warnings = e.warnings
	return cfg, nil
}

func sortLine(n int) int {
	if n == 0 {
		return math.MaxInt
	}
	return n
}

// readSections splits the file into sections. Syntax problems are added to e;
// the returned error is only for I/O failures.
func readSections(r io.Reader, e *Error) ([]section, error) {
	var sections []section
	sc := bufio.NewScanner(r)
	for n := 1; sc.Scan(); n++ {
		line := sc.Text()
		// As in wg-quick, '#' starts a comment anywhere on the line.
		// Base64 keys never contain '#'.
		if i := strings.IndexByte(line, '#'); i >= 0 {
			line = line[:i]
		}
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}

		if strings.HasPrefix(line, "[") {
			if !strings.HasSuffix(line, "]") {
				e.add(n, "malformed section header %q: expected [Hub] or [Peer]", line)
				// Still open a section, so its keys are not reported as orphans.
				sections = append(sections, section{line: n})
				continue
			}
			name := strings.TrimSpace(line[1 : len(line)-1])
			switch strings.ToLower(name) {
			case "hub":
				name = "Hub"
			case "peer":
				name = "Peer"
			case "interface":
				e.add(n, "unknown section [%s]: InterGuard uses [Hub] instead of [Interface]", name)
				name = ""
			default:
				e.add(n, "unknown section [%s]: expected [Hub] or [Peer]", name)
				name = ""
			}
			sections = append(sections, section{name: name, line: n})
			continue
		}

		key, value, ok := strings.Cut(line, "=")
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		if !ok || key == "" {
			e.add(n, "expected \"Key = Value\", got %q", line)
			continue
		}
		if len(sections) == 0 {
			e.add(n, "%s is outside any section: put it under [Hub] or [Peer]", key)
			continue
		}
		s := &sections[len(sections)-1]
		s.entries = append(s.entries, entry{key: key, value: value, line: n})
	}
	return sections, sc.Err()
}

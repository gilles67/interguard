/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package config

import (
	"bufio"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
)

// EnvPath returns the environment file of the hub whose config is at
// confPath: HUB.env next to HUB.conf, as read by interguard@.service. It
// returns "" when confPath does not end in ".conf".
func EnvPath(confPath string) string {
	base, ok := strings.CutSuffix(confPath, ".conf")
	if !ok || strings.HasSuffix(base, "/") || base == "" {
		return ""
	}
	return base + ".env"
}

// ReadWANVRF returns WAN_VRF from the environment file at path, the VRF the
// hub's UDP socket lives in. A missing file or key gives "" and no error.
//
// The syntax is the part of systemd's EnvironmentFile= that matters here:
// KEY=value lines, comments starting with # or ;, spaces around the key and
// the value ignored, and the value optionally in single or double quotes.
// The last assignment wins.
func ReadWANVRF(path string) (string, error) {
	f, err := os.Open(path) // #nosec G304 -- HUB.env next to the hub's config file, chosen by the administrator
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer f.Close()

	var vrf string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || line[0] == '#' || line[0] == ';' {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok || strings.TrimSpace(key) != "WAN_VRF" {
			continue
		}
		value = strings.TrimSpace(value)
		if n := len(value); n >= 2 && (value[0] == '"' || value[0] == '\'') && value[n-1] == value[0] {
			value = value[1 : n-1]
		}
		vrf = value
	}
	if err := sc.Err(); err != nil {
		return "", fmt.Errorf("%s: %w", path, err)
	}
	return vrf, nil
}

// WANVRFWarnings returns a warning for OverlayVRF and for each peer VRF that
// names wanVRF, the hub's WAN VRF read from envFile. Peers that inherit
// OverlayVRF are covered by its warning.
func (c *Config) WANVRFWarnings(wanVRF, envFile string) []Problem {
	if wanVRF == "" {
		return nil
	}
	why := fmt.Sprintf("is also the hub's WAN VRF (WAN_VRF in %s). The overlay VRF is where the peer interfaces go and BGP runs; "+
		"the WAN VRF is where the hub's UDP socket lives. Use a different VRF for each, or the tunnels are routed into themselves", envFile)
	var out []Problem
	if c.Hub.OverlayVRF == wanVRF {
		out = append(out, Problem{Line: c.Hub.OverlayVRFLine, Msg: fmt.Sprintf("OverlayVRF %s %s", wanVRF, why)})
	}
	for _, p := range c.Peers {
		if !p.VRFInherited && p.VRF == wanVRF {
			out = append(out, Problem{Line: p.VRFLine, Msg: fmt.Sprintf("VRF %s of %s %s", wanVRF, p.Name, why)})
		}
	}
	return out
}

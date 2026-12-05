/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package iglog

import (
	"bytes"
	"errors"
	"testing"
	"time"
)

func TestFormat(t *testing.T) {
	for _, tt := range []struct {
		got, want string
	}{
		{Format("carrier up", "interface", "w1-paris", "reason", "handshake completed"),
			`carrier up interface=w1-paris reason="handshake completed"`},
		{Format("x", "error", errors.New(`bad "quote"`), "retry", 5*time.Second, "n", 3),
			`x error="bad \"quote\"" retry=5s n=3`},
		{Format("x", "to", "", "skip", nil, "eq", "a=b"), `x to="" eq="a=b"`},
		{Format("x", "odd"), `x EXTRA=odd`},
		{Format("x", "nl", "a\nb"), `x nl="a\nb"`},
	} {
		if tt.got != tt.want {
			t.Errorf("got  %s\nwant %s", tt.got, tt.want)
		}
	}
}

func TestLevels(t *testing.T) {
	for _, tt := range []struct {
		level string
		want  string
	}{
		{"silent", ""},
		{"", "INFO: i hub=wan1\nWARNING: w hub=wan1\nERROR: e hub=wan1\n"},
		{"error", "INFO: i hub=wan1\nWARNING: w hub=wan1\nERROR: e hub=wan1\n"},
		{"verbose", "DEBUG: d hub=wan1\nINFO: i hub=wan1\nWARNING: w hub=wan1\nERROR: e hub=wan1\n"},
		{"debug", "DEBUG: d hub=wan1\nINFO: i hub=wan1\nWARNING: w hub=wan1\nERROR: e hub=wan1\n"},
	} {
		var b bytes.Buffer
		l := New(&b, ParseLevel(tt.level), "wan1")
		l.Debug("d")
		l.Info("i")
		l.Warn("w")
		l.Error("e")
		if b.String() != tt.want {
			t.Errorf("LOG_LEVEL=%q:\n%s\nwant:\n%s", tt.level, b.String(), tt.want)
		}
	}
	var nilLogger *Logger
	nilLogger.Info("nothing") // no panic
}

func TestShortKey(t *testing.T) {
	if got := ShortKey("q/fHJtlDQ446VMIOXW1kulWKkJ3Q4ulH05MhdL1Bgvs="); got != "q/fHJtlD" {
		t.Errorf("got %q", got)
	}
}

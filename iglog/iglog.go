/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

// Package iglog writes InterGuard's own log lines:
//
//	LEVEL: message hub=wan1 key=value key="value with spaces"
//
// LEVEL is DEBUG, INFO, WARNING or ERROR. Keys are stable, so that lines can
// be filtered (journalctl -g 'interface=w1-paris'): hub, interface, peer
// (the first 8 characters of the base64 public key), reason, error, from, to,
// and a few others named after what they hold. Lines inherited from
// wireguard-go keep their own format.
//
// Never pass key material to a Logger.
package iglog

import (
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

// Level selects which lines are written.
type Level int

const (
	LevelSilent Level = iota // nothing
	LevelInfo                // ERROR, WARNING and INFO
	LevelDebug               // everything
)

// ParseLevel maps LOG_LEVEL to a Level, with the meaning it has always had
// for InterGuard's own lines: "silent" writes nothing, "verbose" and
// "debug" add DEBUG lines, anything else ("error", empty) writes ERROR,
// WARNING and INFO lines.
func ParseLevel(s string) Level {
	switch s {
	case "silent":
		return LevelSilent
	case "verbose", "debug":
		return LevelDebug
	}
	return LevelInfo
}

// Logger writes structured lines for one hub. It is safe for concurrent use.
// A nil *Logger discards everything.
type Logger struct {
	mu    sync.Mutex
	w     io.Writer
	level Level
	hub   string // empty: no hub key
}

// New returns a Logger writing to w. hub, if not empty, is added to every
// line as hub=NAME.
func New(w io.Writer, level Level, hub string) *Logger {
	return &Logger{w: w, level: level, hub: hub}
}

// Discard returns a Logger that writes nothing.
func Discard() *Logger { return nil }

func (l *Logger) Debug(msg string, kv ...any) { l.write(LevelDebug, "DEBUG", msg, kv) }
func (l *Logger) Info(msg string, kv ...any)  { l.write(LevelInfo, "INFO", msg, kv) }
func (l *Logger) Warn(msg string, kv ...any)  { l.write(LevelInfo, "WARNING", msg, kv) }
func (l *Logger) Error(msg string, kv ...any) { l.write(LevelInfo, "ERROR", msg, kv) }

func (l *Logger) write(min Level, label, msg string, kv []any) {
	if l == nil || l.level < min {
		return
	}
	if l.hub != "" {
		kv = append([]any{"hub", l.hub}, kv...)
	}
	line := label + ": " + Format(msg, kv...) + "\n"
	l.mu.Lock()
	defer l.mu.Unlock()
	_, _ = io.WriteString(l.w, line) // a log line that cannot be written cannot be reported either
}

// Format renders a message and its key=value pairs, without the level.
// Values containing spaces, quotes, '=' or control characters, and empty
// values, are quoted. Keys with a nil value are left out.
func Format(msg string, kv ...any) string {
	var b strings.Builder
	b.WriteString(msg)
	for i := 0; i+1 < len(kv); i += 2 {
		if kv[i+1] == nil {
			continue
		}
		b.WriteByte(' ')
		fmt.Fprint(&b, kv[i])
		b.WriteByte('=')
		b.WriteString(Value(kv[i+1]))
	}
	if len(kv)%2 == 1 {
		fmt.Fprintf(&b, " EXTRA=%s", Value(kv[len(kv)-1]))
	}
	return b.String()
}

// Value renders one value, quoted when needed.
func Value(v any) string {
	var s string
	switch v := v.(type) {
	case error:
		s = v.Error()
	case time.Duration:
		s = v.String()
	case string:
		s = v
	default:
		s = fmt.Sprint(v)
	}
	if s == "" || strings.IndexFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) || r == '"' || r == '=' || unicode.IsControl(r)
	}) >= 0 {
		return strconv.Quote(s)
	}
	return s
}

// ShortKey is how a peer appears in logs: the first 8 characters of its
// base64 public key.
func ShortKey(base64Key string) string {
	if len(base64Key) > 8 {
		return base64Key[:8]
	}
	return base64Key
}

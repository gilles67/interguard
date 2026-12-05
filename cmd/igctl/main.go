//go:build !windows

/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

// Command igctl controls InterGuard hubs: keys, state, live peer changes and
// reloads. It replaces wireguard-tools on a hub.
package main

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/gilles67/interguard/buildinfo"
)

// Version, Commit and Date describe the build; release builds set them with
// -ldflags, as for interguard (see the Makefile).
var (
	Version = "0.1.0-dev"
	Commit  = ""
	Date    = ""
)

// Exit statuses.
const (
	exitOK    = 0
	exitError = 1
	exitUsage = 2
)

// env is what a command reads and writes.
type env struct {
	stdin          io.Reader
	stdout, stderr io.Writer
}

type command struct {
	name  string
	usage string // after "igctl "
	help  string
	run   func(args []string, e *env) int
}

var commands []*command

func init() {
	commands = []*command{
		{"genkey", "genkey", genkeyHelp, runGenkey},
		{"pubkey", "pubkey", pubkeyHelp, runPubkey},
		{"genpsk", "genpsk", genpskHelp, runGenpsk},
		{"show", "show [--json] [HUB...]", showHelp, runShow},
		{"peer", "peer add|set|remove HUB ...", peerHelp, runPeer},
		{"reload", "reload HUB", reloadHelp, runReload},
		{"metrics", "metrics [--output FILE] [HUB...]", metricsHelp, runMetrics},
		{"exporter", "exporter [--listen ADDR:PORT] [HUB...]", exporterHelp, runExporter},
		{"version", "version", "Prints the version of igctl.\n", runVersion},
		{"help", "help [COMMAND]", "Prints the help of igctl, or of one command.\n", runHelp},
	}
}

func main() {
	os.Exit(run(os.Args[1:], &env{os.Stdin, os.Stdout, os.Stderr}))
}

func run(args []string, e *env) int {
	if len(args) == 0 {
		printUsage(e.stderr)
		return exitUsage
	}
	switch args[0] {
	case "-h", "--help":
		printUsage(e.stdout)
		return exitOK
	case "--version":
		return runVersion(nil, e)
	}
	c := lookup(args[0])
	if c == nil {
		fmt.Fprintf(e.stderr, "igctl: unknown command %q\n\n", args[0])
		printUsage(e.stderr)
		return exitUsage
	}
	for _, a := range args[1:] {
		if a == "--" {
			break
		}
		if a == "-h" || a == "--help" {
			printHelp(e.stdout, c)
			return exitOK
		}
	}
	return c.run(args[1:], e)
}

func lookup(name string) *command {
	for _, c := range commands {
		if c.name == name {
			return c
		}
	}
	return nil
}

func printUsage(w io.Writer) {
	fmt.Fprintln(w, "Usage: igctl COMMAND [ARGUMENTS]")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Commands:")
	for _, c := range commands {
		fmt.Fprintf(w, "  igctl %s\n", c.usage)
	}
	fmt.Fprintln(w)
	fmt.Fprintln(w, "`igctl COMMAND --help` describes a command. Exit status: 0 success, 1 error,")
	fmt.Fprintln(w, "2 wrong usage.")
}

func printHelp(w io.Writer, c *command) {
	fmt.Fprintf(w, "Usage: igctl %s\n\n%s", c.usage, c.help)
}

func runHelp(args []string, e *env) int {
	switch len(args) {
	case 0:
		printUsage(e.stdout)
		return exitOK
	case 1:
		if c := lookup(args[0]); c != nil {
			printHelp(e.stdout, c)
			return exitOK
		}
		fmt.Fprintf(e.stderr, "igctl help: unknown command %q\n", args[0])
	}
	return usage(e, lookup("help"))
}

func runVersion(args []string, e *env) int {
	if len(args) > 0 {
		return usage(e, lookup("version"))
	}
	buildinfo.Print(e.stdout, "igctl", Version, Commit, Date)
	return exitOK
}

// usage prints the usage line of c on stderr and returns exitUsage.
func usage(e *env, c *command) int {
	fmt.Fprintf(e.stderr, "Usage: igctl %s\n(igctl %s --help for details)\n", c.usage, c.name)
	return exitUsage
}

// option describes a --name option of a command.
type option struct {
	name     string // without the leading --
	hasValue bool
	list     bool // may be repeated
}

// options holds parsed options: the values of each option given, in order;
// options without a value have one empty value.
type options map[string][]string

func (o options) has(name string) bool { return len(o[name]) > 0 }

func (o options) get(name string) string {
	if v := o[name]; len(v) > 0 {
		return v[0]
	}
	return ""
}

// parseOptions splits args into options and positional arguments. Options
// are --name VALUE or --name=VALUE, anywhere before a "--".
func parseOptions(args []string, known []option) (options, []string, error) {
	opts := options{}
	var pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			pos = append(pos, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			pos = append(pos, a)
			continue
		}
		name, value, hasValue := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(a, "-"), "-"), "=")
		var o *option
		for j := range known {
			if known[j].name == name {
				o = &known[j]
			}
		}
		switch {
		case o == nil || !strings.HasPrefix(a, "--"):
			return nil, nil, fmt.Errorf("unknown option %s", a)
		case !o.hasValue && hasValue:
			return nil, nil, fmt.Errorf("option --%s takes no value", name)
		case o.hasValue && !hasValue:
			if i+1 == len(args) {
				return nil, nil, fmt.Errorf("option --%s needs a value", name)
			}
			i++
			value = args[i]
		}
		if opts.has(name) && !o.list {
			return nil, nil, fmt.Errorf("option --%s is given twice", name)
		}
		opts[name] = append(opts[name], value)
	}
	return opts, pos, nil
}

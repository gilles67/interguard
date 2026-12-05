//go:build !windows

/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package main

import (
	"encoding/hex"
	"fmt"
	"net"
	"net/netip"
	"os"
	"strings"
	"time"

	"github.com/gilles67/interguard/config"
	"github.com/gilles67/interguard/hub"
	"github.com/gilles67/interguard/hubctl"
	"github.com/gilles67/interguard/hubstate"
)

const peerHelp = `Changes one peer of a running hub, live, in one UAPI transaction:

  igctl peer add HUB --public-key KEY --interface NAME [OPTIONS]
  igctl peer set HUB (--public-key KEY | --interface NAME) [OPTIONS] [--replace-addresses]
  igctl peer remove HUB (--public-key KEY | --interface NAME)

The change is live only: the next reload or restart of the hub undoes it,
unless the hub's config file is changed too.

Options, checked with the rules of the [Peer] keys of the config file
(docs/configuration.md):

  --public-key KEY            PublicKey: the peer's public key (base64)
  --interface NAME            Interface: the name after the hub's Prefix
                              (set and remove also accept the full name)
  --endpoint HOST:PORT        Endpoint; a host name is resolved once, by igctl,
                              in the VRF igctl runs in
  --keepalive N|off           PersistentKeepalive, in seconds; with set and
                              without --dead-timeout, the dead timeout goes
                              back to its default for N
  --dead-timeout N|off        DeadTimeout, in seconds
  --address CIDR              Address of the interface, repeat for several; set
                              adds it to the addresses
  --replace-addresses         set only: the --address options replace all the
                              addresses (none given: remove them all)
  --mtu N                     MTU
  --vrf NAME|off              VRF; without it, add uses the hub's OverlayVRF
  --preshared-key-file PATH   PresharedKeyFile: a file written by igctl genpsk
  --up                        set only: bring the interface up again after it
                              was set down by hand (ip link set NAME down); the
                              hub leaves such an interface down until then

Examples:

  igctl peer add wan1 --public-key 0hiBD+5/... --interface nice \
      --endpoint 198.51.100.30:51820 --keepalive 25 --address 10.255.1.4/31
  igctl peer set wan1 --interface nice --mtu 1380
  igctl peer remove wan1 --interface nice
`

// peerOptions are the options of `igctl peer`, with the config key each
// one sets.
var peerOptions = []struct {
	option
	key string
}{
	{option{name: "public-key", hasValue: true}, "PublicKey"},
	{option{name: "interface", hasValue: true}, "Interface"},
	{option{name: "endpoint", hasValue: true}, "Endpoint"},
	{option{name: "keepalive", hasValue: true}, "PersistentKeepalive"},
	{option{name: "dead-timeout", hasValue: true}, "DeadTimeout"},
	{option{name: "address", hasValue: true, list: true}, "Address"},
	{option{name: "mtu", hasValue: true}, "MTU"},
	{option{name: "vrf", hasValue: true}, "VRF"},
	{option{name: "preshared-key-file", hasValue: true}, "PresharedKeyFile"},
	{option{name: "replace-addresses"}, ""},
	{option{name: "up"}, ""},
}

// changeOptions are the options that change a peer, in UAPI order.
var changeOptions = []string{"endpoint", "preshared-key-file", "keepalive", "dead-timeout", "mtu", "address", "vrf"}

// resolveUDP resolves endpoint host names; tests replace it.
var resolveUDP = net.ResolveUDPAddr

func runPeer(args []string, e *env) int {
	c := lookup("peer")
	if len(args) == 0 {
		return usage(e, c)
	}
	sub := args[0]
	var known []option
	for _, o := range peerOptions {
		switch {
		case sub == "remove" && o.name != "public-key" && o.name != "interface":
		case sub == "add" && (o.name == "replace-addresses" || o.name == "up"):
		default:
			known = append(known, o.option)
		}
	}
	if sub != "add" && sub != "set" && sub != "remove" {
		fmt.Fprintf(e.stderr, "igctl peer: unknown command %q\n", sub)
		return usage(e, c)
	}
	opts, pos, err := parseOptions(args[1:], known)
	if err == nil {
		err = checkPeerArgs(sub, opts, pos)
	}
	if err != nil {
		fmt.Fprintf(e.stderr, "igctl peer %s: %v\n", sub, err)
		return usage(e, c)
	}
	hubName := pos[0]

	h, err := hubstate.Query(hubName)
	if err != nil {
		fmt.Fprintln(e.stderr, err)
		return exitError
	}
	dir, _ := os.Getwd()
	plan, err := planPeer(sub, h, opts, dir)
	if err != nil {
		fmt.Fprintln(e.stderr, err)
		return exitError
	}
	for _, w := range plan.warnings {
		fmt.Fprintf(e.stderr, "Warning: %s: %s\n", plan.who, w.Msg)
	}
	for _, n := range plan.notes {
		fmt.Fprintf(e.stderr, "Note: %s\n", n)
	}
	if err := hubstate.Set(hubName, plan.uapi); err != nil {
		fmt.Fprintf(e.stderr, "%s: %v; the hub's log tells why (journalctl -u interguard@%s)\n", plan.who, err, hubName)
		return exitError
	}
	fmt.Fprintln(e.stdout, plan.done)
	fmt.Fprintf(e.stderr, "Note: live change only: the next reload or restart of hub %s undoes it, unless %s is changed too.\n",
		hubName, hubctl.ConfigPath(hubName))
	return exitOK
}

// checkPeerArgs checks the command line of `igctl peer SUB`, without
// looking at the values.
func checkPeerArgs(sub string, opts options, pos []string) error {
	switch {
	case len(pos) == 0:
		return fmt.Errorf("no hub given")
	case len(pos) > 1:
		return fmt.Errorf("unexpected argument %q (one hub at a time)", pos[1])
	}
	if err := hubctl.CheckName(pos[0]); err != nil {
		return err
	}
	byKey, byName := opts.has("public-key"), opts.has("interface")
	switch {
	case sub == "add" && (!byKey || !byName):
		return fmt.Errorf("--public-key and --interface are required")
	case sub != "add" && byKey == byName:
		return fmt.Errorf("give either --public-key or --interface")
	}
	if sub == "set" {
		changes := opts.has("replace-addresses") || opts.has("up")
		for _, o := range changeOptions {
			changes = changes || opts.has(o)
		}
		if !changes {
			return fmt.Errorf("nothing to change")
		}
	}
	return nil
}

// peerPlan is what an `igctl peer` command sends and prints.
type peerPlan struct {
	who      string // "hub wan1, peer w1-nice", for messages
	uapi     string // the set=1 transaction, without "set=1"
	done     string // printed on success
	warnings []config.Problem
	notes    []string
}

// planPeer checks a peer command against the hub's state and builds its UAPI
// transaction. Relative key file paths are relative to dir.
func planPeer(sub string, h *hubstate.Hub, opts options, dir string) (*peerPlan, error) {
	if sub == "add" {
		return planAdd(h, opts, dir)
	}
	cur, err := findPeer(h, opts)
	if err != nil {
		return nil, err
	}
	plan := &peerPlan{who: fmt.Sprintf("hub %s, peer %s", h.Name, peerName(cur))}
	key, _ := config.ParseKey(cur.PublicKey)
	if sub == "remove" {
		plan.uapi = "public_key=" + hex.EncodeToString(key[:]) + "\nremove=true\n"
		plan.done = fmt.Sprintf("hub %s: peer %s removed", h.Name, peerName(cur))
		if cur.Interface != "" {
			plan.done += ", interface " + cur.Interface + " deleted"
		}
		return plan, nil
	}
	return planSet(h, cur, opts, dir, plan)
}

func planAdd(h *hubstate.Hub, opts options, dir string) (*peerPlan, error) {
	name := h.Prefix + opts.get("interface")
	plan := &peerPlan{who: fmt.Sprintf("hub %s, peer %s", h.Name, name)}
	var settings []config.Setting
	for _, o := range peerOptions {
		for _, v := range opts[o.name] {
			if o.key != "" {
				settings = append(settings, config.Setting{Key: o.key, Value: v})
			}
		}
	}
	p, warnings, err := parse(h, settings, plan.who, dir)
	if err != nil {
		return nil, err
	}
	plan.warnings = warnings
	key := p.PublicKey.String()
	if key == h.PublicKey {
		return nil, fmt.Errorf("%s: the public key is the hub's own", plan.who)
	}
	for _, rp := range h.Peers {
		switch {
		case rp.PublicKey == key:
			return nil, fmt.Errorf("%s: hub %s already has peer %s (interface %s); change it with igctl peer set",
				plan.who, h.Name, key, or(rp.Interface, "none"))
		case rp.Interface == p.Name:
			return nil, fmt.Errorf("%s: interface %s is already used by peer %s", plan.who, p.Name, rp.PublicKey)
		}
	}
	if err := resolve(p, plan); err != nil {
		return nil, err
	}
	plan.uapi = hub.PeerUAPI(p)
	plan.done = fmt.Sprintf("hub %s: peer %s added, interface %s", h.Name, key, p.Name)
	return plan, nil
}

func planSet(h *hubstate.Hub, cur *hubstate.Peer, opts options, dir string, plan *peerPlan) (*peerPlan, error) {
	if cur.Link == nil || cur.Interface == "" {
		return nil, fmt.Errorf("%s: the peer has no interface of its own", plan.who)
	}
	// The peer as it will be: its running state with the options on top,
	// checked as a whole with the rules of the config file.
	l := cur.Link
	val := func(opt, current string) []config.Setting {
		if opts.has(opt) {
			current = opts.get(opt)
		}
		if current == "" {
			return nil
		}
		return []config.Setting{{Key: optionKey(opt), Value: current}}
	}
	offOr := func(n int) string {
		if n == 0 {
			return "off"
		}
		return fmt.Sprint(n)
	}
	settings := []config.Setting{
		{Key: "PublicKey", Value: cur.PublicKey},
		{Key: "Interface", Value: strings.TrimPrefix(cur.Interface, h.Prefix)},
	}
	settings = append(settings, val("endpoint", cur.Endpoint)...)
	settings = append(settings, val("keepalive", offOr(cur.PersistentKeepalive))...)
	if opts.has("dead-timeout") || !opts.has("keepalive") {
		// With a new keepalive alone, the dead timeout takes its default.
		settings = append(settings, val("dead-timeout", offOr(int(l.DeadTimeout/time.Second)))...)
	}
	settings = append(settings, val("mtu", fmt.Sprint(l.MTU))...)
	if !opts.has("replace-addresses") {
		for _, a := range l.Addresses {
			settings = append(settings, config.Setting{Key: "Address", Value: a.String()})
		}
	}
	for _, a := range opts["address"] {
		settings = append(settings, config.Setting{Key: "Address", Value: a})
	}
	vrf := ""
	if !l.VRFInherited {
		vrf = or(l.VRF, "off")
	}
	settings = append(settings, val("vrf", vrf)...)
	settings = append(settings, val("preshared-key-file", "")...)

	p, warnings, err := parse(h, settings, plan.who, dir)
	if err != nil {
		return nil, err
	}
	plan.warnings = warnings
	if err := resolve(p, plan); err != nil {
		return nil, err
	}

	var b strings.Builder
	line := func(k, v string) { b.WriteString(k + "=" + v + "\n") }
	line("public_key", hex.EncodeToString(p.PublicKey[:]))
	line("update_only", "true")
	var changed []string
	for _, o := range changeOptions {
		if !opts.has(o) && !(o == "address" && opts.has("replace-addresses")) &&
			!(o == "dead-timeout" && opts.has("keepalive")) {
			continue
		}
		changed = append(changed, optionKey(o))
		switch o {
		case "endpoint":
			line("endpoint", p.Endpoint)
		case "preshared-key-file":
			line("preshared_key", hex.EncodeToString(p.PresharedKey[:]))
			changed[len(changed)-1] = "PresharedKey"
		case "keepalive":
			line("persistent_keepalive_interval", fmt.Sprint(p.PersistentKeepalive))
		case "dead-timeout":
			line("dead_timeout", fmt.Sprint(int(p.DeadTimeout/time.Second)))
		case "mtu":
			line("mtu", fmt.Sprint(p.MTU))
		case "address":
			added := p.Addresses
			if opts.has("replace-addresses") {
				line("replace_addresses", "true")
			} else {
				added = added[len(added)-len(opts["address"]):]
			}
			for _, a := range added {
				line("address", a.String())
			}
		case "vrf":
			line("vrf", or(p.VRF, "off"))
		}
	}
	if opts.has("up") {
		// The same interface name again brings the interface up.
		line("interface_name", strings.TrimPrefix(cur.Interface, h.Prefix))
		changed = append(changed, "brought up")
		if vrf, ok := strings.CutPrefix(cur.CarrierReason, "VRF "); ok && strings.HasSuffix(vrf, " missing") {
			plan.notes = append(plan.notes, fmt.Sprintf("%s: the interface stays down until VRF %s exists", plan.who, strings.TrimSuffix(vrf, " missing")))
		}
	}
	plan.uapi = b.String()
	plan.done = fmt.Sprintf("hub %s: peer %s changed: %s", h.Name, cur.Interface, strings.Join(changed, ", "))
	return plan, nil
}

// parse checks a peer of hub h given as settings, with config.ParsePeer.
func parse(h *hubstate.Hub, settings []config.Setting, who, dir string) (*config.Peer, []config.Problem, error) {
	return config.ParsePeer(settings, config.Hub{Prefix: h.Prefix, OverlayVRF: h.OverlayVRF}, who, dir)
}

// resolve turns an endpoint host name into an address, once: the hub only
// resolves the host names of its config file.
func resolve(p *config.Peer, plan *peerPlan) error {
	if p.Endpoint == "" {
		return nil
	}
	if _, err := netip.ParseAddrPort(p.Endpoint); err == nil {
		return nil
	}
	addr, err := resolveUDP("udp", p.Endpoint)
	if err != nil {
		return fmt.Errorf("%s: endpoint %s does not resolve: %v", plan.who, p.Endpoint, err)
	}
	ap := addr.AddrPort()
	ap = netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port())
	plan.notes = append(plan.notes, fmt.Sprintf("endpoint %s resolved to %s by igctl, in the VRF igctl runs in; it is not resolved again", p.Endpoint, ap))
	p.Endpoint = ap.String()
	return nil
}

// findPeer finds the peer named by --public-key or --interface.
func findPeer(h *hubstate.Hub, opts options) (*hubstate.Peer, error) {
	if opts.has("public-key") {
		k, err := config.ParseKey(opts.get("public-key"))
		if err != nil {
			return nil, fmt.Errorf("hub %s: --public-key: %v", h.Name, err)
		}
		for i := range h.Peers {
			if h.Peers[i].PublicKey == k.String() {
				return &h.Peers[i], nil
			}
		}
		return nil, fmt.Errorf("hub %s has no peer %s", h.Name, k)
	}
	name := opts.get("interface")
	for _, full := range []string{h.Prefix + name, name} {
		for i := range h.Peers {
			if full != "" && h.Peers[i].Interface == full {
				return &h.Peers[i], nil
			}
		}
	}
	return nil, fmt.Errorf("hub %s has no peer with interface %s", h.Name, h.Prefix+name)
}

func peerName(p *hubstate.Peer) string { return or(p.Interface, p.PublicKey) }

func optionKey(name string) string {
	for _, o := range peerOptions {
		if o.name == name {
			return o.key
		}
	}
	return ""
}

func runReload(args []string, e *env) int {
	if len(args) != 1 || strings.HasPrefix(args[0], "-") {
		return usage(e, lookup("reload"))
	}
	return hubctl.Reload(args[0], e.stdout, e.stderr)
}

const reloadHelp = `Reloads the hub's config file, like interguard reload HUB and
systemctl reload interguard@HUB, and prints the result. Only the differences
are applied; peers that did not change keep their session. An invalid file is
refused as a whole and the hub keeps running.
`

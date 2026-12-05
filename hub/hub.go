/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

// Package hub runs an InterGuard hub from a config.Config: one device with
// one UDP socket and one private key, and one network interface per peer.
package hub

import (
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/gilles67/interguard/config"
	"github.com/gilles67/interguard/conn"
	"github.com/gilles67/interguard/device"
	"github.com/gilles67/interguard/iglog"
)

// Hub is a running hub.
type Hub struct {
	dev  *device.Device
	name string
	log  *iglog.Logger
	res  *resolver // endpoints given by host name
	stop chan struct{}
	once sync.Once

	reloadMu sync.Mutex     // serializes reloads
	cfg      *config.Config // the config the hub runs, guarded by reloadMu
}

// Options configures Start.
type Options struct {
	// Name is the hub's name (wan1), for messages.
	Name string
	// Logger receives the logs of the device code inherited from
	// wireguard-go, in its own format. Required.
	Logger *device.Logger
	// Log receives InterGuard's own lines (carrier, reload, resolver).
	// Nil: discarded.
	Log *iglog.Logger
	// WANVRF is the VRF the hub runs in, for DNS messages. Empty: default.
	WANVRF string
}

// Start creates the device and configures it through UAPI, the same path as
// live changes: key, port, peers, and one interface per peer (created by the
// device's InterfaceManager). Then it brings the device up. On error,
// everything created so far is removed.
func Start(cfg *config.Config, opts Options) (*Hub, error) {
	logger := opts.Logger
	log := opts.Log

	if err := checkFreeNames(cfg); err != nil {
		return nil, err
	}
	uapi := uapiConfig(cfg)

	dev := device.NewDevice(nil, conn.NewDefaultBind(), logger)
	dev.SetInterfaceManager(newLinkManager(log))
	if err := dev.IpcSet(uapi); err != nil {
		dev.Close() // also closes the TUNs attached so far
		return nil, fmt.Errorf("unable to configure device: %w", unwrapIPC(err))
	}

	if err := dev.Up(); err != nil {
		dev.Close()
		return nil, fmt.Errorf("unable to bring device up: %w", err)
	}
	name := opts.Name
	if name == "" {
		name = "HUB"
	}
	h := &Hub{dev: dev, name: name, log: log, cfg: cfg, stop: make(chan struct{})}

	// Endpoints given by host name are resolved in the background: a name
	// that does not resolve never stops the hub.
	h.res = newResolver(devEndpoints{dev}, net.ResolveUDPAddr, time.Now, log, opts.WANVRF)
	fresh := map[config.Key]bool{}
	for _, p := range cfg.Peers {
		fresh[p.PublicKey] = true
	}
	h.res.sync(cfg, fresh)
	go h.res.run(h.stop)
	// Interfaces changed from outside are restored (restore.go).
	go h.watchLinks(h.stop)
	go func() {
		<-dev.Wait()
		h.stopResolver()
	}()
	return h, nil
}

func (h *Hub) stopResolver() { h.once.Do(func() { close(h.stop) }) }

// devEndpoints gives the resolver access to the device through UAPI.
type devEndpoints struct{ dev *device.Device }

func (d devEndpoints) handshakes() (map[config.Key]time.Time, error) {
	get, err := d.dev.IpcGet()
	if err != nil {
		return nil, unwrapIPC(err)
	}
	rs, err := parseRunning(get)
	if err != nil {
		return nil, err
	}
	return rs.handshakes, nil
}

func (d devEndpoints) setEndpoint(k config.Key, ep netip.AddrPort) error {
	// update_only: a peer removed meanwhile is not created again.
	err := d.dev.IpcSet("public_key=" + hex.EncodeToString(k[:]) + "\nupdate_only=true\nendpoint=" + ep.String() + "\n")
	return unwrapIPC(err)
}

// unwrapIPC drops the "IPC error -22: " prefix of UAPI errors.
func unwrapIPC(err error) error {
	var ipcErr *device.IPCError
	if errors.As(err, &ipcErr) {
		return ipcErr.Unwrap()
	}
	return err
}

// Reload brings the running hub to cfg, changing only what differs: other
// peers keep their interface, session and carrier. It logs each change and
// returns a one-line summary. Settings that need a restart, or a failed
// check before any change, make it fail without changing anything. If
// applying fails halfway, the error says what was applied and what was not.
// Reloads are serialized.
func (h *Hub) Reload(cfg *config.Config) (string, error) {
	h.reloadMu.Lock()
	defer h.reloadMu.Unlock()

	if fixed := fixedFieldsChanged(h.cfg, cfg); len(fixed) > 0 {
		return "", fmt.Errorf("%s changed: restart the hub (systemctl restart interguard@%s)", strings.Join(fixed, ", "), h.name)
	}
	get, err := h.dev.IpcGet()
	if err != nil {
		return "", fmt.Errorf("unable to read the running state: %w", unwrapIPC(err))
	}
	run, err := parseRunning(get)
	if err != nil {
		return "", err
	}
	plan := planReload(h.cfg, cfg, run)
	if err := checkReload(plan); err != nil {
		return "", fmt.Errorf("%w; nothing changed", err)
	}

	for i, a := range plan.actions {
		if a.uapi != "" {
			if err := h.dev.IpcSet(a.uapi); err != nil {
				return "", h.reloadFailed(plan, i, unwrapIPC(err))
			}
		}
		if a.removes != "" {
			// Free the name before a later step creates it again.
			if err := waitLinkGone(a.removes, 5*time.Second); err != nil {
				return "", h.reloadFailed(plan, i, err)
			}
		}
		h.log.Info("reload: "+a.msg, a.kv...)
	}
	h.cfg = cfg
	fresh := map[config.Key]bool{}
	for _, a := range plan.actions {
		if a.kind == actAdd {
			fresh[a.key] = true
		}
	}
	h.res.sync(cfg, fresh) // resolves new and changed host names now
	return plan.summary(), nil
}

// reloadFailed logs which steps of plan were applied (before failed) and
// which were not, and returns the error to report.
func (h *Hub) reloadFailed(plan *reloadPlan, failed int, err error) error {
	n := len(plan.actions)
	what := plan.actions[failed].String()
	h.log.Error("reload failed", "step", fmt.Sprintf("%d/%d", failed+1, n), "action", what, "error", err)
	for i, a := range plan.actions {
		state := "applied"
		switch {
		case i == failed:
			state = "failed, maybe partly applied"
		case i > failed:
			state = "not applied"
		}
		h.log.Error("reload step "+state, append([]any{"step", fmt.Sprintf("%d/%d", i+1, n), "action", a.msg}, a.kv...)...)
	}
	return fmt.Errorf("failed at step %d of %d (%s): %v; %d steps applied, %d not applied (see the log); "+
		"fix the file and reload again", failed+1, n, what, err, failed, n-failed-1)
}

// Device returns the hub's device, to serve the UAPI socket.
func (h *Hub) Device() *device.Device { return h.dev }

// Wait returns a channel closed when the hub's device is closed.
func (h *Hub) Wait() chan struct{} { return h.dev.Wait() }

// Close stops the hub and deletes its interfaces.
func (h *Hub) Close() {
	h.stopResolver()
	h.dev.Close()
}

// resolveFunc resolves a "host:port" endpoint, like net.ResolveUDPAddr.
type resolveFunc func(network, address string) (*net.UDPAddr, error)

// uapiConfig builds the whole UAPI "set" configuration of the hub, its
// interfaces included. In each peer, interface_name comes last, so that the
// interface is created with its MTU, VRF and addresses. Endpoints with a host
// name are left to the resolver.
func uapiConfig(cfg *config.Config) string {
	var b strings.Builder
	line := func(key, value string) {
		b.WriteString(key)
		b.WriteByte('=')
		b.WriteString(value)
		b.WriteByte('\n')
	}

	line("private_key", hex.EncodeToString(cfg.Hub.PrivateKey[:]))
	line("listen_port", fmt.Sprint(cfg.Hub.ListenPort))
	line("fwmark", fmt.Sprint(cfg.Hub.FwMark))
	line("replace_peers", "true")
	line("prefix", cfg.Hub.Prefix)
	line("overlay_vrf", cfg.Hub.OverlayVRF)
	for i := range cfg.Peers {
		writePeer(&b, &cfg.Peers[i])
	}
	return b.String()
}

// writePeer writes the UAPI lines that create a peer and its interface.
// interface_name comes last, so that the interface is created with its MTU,
// VRF and addresses. An Endpoint given by host name is left out: the
// resolver sets it.
func writePeer(b *strings.Builder, p *config.Peer) {
	line := func(key, value string) {
		b.WriteString(key)
		b.WriteByte('=')
		b.WriteString(value)
		b.WriteByte('\n')
	}
	line("public_key", hex.EncodeToString(p.PublicKey[:]))
	if !p.PresharedKey.IsZero() {
		line("preshared_key", hex.EncodeToString(p.PresharedKey[:]))
	}
	if p.Endpoint != "" && !isHostEndpoint(p.Endpoint) {
		line("endpoint", p.Endpoint)
	}
	line("persistent_keepalive_interval", fmt.Sprint(p.PersistentKeepalive))
	line("dead_timeout", fmt.Sprint(int(p.DeadTimeout/time.Second)))
	line("mtu", fmt.Sprint(p.MTU))
	for _, a := range p.Addresses {
		line("address", a.String())
	}
	switch {
	case p.VRFInherited: // no vrf line: the peer is new, so it inherits
	case p.VRF == "":
		line("vrf", "off")
	default:
		line("vrf", p.VRF)
	}
	line("interface_name", p.Interface)
}

// PeerUAPI returns the UAPI set lines that add the peer p and create its
// interface, as at start (igctl peer add). An Endpoint given by host name is
// left out.
func PeerUAPI(p *config.Peer) string {
	var b strings.Builder
	writePeer(&b, p)
	return b.String()
}

// resolveEndpoint turns "host:port" into an IP address and port. IPv4
// addresses are unmapped, so that they use the IPv4 socket.
func resolveEndpoint(endpoint string, resolve resolveFunc) (netip.AddrPort, error) {
	if ap, err := netip.ParseAddrPort(endpoint); err == nil {
		return ap, nil
	}
	addr, err := resolve("udp", endpoint)
	if err != nil {
		return netip.AddrPort{}, err
	}
	ap := addr.AddrPort()
	return netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port()), nil
}

/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

// Package hub runs an InterGuard hub from a config.Config: one device with
// one UDP socket and one private key, and one network interface per peer.
package hub

import (
	"encoding/hex"
	"fmt"
	"net"
	"net/netip"
	"strings"

	"github.com/gilles67/interguard/config"
	"github.com/gilles67/interguard/conn"
	"github.com/gilles67/interguard/device"
	"github.com/gilles67/interguard/tun"
)

// Hub is a running hub.
type Hub struct {
	dev *device.Device
}

// Options configures Start.
type Options struct {
	// Logger receives the device logs. Required.
	Logger *device.Logger
	// Infof receives state changes worth showing by default, such as carrier
	// changes. Nil: Logger.Verbosef.
	Infof func(format string, args ...any)
}

// Start creates the device, configures its key, port and peers, creates and
// configures one interface per peer, and brings the device up. On error,
// everything created so far is removed.
func Start(cfg *config.Config, opts Options) (*Hub, error) {
	logger := opts.Logger
	infof := opts.Infof
	if infof == nil {
		infof = logger.Verbosef
	}

	if err := checkFreeNames(cfg); err != nil {
		return nil, err
	}
	uapi, err := uapiConfig(cfg, net.ResolveUDPAddr)
	if err != nil {
		return nil, err
	}

	dev := device.NewDevice(nil, conn.NewDefaultBind(), logger)
	if err := dev.IpcSet(uapi); err != nil {
		dev.Close()
		return nil, fmt.Errorf("unable to configure device: %w", err)
	}

	for i := range cfg.Peers {
		p := &cfg.Peers[i]
		if err := addInterface(dev, p, infof); err != nil {
			dev.Close() // also closes the TUNs attached so far
			return nil, fmt.Errorf("interface %s: %w", p.Name, err)
		}
		logger.Verbosef("Interface %s created", p.Name)
	}

	if err := dev.Up(); err != nil {
		dev.Close()
		return nil, fmt.Errorf("unable to bring device up: %w", err)
	}
	return &Hub{dev: dev}, nil
}

// addInterface creates the peer's TUN, hands it to the device (carrier down),
// then sets its MTU, VRF and addresses and brings it up. Carrier changes are
// reported to infof.
func addInterface(dev *device.Device, p *config.Peer, infof func(string, ...any)) error {
	peer := dev.LookupPeer(device.NoisePublicKey(p.PublicKey))
	if peer == nil {
		return fmt.Errorf("peer %s not found in device", p.PublicKey)
	}
	name := p.Name
	peer.SetCarrierFunc(func(up bool, reason string) {
		state := "down"
		if up {
			state = "up"
		}
		infof("%s: carrier %s (%s)", name, state, reason)
	})
	peer.SetDeadTimeout(p.DeadTimeout)
	t, err := tun.CreateTUN(p.Name, p.MTU)
	if err != nil {
		return fmt.Errorf("unable to create TUN: %w", err)
	}
	peer.SetSourceFilter(p.AllowedIPs)
	if err := peer.AttachTUN(t); err != nil {
		t.Close()
		return err
	}
	// From here on the device owns t and closes it on error.
	return configureLink(p)
}

// Device returns the hub's device, to serve the UAPI socket.
func (h *Hub) Device() *device.Device { return h.dev }

// Wait returns a channel closed when the hub's device is closed.
func (h *Hub) Wait() chan struct{} { return h.dev.Wait() }

// Close stops the hub and deletes its interfaces.
func (h *Hub) Close() { h.dev.Close() }

// resolveFunc resolves a "host:port" endpoint, like net.ResolveUDPAddr.
type resolveFunc func(network, address string) (*net.UDPAddr, error)

// uapiConfig builds the UAPI "set" configuration for the device: everything
// but the interfaces. Endpoints with a host name are resolved here, since the
// device only accepts IP addresses.
func uapiConfig(cfg *config.Config, resolve resolveFunc) (string, error) {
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
	for _, p := range cfg.Peers {
		line("public_key", hex.EncodeToString(p.PublicKey[:]))
		if !p.PresharedKey.IsZero() {
			line("preshared_key", hex.EncodeToString(p.PresharedKey[:]))
		}
		if p.Endpoint != "" {
			ep, err := resolveEndpoint(p.Endpoint, resolve)
			if err != nil {
				return "", fmt.Errorf("interface %s: unable to resolve endpoint %s: %w", p.Name, p.Endpoint, err)
			}
			line("endpoint", ep.String())
		}
		line("persistent_keepalive_interval", fmt.Sprint(p.PersistentKeepalive))
	}
	return b.String(), nil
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

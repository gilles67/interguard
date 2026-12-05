//go:build !windows

/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package hubstate

import (
	"encoding/json"
	"time"
)

// SchemaVersion is the "schema" of the JSON output. Within 1.x, fields are
// only added; a change that removes or changes a field bumps it.
const SchemaVersion = 1

// The JSON form of the state, used by `interguard status --json` (and
// later `igctl show --json`). Names are snake_case, times RFC 3339 in UTC,
// bytes integers, and absent values null rather than missing.
type jsonDoc struct {
	Schema int       `json:"schema"`
	Time   string    `json:"time"`
	Hubs   []jsonHub `json:"hubs"`
}

type jsonHub struct {
	Name       string     `json:"name"`
	PID        *int       `json:"pid"`
	WANVRF     *string    `json:"wan_vrf"`
	PublicKey  *string    `json:"public_key"`
	ListenPort int        `json:"listen_port"`
	FwMark     *uint32    `json:"fwmark"`
	Prefix     *string    `json:"prefix"`
	OverlayVRF *string    `json:"overlay_vrf"`
	Peers      []jsonPeer `json:"peers"`
}

type jsonPeer struct {
	PublicKey                  string   `json:"public_key"`
	HasPresharedKey            bool     `json:"has_preshared_key"`
	Interface                  *string  `json:"interface"`
	Endpoint                   *string  `json:"endpoint"`
	LastHandshake              *string  `json:"last_handshake"`
	LastHandshakeSecondsAgo    *int64   `json:"last_handshake_seconds_ago"`
	RxBytes                    uint64   `json:"rx_bytes"`
	TxBytes                    uint64   `json:"tx_bytes"`
	PersistentKeepaliveSeconds int      `json:"persistent_keepalive_seconds"`
	DeadTimeoutSeconds         *int64   `json:"dead_timeout_seconds"`
	Carrier                    *string  `json:"carrier"`
	CarrierReason              *string  `json:"carrier_reason"`
	MTU                        *int     `json:"mtu"`
	Addresses                  []string `json:"addresses"`
	VRF                        *string  `json:"vrf"`
	VRFInherited               *bool    `json:"vrf_inherited"`
	AdminDown                  *bool    `json:"admin_down"`
}

// orNull returns nil for the zero value, a pointer to v otherwise.
func orNull[T comparable](v T) *T {
	var zero T
	if v == zero {
		return nil
	}
	return &v
}

// JSON renders hubs as the documented JSON document, indented, with a
// final newline. now is the time of the snapshot.
func JSON(hubs []*Hub, now time.Time) ([]byte, error) {
	doc := jsonDoc{Schema: SchemaVersion, Time: now.UTC().Format(time.RFC3339), Hubs: []jsonHub{}}
	for _, h := range hubs {
		jh := jsonHub{
			Name: h.Name, PID: orNull(h.PID), WANVRF: orNull(h.WANVRF), PublicKey: orNull(h.PublicKey),
			ListenPort: h.ListenPort, FwMark: orNull(h.FwMark), Prefix: orNull(h.Prefix), OverlayVRF: orNull(h.OverlayVRF),
			Peers: []jsonPeer{},
		}
		for _, p := range h.Peers {
			jp := jsonPeer{
				PublicKey: p.PublicKey, HasPresharedKey: p.HasPresharedKey,
				Interface: orNull(p.Interface), Endpoint: orNull(p.Endpoint),
				RxBytes: p.RxBytes, TxBytes: p.TxBytes, PersistentKeepaliveSeconds: p.PersistentKeepalive,
				Carrier: orNull(p.Carrier), CarrierReason: orNull(p.CarrierReason),
			}
			if !p.LastHandshake.IsZero() {
				t := p.LastHandshake.UTC().Format(time.RFC3339)
				ago := int64(now.Sub(p.LastHandshake).Round(time.Second) / time.Second)
				jp.LastHandshake, jp.LastHandshakeSecondsAgo = &t, &ago
			}
			if l := p.Link; l != nil {
				dead := int64(l.DeadTimeout / time.Second)
				jp.DeadTimeoutSeconds = &dead
				jp.MTU = &l.MTU
				jp.Addresses = []string{}
				for _, a := range l.Addresses {
					jp.Addresses = append(jp.Addresses, a.String())
				}
				jp.VRF = orNull(l.VRF)
				inherited := l.VRFInherited
				jp.VRFInherited = &inherited
				adminDown := l.AdminDown
				jp.AdminDown = &adminDown
			}
			jh.Peers = append(jh.Peers, jp)
		}
		doc.Hubs = append(doc.Hubs, jh)
	}
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

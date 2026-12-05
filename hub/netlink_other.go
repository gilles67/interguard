//go:build !linux

/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package hub

import (
	"errors"
	"time"

	"github.com/gilles67/interguard/config"
	"github.com/gilles67/interguard/device"
	"github.com/gilles67/interguard/iglog"
	"github.com/gilles67/interguard/tun"
)

var errNotLinux = errors.New("InterGuard hubs need Linux")

func checkFreeNames(cfg *config.Config) error { return nil }

type linkManager struct{}

func newLinkManager(*iglog.Logger) device.InterfaceManager { return linkManager{} }

func (linkManager) CreateTUN(*device.Peer, string, int) (tun.Device, error) { return nil, errNotLinux }
func (linkManager) ConfigureLink(string, device.LinkConfig, device.LinkConfig) error {
	return errNotLinux
}
func (linkManager) SetLinkUp(string) error { return errNotLinux }

func checkReload(*reloadPlan) error { return errNotLinux }

func waitLinkGone(string, time.Duration) error { return nil }

func (h *Hub) watchLinks(<-chan struct{}) {}

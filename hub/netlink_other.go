//go:build !linux

/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package hub

import (
	"errors"

	"github.com/gilles67/interguard/config"
)

func checkFreeNames(cfg *config.Config) error { return nil }

func configureLink(p *config.Peer) error {
	return errors.New("InterGuard hubs need Linux")
}

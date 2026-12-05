//go:build !linux && !windows

/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package hubstate

import "net"

// peerPID is only implemented on Linux, the only platform with VRFs.
func peerPID(c net.Conn) int { return 0 }

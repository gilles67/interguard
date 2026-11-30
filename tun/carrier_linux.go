/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package tun

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// SetCarrier turns the carrier of the TUN interface on or off with the
// TUNSETCARRIER ioctl (Linux 5.0 and later). Without carrier, the kernel
// reports NO-CARRIER, keeps the link's routes out of use and drops what is
// sent to it, so routing daemons see the link as down.
func (tun *NativeTun) SetCarrier(up bool) error {
	sc, err := tun.tunFile.SyscallConn()
	if err != nil {
		return err
	}
	value := 0
	if up {
		value = 1
	}
	var ioctlErr error
	// Control, unlike File().Fd(), keeps the descriptor non-blocking.
	err = sc.Control(func(fd uintptr) {
		ioctlErr = unix.IoctlSetPointerInt(int(fd), unix.TUNSETCARRIER, value)
	})
	if err != nil {
		return err
	}
	if ioctlErr != nil {
		return fmt.Errorf("TUNSETCARRIER: %w (needs Linux 5.0 or later)", ioctlErr)
	}
	return nil
}

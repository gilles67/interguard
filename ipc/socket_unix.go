//go:build linux || darwin || freebsd || openbsd

/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package ipc

// SocketDirectory returns the directory of UAPI sockets.
func SocketDirectory() string {
	return socketDirectory
}

// SocketPath returns the path of the UAPI socket of the named device.
func SocketPath(name string) string {
	return sockPath(name)
}

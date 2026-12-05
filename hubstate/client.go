//go:build !windows

/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package hubstate

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/gilles67/interguard/ipc"
)

// ErrNoHub is returned by QueryHubs when no hub runs.
var ErrNoHub = errors.New("no running hub")

// dial connects to the hub's UAPI socket. A hub that is not running gives
// an error naming the socket.
func dial(name string) (net.Conn, error) {
	path := ipc.SocketPath(name)
	c, err := net.DialTimeout("unix", path, 2*time.Second)
	switch {
	case err == nil:
		return c, nil
	case errors.Is(err, os.ErrNotExist):
		return nil, fmt.Errorf("hub %s is not running (no socket %s)", name, path)
	case errors.Is(err, syscall.ECONNREFUSED):
		return nil, fmt.Errorf("hub %s is not running (nothing listens on %s)", name, path)
	}
	return nil, fmt.Errorf("hub %s: %w", name, err)
}

// QueryHubs queries the named hubs, or every running InterGuard hub when
// names is empty; standard WireGuard devices and sockets that do not answer
// are then left out, and ErrNoHub is returned if none is left. The hubs that
// answered are returned with one error per hub that did not.
func QueryHubs(names []string) ([]*Hub, []error) {
	all := len(names) == 0
	if all {
		var err error
		if names, err = Names(); err != nil {
			return nil, []error{fmt.Errorf("unable to list hubs: %w", err)}
		}
	}
	var hubs []*Hub
	var errs []error
	for _, name := range names {
		h, err := Query(name)
		switch {
		case err != nil && !all:
			errs = append(errs, err)
		case err != nil:
		case all && !h.InterGuard: // a standard WireGuard device, not ours
		default:
			hubs = append(hubs, h)
		}
	}
	if all && len(hubs) == 0 {
		errs = append(errs, ErrNoHub)
	}
	return hubs, errs
}

// Set sends one UAPI set transaction (the lines after "set=1", each ending
// in a newline) to the named hub. The hub applies it as a whole or stops at
// the first line it refuses; its log tells why.
func Set(name, lines string) error {
	c, err := dial(name)
	if err != nil {
		return err
	}
	defer c.Close()
	if err := c.SetDeadline(time.Now().Add(30 * time.Second)); err != nil {
		return fmt.Errorf("hub %s: %w", name, err)
	}
	return set(c, name, lines)
}

func set(c io.ReadWriter, name, lines string) error {
	if _, err := io.WriteString(c, "set=1\n"+lines+"\n"); err != nil {
		return fmt.Errorf("hub %s: %w", name, err)
	}
	sc := bufio.NewScanner(c)
	for sc.Scan() {
		v, ok := strings.CutPrefix(sc.Text(), "errno=")
		if !ok {
			continue
		}
		// Negative in wireguard-go's replies, positive in others.
		n, err := strconv.ParseUint(strings.TrimPrefix(v, "-"), 10, 16)
		if err != nil {
			return fmt.Errorf("hub %s: invalid UAPI reply errno=%s", name, v)
		}
		if n == 0 {
			return nil
		}
		return fmt.Errorf("hub %s refused the change: %v (errno %d)", name, syscall.Errno(n), n)
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("hub %s: %w", name, err)
	}
	return fmt.Errorf("hub %s: no UAPI reply", name)
}

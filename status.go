//go:build !windows

/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package main

import (
	"bufio"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/gilles67/interguard/config"
	"github.com/gilles67/interguard/ipc"
	"golang.org/x/sys/unix"
)

// hubStatus is what a hub reports through UAPI get.
type hubStatus struct {
	name       string
	vrf        string // WAN VRF of the hub's process, "" for the default VRF
	publicKey  string // base64, empty if no private key
	listenPort int
	peers      []peerStatus
}

type peerStatus struct {
	publicKey     string // base64
	endpoint      string
	iface         string // empty for a peer without its own interface
	carrier       string // "up", "down", or empty
	carrierReason string
	lastHandshake time.Time // zero: never
	rxBytes       uint64
	txBytes       uint64
}

// runStatus implements `interguard status [HUB-NAME...]`. Without names, it
// shows every running hub. It returns the process exit code.
func runStatus(args []string, stdout, stderr io.Writer) int {
	names := args
	all := len(names) == 0
	if all {
		var err error
		if names, err = socketNames(); err != nil {
			fmt.Fprintf(stderr, "Unable to list hubs: %v\n", err)
			return 1
		}
	}

	code := 0
	shown := 0
	for _, name := range names {
		st, err := queryHub(name)
		if err != nil {
			if !all {
				fmt.Fprintf(stderr, "%s: %v\n", name, err)
				code = 1
			}
			continue
		}
		if all && !st.isHub() {
			continue // a standard WireGuard device, not ours
		}
		if shown > 0 {
			fmt.Fprintln(stdout)
		}
		printStatus(stdout, st, time.Now())
		shown++
	}
	if all && shown == 0 {
		fmt.Fprintln(stderr, "No running hub.")
		return 1
	}
	return code
}

// socketNames lists the UAPI sockets, sorted.
func socketNames() ([]string, error) {
	paths, err := filepath.Glob(filepath.Join(ipc.SocketDirectory(), "*.sock"))
	if err != nil {
		return nil, err
	}
	names := make([]string, len(paths))
	for i, p := range paths {
		names[i] = strings.TrimSuffix(filepath.Base(p), ".sock")
	}
	return names, nil
}

// queryHub sends a UAPI get to the named hub and parses the reply.
func queryHub(name string) (*hubStatus, error) {
	c, err := net.DialTimeout("unix", ipc.SocketPath(name), 2*time.Second)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("not running (no socket %s)", ipc.SocketPath(name))
		}
		return nil, err
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.WriteString(c, "get=1\n\n"); err != nil {
		return nil, err
	}
	st, err := parseStatus(name, c)
	if err != nil {
		return nil, err
	}
	if pid := peerPID(c); pid > 0 {
		st.vrf = processVRF(pid)
	}
	return st, nil
}

// peerPID returns the process ID at the other end of a unix socket.
func peerPID(c net.Conn) int {
	uc, ok := c.(*net.UnixConn)
	if !ok {
		return 0
	}
	sc, err := uc.SyscallConn()
	if err != nil {
		return 0
	}
	var pid int
	sc.Control(func(fd uintptr) {
		if cred, err := unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED); err == nil {
			pid = int(cred.Pid)
		}
	})
	return pid
}

// parseStatus parses a UAPI get reply, up to the blank line that ends it.
func parseStatus(name string, r io.Reader) (*hubStatus, error) {
	st := &hubStatus{name: name}
	var p *peerStatus
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			if p != nil {
				st.peers = append(st.peers, *p)
			}
			slices.SortFunc(st.peers, func(a, b peerStatus) int {
				return strings.Compare(a.iface+a.publicKey, b.iface+b.publicKey)
			})
			return st, nil
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			return nil, fmt.Errorf("unexpected UAPI line %q", line)
		}
		switch key {
		case "errno":
			if value != "0" {
				return nil, fmt.Errorf("UAPI error %s", value)
			}
		case "private_key":
			var sk config.SecretKey
			if b, err := hex.DecodeString(value); err == nil && len(b) == len(sk) {
				copy(sk[:], b)
				if pub, err := sk.PublicKey(); err == nil {
					st.publicKey = pub.String()
				}
			}
		case "listen_port":
			st.listenPort, _ = strconv.Atoi(value)
		case "public_key":
			if p != nil {
				st.peers = append(st.peers, *p)
			}
			p = &peerStatus{}
			if b, err := hex.DecodeString(value); err == nil {
				p.publicKey = base64.StdEncoding.EncodeToString(b)
			}
		}
		if p == nil {
			continue
		}
		switch key {
		case "endpoint":
			p.endpoint = value
		case "interface_name":
			p.iface = value
		case "carrier":
			p.carrier = value
		case "carrier_reason":
			p.carrierReason = value
		case "last_handshake_time_sec":
			if secs, _ := strconv.ParseInt(value, 10, 64); secs > 0 {
				p.lastHandshake = time.Unix(secs, 0)
			}
		case "rx_bytes":
			p.rxBytes, _ = strconv.ParseUint(value, 10, 64)
		case "tx_bytes":
			p.txBytes, _ = strconv.ParseUint(value, 10, 64)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return nil, errors.New("truncated UAPI reply")
}

// isHub reports whether the device is an InterGuard hub.
func (st *hubStatus) isHub() bool {
	for _, p := range st.peers {
		if p.iface != "" {
			return true
		}
	}
	return false
}

func printStatus(w io.Writer, st *hubStatus, now time.Time) {
	fmt.Fprintf(w, "hub %s", st.name)
	if st.vrf != "" {
		fmt.Fprintf(w, " (WAN VRF %s)", st.vrf)
	}
	if st.publicKey != "" {
		fmt.Fprintf(w, ": public key %s", st.publicKey)
	}
	if st.listenPort != 0 {
		fmt.Fprintf(w, ", port %d", st.listenPort)
	}
	fmt.Fprintln(w)
	if len(st.peers) == 0 {
		fmt.Fprintln(w, "  no peers")
		return
	}

	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "  INTERFACE\tSTATE\tLAST HANDSHAKE\tRECEIVED\tSENT\tENDPOINT\tPEER")
	for _, p := range st.peers {
		fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			orDash(p.iface), p.state(), since(p.lastHandshake, now),
			humanBytes(p.rxBytes), humanBytes(p.txBytes), orDash(p.endpoint), p.publicKey)
	}
	tw.Flush()
}

// state is "up", or "down (reason)".
func (p *peerStatus) state() string {
	switch {
	case p.carrier == "":
		return "-"
	case p.carrier == "down" && p.carrierReason != "":
		return "down (" + p.carrierReason + ")"
	default:
		return p.carrier
	}
}

func since(t, now time.Time) string {
	if t.IsZero() {
		return "never"
	}
	return now.Sub(t).Round(time.Second).String() + " ago"
}

func humanBytes(n uint64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := uint64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

//go:build !windows

/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/gilles67/interguard/hubstate"
)

// runStatus implements `interguard status [--json] [HUB-NAME...]`. Without
// names, it shows every running hub. It returns the process exit code. With
// --json, the JSON document (docs/operations.md, "Status") is printed even
// when some hubs fail, which are reported on stderr.
func runStatus(args []string, stdout, stderr io.Writer) int {
	asJSON := false
	var names []string
	for _, a := range args {
		switch {
		case a == "--json":
			asJSON = true
		case strings.HasPrefix(a, "-"):
			fmt.Fprintf(stderr, "Usage: %s status [--json] [HUB-NAME...]\n", os.Args[0])
			return 2
		default:
			names = append(names, a)
		}
	}
	code := 0
	hubs, errs := hubstate.QueryHubs(names)
	for _, err := range errs {
		if errors.Is(err, hubstate.ErrNoHub) {
			fmt.Fprintln(stderr, "No running hub.")
		} else {
			fmt.Fprintln(stderr, err)
		}
		code = 1
	}

	now := time.Now()
	if asJSON {
		b, err := hubstate.JSON(hubs, now)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		if _, err := stdout.Write(b); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		return code
	}
	for i, h := range hubs {
		if i > 0 {
			fmt.Fprintln(stdout)
		}
		printStatus(stdout, h, now)
	}
	return code
}

func printStatus(w io.Writer, st *hubstate.Hub, now time.Time) {
	fmt.Fprintf(w, "hub %s", st.Name)
	if st.WANVRF != "" {
		fmt.Fprintf(w, " (WAN VRF %s)", st.WANVRF)
	}
	if st.PublicKey != "" {
		fmt.Fprintf(w, ": public key %s", st.PublicKey)
	}
	if st.ListenPort != 0 {
		fmt.Fprintf(w, ", port %d", st.ListenPort)
	}
	fmt.Fprintln(w)
	if len(st.Peers) == 0 {
		fmt.Fprintln(w, "  no peers")
		return
	}

	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "  INTERFACE\tSTATE\tLAST HANDSHAKE\tRECEIVED\tSENT\tENDPOINT\tPEER")
	for _, p := range st.Peers {
		fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			orDash(p.Interface), peerState(&p), since(p.LastHandshake, now),
			humanBytes(p.RxBytes), humanBytes(p.TxBytes), orDash(p.Endpoint), p.PublicKey)
	}
	_ = tw.Flush() // stdout: nothing to do if it is gone
}

// peerState is "up", "down (reason)", or "admin down" for an interface set
// down by hand.
func peerState(p *hubstate.Peer) string {
	switch {
	case p.Link != nil && p.Link.AdminDown:
		return "admin down"
	case p.Carrier == "":
		return "-"
	case p.Carrier == "down" && p.CarrierReason != "":
		return "down (" + p.CarrierReason + ")"
	default:
		return p.Carrier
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

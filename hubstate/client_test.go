//go:build !windows

/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package hubstate

import (
	"bufio"
	"net"
	"strings"
	"testing"
)

func TestSet(t *testing.T) {
	for _, tc := range []struct{ reply, err string }{
		{"errno=0\n\n", ""},
		{"errno=-22\n\n", "hub wan1 refused the change: invalid argument (errno 22)"},
		{"errno=22\n\n", "hub wan1 refused the change: invalid argument (errno 22)"},
		{"", "hub wan1: no UAPI reply"},
	} {
		client, server := net.Pipe()
		got := make(chan string, 1)
		go func() {
			defer server.Close()
			var req strings.Builder
			sc := bufio.NewScanner(server)
			for sc.Scan() && sc.Text() != "" {
				req.WriteString(sc.Text() + "\n")
			}
			got <- req.String()
			server.Write([]byte(tc.reply))
		}()
		err := set(client, "wan1", "public_key=ab\nremove=true\n")
		client.Close()
		if req := <-got; req != "set=1\npublic_key=ab\nremove=true\n" {
			t.Errorf("request %q", req)
		}
		if (err == nil) != (tc.err == "") || (err != nil && err.Error() != tc.err) {
			t.Errorf("reply %q: error %v, want %q", tc.reply, err, tc.err)
		}
	}
}

func TestQueryNotRunning(t *testing.T) {
	_, err := Query("ig-no-such-hub")
	if err == nil || !strings.Contains(err.Error(), "hub ig-no-such-hub is not running (no socket ") ||
		!strings.Contains(err.Error(), "ig-no-such-hub.sock") {
		t.Errorf("error %v", err)
	}
	hubs, errs := QueryHubs([]string{"ig-no-such-hub"})
	if len(hubs) != 0 || len(errs) != 1 {
		t.Errorf("hubs %v, errors %v", hubs, errs)
	}
}

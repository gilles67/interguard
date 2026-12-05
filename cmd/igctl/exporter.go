//go:build !windows

/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/gilles67/interguard/hubctl"
)

// defaultListen is the exporter's default address. 10064 follows the
// "Exporters outside of the standard port ranges" of the Prometheus default
// port allocations (wiki): 9100-9999 has no free port left, and that list
// runs without a gap from 10001 to 10063.
const defaultListen = "127.0.0.1:10064"

const exporterHelp = `Serves the Prometheus metrics of the hubs over HTTP, at /metrics, reading
the hubs at each scrape. Same metrics and hubs as igctl metrics.

  --listen ADDR:PORT   default ` + defaultListen + `

Runs until SIGTERM or SIGINT. As a service: interguard-exporter.service, with
/etc/interguard/exporter.env (docs/operations.md, "Metrics").
`

// scrapeTimeout bounds one scrape; each hub answers within a few seconds.
const scrapeTimeout = 30 * time.Second

func runExporter(args []string, e *env) int {
	opts, names, err := parseOptions(args, []option{{name: "listen", hasValue: true}})
	if err == nil {
		for _, n := range names {
			if err = hubctl.CheckName(n); err != nil {
				break
			}
		}
	}
	if err != nil {
		fmt.Fprintf(e.stderr, "igctl exporter: %v\n", err)
		return usage(e, lookup("exporter"))
	}
	addr := defaultListen
	if opts.has("listen") {
		addr = opts.get("listen")
	}
	if _, _, err := net.SplitHostPort(addr); err != nil {
		fmt.Fprintf(e.stderr, "igctl exporter: --listen %q: expected ADDR:PORT, such as %s\n", addr, defaultListen)
		return exitUsage
	}

	ln, err := listenConfig.Listen(context.Background(), "tcp", addr)
	if err != nil {
		fmt.Fprintf(e.stderr, "igctl exporter: %v\n", err)
		return exitError
	}
	srv := &http.Server{
		Handler:           exporterHandler(names),
		ReadHeaderTimeout: 10 * time.Second,
		WriteTimeout:      scrapeTimeout,
	}
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM, os.Interrupt)
	defer signal.Stop(stop)
	go func() {
		<-stop
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx) // Serve returns then
	}()

	fmt.Fprintf(e.stderr, "igctl exporter: serving metrics on http://%s/metrics\n", ln.Addr())
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		fmt.Fprintf(e.stderr, "igctl exporter: %v\n", err)
		return exitError
	}
	return exitOK
}

// listenConfig opens the exporter's socket. Bench builds bind it to a
// device (bindtodevice_bench.go); production uses it as is.
var listenConfig net.ListenConfig

// exporterHandler serves /metrics for the named hubs (all found if none),
// read at each request.
func exporterHandler(names []string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/metrics", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var b bytes.Buffer
		if err := writeMetrics(&b, queryHubs(names)); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		_, _ = w.Write(b.Bytes()) // the scraper went away: nothing to do
	})
	mux.HandleFunc("/{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<html><head><title>InterGuard exporter</title></head><body>
<h1>InterGuard exporter</h1><p><a href="metrics">Metrics</a></p></body></html>
`)
	})
	return mux
}

//go:build !windows

/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package main

// Live reload: the hub reloads its config file on SIGHUP and writes the
// result to /run/interguard/HUB.reload (package hubctl); `interguard reload
// HUB` sends the signal and waits for a result newer than it.

import (
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/gilles67/interguard/config"
	"github.com/gilles67/interguard/hub"
	"github.com/gilles67/interguard/hubctl"
	"github.com/gilles67/interguard/iglog"
)

// reloadHub reloads the hub's config file and records the result. It runs
// in the hub's signal goroutine, so reloads never overlap.
func reloadHub(h *hub.Hub, hubName, path string, log *iglog.Logger) {
	r := hubctl.ReloadResult{Started: time.Now()}
	log.Info("reload: reading the config file", "file", path)
	cfg, err := config.Load(path)
	if err == nil {
		for _, w := range cfg.Warnings {
			log.Warn("reload: config warning", "file", path, "line", w.Line, "warning", w.Msg)
		}
		r.Summary, err = h.Reload(cfg)
	}
	r.Finished = time.Now()
	if err != nil {
		r.Errors = strings.Split(err.Error(), "\n")
		for _, line := range r.Errors {
			log.Error("reload failed, the hub keeps running", "error", line)
		}
	} else {
		r.OK = true
		log.Info("reload: done", "summary", r.Summary)
	}
	if err := hubctl.WriteReloadResult(hubName, r); err != nil {
		log.Error("unable to write the reload result", "file", hubctl.ReloadPath(hubName), "error", err)
	}
}

// runReload implements `interguard reload HUB-NAME`: it sends SIGHUP to the
// running hub and waits for the result. Exit code 0 on success, 1 on
// failure, 2 on wrong usage.
func runReload(args []string, stdout, stderr io.Writer) int {
	if len(args) != 1 {
		fmt.Fprintf(stderr, "Usage: %s reload HUB-NAME\n", os.Args[0])
		return 2
	}
	return hubctl.Reload(args[0], stdout, stderr)
}

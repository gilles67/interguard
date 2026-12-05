//go:build !windows

/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2017-2025 WireGuard LLC. All Rights Reserved.
 */

package main

import (
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"

	"github.com/gilles67/interguard/config"
	"github.com/gilles67/interguard/device"
	"github.com/gilles67/interguard/hub"
	"github.com/gilles67/interguard/ipc"
	"golang.org/x/sys/unix"
)

const (
	ExitSetupSuccess = 0
	ExitSetupFailed  = 1
)

const (
	ENV_WG_PROCESS_FOREGROUND = "WG_PROCESS_FOREGROUND"

	// ENV_CONFIG_DIR overrides the directory of hub config files.
	ENV_CONFIG_DIR     = "INTERGUARD_CONFIG_DIR"
	defaultConfigDir   = "/etc/interguard"
	configFileSuffix   = ".conf"
	maxHubNameLen      = 64
	hubNameUnsupported = "/ \t\n"
)

func printUsage() {
	fmt.Printf("Usage: %s [-f/--foreground] HUB-NAME\n", os.Args[0])
	fmt.Printf("       %s check CONFIG-FILE\n", os.Args[0])
	fmt.Printf("       %s reload HUB-NAME\n", os.Args[0])
	fmt.Printf("       %s status [HUB-NAME...]\n", os.Args[0])
	fmt.Printf("       %s version\n", os.Args[0])
	fmt.Printf("\nHUB-NAME reads %s, the UAPI socket is named after it.\n", configPath("HUB-NAME"))
	fmt.Printf("Set %s to use another directory.\n", ENV_CONFIG_DIR)
}

func configPath(hubName string) string {
	dir := os.Getenv(ENV_CONFIG_DIR)
	if dir == "" {
		dir = defaultConfigDir
	}
	return filepath.Join(dir, hubName+configFileSuffix)
}

func checkHubName(hubName string) error {
	if hubName == "" || len(hubName) > maxHubNameLen || strings.ContainsAny(hubName, hubNameUnsupported) {
		return fmt.Errorf("invalid hub name %q: use a short name such as wan1", hubName)
	}
	return nil
}

func main() {
	if len(os.Args) == 2 && (os.Args[1] == "version" || os.Args[1] == "--version") {
		printVersion(os.Stdout)
		return
	}

	if len(os.Args) >= 2 && os.Args[1] == "check" {
		os.Exit(runCheck(os.Args[2:], os.Stdout, os.Stderr))
	}

	if len(os.Args) >= 2 && os.Args[1] == "reload" {
		os.Exit(runReload(os.Args[2:], os.Stdout, os.Stderr))
	}

	if len(os.Args) >= 2 && os.Args[1] == "status" {
		os.Exit(runStatus(os.Args[2:], os.Stdout, os.Stderr))
	}

	var foreground bool
	var hubName string
	if len(os.Args) < 2 || len(os.Args) > 3 {
		printUsage()
		return
	}

	switch os.Args[1] {

	case "-f", "--foreground":
		foreground = true
		if len(os.Args) != 3 {
			printUsage()
			return
		}
		hubName = os.Args[2]

	default:
		foreground = false
		if len(os.Args) != 2 {
			printUsage()
			return
		}
		hubName = os.Args[1]
	}

	if err := checkHubName(hubName); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(ExitSetupFailed)
	}

	if !foreground {
		foreground = os.Getenv(ENV_WG_PROCESS_FOREGROUND) == "1"
	}

	// get log level (default: info)

	logLevel := func() int {
		switch os.Getenv("LOG_LEVEL") {
		case "verbose", "debug":
			return device.LogLevelVerbose
		case "error":
			return device.LogLevelError
		case "silent":
			return device.LogLevelSilent
		}
		return device.LogLevelError
	}()

	// read the config file; the daemonizing parent checks it too, so that
	// most mistakes are reported before going to the background

	path := configPath(hubName)
	cfg, err := config.Load(path)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(ExitSetupFailed)
	}
	if os.Getenv(ENV_WG_PROCESS_FOREGROUND) != "1" {
		// not in the daemonized child: the parent already printed them
		printWarnings(os.Stderr, path, cfg)
	}

	// daemonize the process
	//
	// Unlike upstream, the parent does not create the interfaces and pass
	// them down: a hub has one per peer. The child does all the setup, so
	// errors after the config check only show up in its log.

	if !foreground {
		// fail early, with a clear message, if the hub is already running
		if err := checkHubNotRunning(hubName); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(ExitSetupFailed)
		}

		env := os.Environ()
		env = append(env, fmt.Sprintf("%s=1", ENV_WG_PROCESS_FOREGROUND))
		files := [3]*os.File{}
		if os.Getenv("LOG_LEVEL") != "" && logLevel != device.LogLevelSilent {
			files[0], _ = os.Open(os.DevNull)
			files[1] = os.Stdout
			files[2] = os.Stderr
		} else {
			files[0], _ = os.Open(os.DevNull)
			files[1], _ = os.Open(os.DevNull)
			files[2], _ = os.Open(os.DevNull)
		}
		attr := &os.ProcAttr{
			Files: files[:],
			Dir:   ".",
			Env:   env,
		}

		path, err := os.Executable()
		if err != nil {
			fmt.Fprintf(os.Stderr, "Failed to determine executable: %v\n", err)
			os.Exit(ExitSetupFailed)
		}

		process, err := os.StartProcess(path, os.Args, attr)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Failed to daemonize: %v\n", err)
			os.Exit(ExitSetupFailed)
		}
		process.Release()
		return
	}

	// one process per hub: hold its lock until exit
	lock, err := lockHub(hubName)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(ExitSetupFailed)
	}
	defer lock.Close()

	// SIGHUP reloads the config file. Catch it from now on: its default
	// action would kill the hub. A signal received during startup is kept
	// and handled once the hub runs.
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, unix.SIGHUP)

	logger := device.NewLogger(
		logLevel,
		fmt.Sprintf("(%s) ", hubName),
	)

	logger.Verbosef("Starting interguard version %s", Version)

	// carrier changes are shown unless LOG_LEVEL=silent
	infof := device.DiscardLogf
	if logLevel > device.LogLevelSilent {
		infof = log.New(os.Stdout, fmt.Sprintf("INFO: (%s) ", hubName), log.Ldate|log.Ltime).Printf
	}

	wanVRF := processVRF(os.Getpid())
	h, err := hub.Start(cfg, hub.Options{Name: hubName, Logger: logger, Infof: infof, WANVRF: wanVRF})
	if err != nil {
		logger.Errorf("Failed to start hub: %v", err)
		os.Exit(ExitSetupFailed)
	}

	logger.Verbosef("Hub started with %d interfaces", len(cfg.Peers))
	if wanVRF != "" {
		infof("UDP port %d in WAN VRF %s", cfg.Hub.ListenPort, wanVRF)
	} else {
		infof("UDP port %d in the default VRF (not started with ip vrf exec)", cfg.Hub.ListenPort)
	}

	// open UAPI file

	fileUAPI, err := ipc.UAPIOpen(hubName)
	if err != nil {
		logger.Errorf("UAPI listen error: %v", err)
		h.Close()
		os.Exit(ExitSetupFailed)
	}

	errs := make(chan error)
	term := make(chan os.Signal, 1)

	uapi, err := ipc.UAPIListen(hubName, fileUAPI)
	if err != nil {
		logger.Errorf("Failed to listen on uapi socket: %v", err)
		h.Close()
		os.Exit(ExitSetupFailed)
	}

	go func() {
		for {
			conn, err := uapi.Accept()
			if err != nil {
				errs <- err
				return
			}
			go h.Device().IpcHandle(conn)
		}
	}()

	logger.Verbosef("UAPI listener started")

	// One reload at a time: signals received during a reload are merged
	// into one more reload (the channel holds one).
	go func() {
		for range hup {
			reloadHub(h, hubName, path, logger, infof)
		}
	}()

	// wait for program to terminate

	signal.Notify(term, unix.SIGTERM)
	signal.Notify(term, os.Interrupt)

	select {
	case <-term:
	case <-errs:
	case <-h.Wait():
	}

	// clean up: closing the hub deletes its interfaces

	uapi.Close()
	h.Close()

	logger.Verbosef("Shutting down")
}

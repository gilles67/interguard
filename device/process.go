/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package device

// InterGuard: the resource use of the process, reported by UAPI get=1 with
// the device counters (one process per hub), for igctl metrics and the
// soak and scale tests. runtime/metrics does not stop the world, unlike
// runtime.ReadMemStats.

import (
	"os"
	"runtime/metrics"
	"strconv"
	"strings"
)

// processSamples are read at each get=1.
var processSamples = []string{
	"/sched/goroutines:goroutines",
	"/memory/classes/heap/objects:bytes", // heap in use: live and not yet swept objects
	"/memory/classes/heap/unused:bytes",  // plus free space in spans in use (= HeapInuse)
}

// ipcGetProcess appends the process's goroutines, heap in use, open file
// descriptors and resident memory to a UAPI get reply. The last two come
// from /proc/self and are left out where it cannot be read.
func ipcGetProcess(sendf func(format string, args ...any)) {
	samples := make([]metrics.Sample, len(processSamples))
	for i, name := range processSamples {
		samples[i].Name = name
	}
	metrics.Read(samples)
	sendf("process_goroutines=%d", samples[0].Value.Uint64())
	sendf("process_heap_bytes=%d", samples[1].Value.Uint64()+samples[2].Value.Uint64())
	if n, ok := openFDs(); ok {
		sendf("process_open_fds=%d", n)
	}
	if n, ok := residentBytes(); ok {
		sendf("process_resident_bytes=%d", n)
	}
}

// openFDs counts the entries of /proc/self/fd, less the one used to read it.
func openFDs() (int, bool) {
	d, err := os.Open("/proc/self/fd")
	if err != nil {
		return 0, false
	}
	defer d.Close()
	names, err := d.Readdirnames(-1)
	if err != nil || len(names) == 0 {
		return 0, false
	}
	return len(names) - 1, true
}

// residentBytes is the resident set size, from /proc/self/statm.
func residentBytes() (uint64, bool) {
	b, err := os.ReadFile("/proc/self/statm")
	if err != nil {
		return 0, false
	}
	fields := strings.Fields(string(b))
	if len(fields) < 2 {
		return 0, false
	}
	pages, err := strconv.ParseUint(fields[1], 10, 64)
	if err != nil {
		return 0, false
	}
	pageSize := os.Getpagesize()
	if pageSize <= 0 {
		return 0, false
	}
	return pages * uint64(pageSize), true
}

//go:build !windows

/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package main

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// testHubs: the hubstate testdata hub, and a hub that does not answer.
func testHubs(t *testing.T) []hubResult {
	return []hubResult{{name: "wan1", hub: testHub(t)}, {name: "wan2", err: errors.New("hub wan2 is not running")}}
}

func TestMetricsGolden(t *testing.T) {
	var b bytes.Buffer
	if err := writeMetrics(&b, testHubs(t)); err != nil {
		t.Fatal(err)
	}
	golden := "testdata/metrics.prom"
	if *update {
		if err := os.WriteFile(golden, b.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if b.String() != string(want) {
		t.Errorf("got:\n%s\nwant (%s, go test -update to rewrite):\n%s", b.String(), golden, want)
	}
	checkExposition(t, b.String())
	for _, secret := range []string{"ae38e748", "6d0aa760", "rjjnSCfL"} {
		if strings.Contains(b.String(), secret) {
			t.Errorf("metrics hold key material %s", secret)
		}
	}
}

// checkExposition checks the Prometheus text format: HELP and TYPE before
// the samples of each family, names with the interguard_ prefix, valid
// labels and values.
func checkExposition(t *testing.T, s string) {
	t.Helper()
	sampleRE := regexp.MustCompile(`^(interguard_[a-z0-9_]+)\{([a-z_]+="(?:[^"\\\n]|\\.)*"(?:,[a-z_]+="(?:[^"\\\n]|\\.)*")*)\} (-?[0-9.e+]+|NaN)$`)
	typed := map[string]string{}
	for _, line := range strings.Split(strings.TrimSuffix(s, "\n"), "\n") {
		switch {
		case strings.HasPrefix(line, "# HELP interguard_"):
		case strings.HasPrefix(line, "# TYPE "):
			f := strings.Fields(line)
			if len(f) != 4 || (f[3] != "gauge" && f[3] != "counter") {
				t.Errorf("bad TYPE line %q", line)
			}
			if _, dup := typed[f[2]]; dup {
				t.Errorf("family %s twice", f[2])
			}
			typed[f[2]] = f[3]
		default:
			m := sampleRE.FindStringSubmatch(line)
			if m == nil {
				t.Errorf("bad sample line %q", line)
				continue
			}
			typ, ok := typed[m[1]]
			if !ok {
				t.Errorf("sample before its TYPE: %q", line)
			}
			if typ == "counter" && !strings.HasSuffix(m[1], "_total") {
				t.Errorf("counter %s without _total", m[1])
			}
		}
	}
}

func TestMetricsEscaping(t *testing.T) {
	var b bytes.Buffer
	sample(&b, "interguard_x", []string{"a", `q"u\o` + "\n"}, 0.5)
	if got := b.String(); got != `interguard_x{a="q\"u\\o\n"} 0.5`+"\n" {
		t.Errorf("got %q", got)
	}
}

func TestMetricsCommand(t *testing.T) {
	// A hub that is not running: interguard_hub_up 0, on stdout or in a file.
	code, out, stderr := igctl("", "metrics", "ig-no-such-hub")
	if code != 0 || !strings.Contains(out, `interguard_hub_up{hub="ig-no-such-hub"} 0`) ||
		!strings.Contains(stderr, "hub ig-no-such-hub is not running") {
		t.Errorf("%d %q %q", code, out, stderr)
	}
	path := filepath.Join(t.TempDir(), "interguard.prom")
	if code, _, _ := igctl("", "metrics", "--output", path, "ig-no-such-hub"); code != 0 {
		t.Fatalf("--output: %d", code)
	}
	if b, err := os.ReadFile(path); err != nil || !strings.Contains(string(b), `interguard_hub_up{hub="ig-no-such-hub"} 0`) {
		t.Errorf("%s: %q, %v", path, b, err)
	}
	if entries, _ := os.ReadDir(filepath.Dir(path)); len(entries) != 1 {
		t.Errorf("temporary files left: %v", entries)
	}
	if code, _, _ := igctl("", "metrics", "--output", filepath.Join(path, "x", "y")); code != 1 {
		t.Errorf("unwritable output: %d", code)
	}
	for _, args := range [][]string{{"metrics", "--json"}, {"metrics", "a/b"}, {"exporter", "--listen"}, {"exporter", "--listen", "nowhere"}} {
		if code, _, _ := igctl("", args...); code != 2 {
			t.Errorf("%v: exit %d", args, code)
		}
	}
}

// TestExporterHandler scrapes the handler: metrics read at each scrape.
func TestExporterHandler(t *testing.T) {
	t.Setenv("INTERGUARD_RUN_DIR", t.TempDir())
	srv := httptest.NewServer(exporterHandler([]string{"ig-no-such-hub"}))
	defer srv.Close()
	get := func(path string) (int, string, string) {
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, resp.Header.Get("Content-Type"), string(b)
	}
	code, ctype, body := get("/metrics")
	if code != 200 || ctype != "text/plain; version=0.0.4; charset=utf-8" ||
		!strings.Contains(body, `interguard_hub_up{hub="ig-no-such-hub"} 0`) {
		t.Errorf("/metrics: %d %q %q", code, ctype, body)
	}
	checkExposition(t, body)
	if code, _, body := get("/"); code != 200 || !strings.Contains(body, `href="metrics"`) {
		t.Errorf("/: %d %q", code, body)
	}
	if code, _, _ := get("/other"); code != 404 {
		t.Errorf("/other: %d", code)
	}
	resp, err := http.Post(srv.URL+"/metrics", "text/plain", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("POST: %d", resp.StatusCode)
	}
}

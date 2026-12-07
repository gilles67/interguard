# InterGuard Makefile.
#
#   make              build ./interguard and ./igctl for this machine (static)
#   make build TAGS=interguard_bench OUT=DIR   the same for the BGP bench, into DIR
#   make test         unit tests
#   make lint         gofmt, go vet, staticcheck, #nosec comments
#   make vulncheck    govulncheck: known vulnerabilities in reachable code
#   make gosec        gosec, blocking on InterGuard's packages (tests/security/gosec.sh)
#   make fuzz         each fuzz target for FUZZTIME (default 30s)
#   make security-tools  install govulncheck and gosec at the pinned versions
#   make dist         static binaries for linux/amd64 and linux/arm64 in dist/
#   make package      .deb and .rpm packages in dist/ (needs goreleaser)
#   make install      install both binaries, the systemd unit and /etc/interguard
#   make clean
#
# The version comes from the last v* git tag (`git describe`), without the
# leading v; set VERSION=... to override it.

PREFIX ?= /usr
DESTDIR ?=
BINDIR ?= $(PREFIX)/bin
SYSTEMDUNITDIR ?= $(PREFIX)/lib/systemd/system
SYSCONFDIR ?= /etc

GO ?= go
STATICCHECK ?= staticcheck
GORELEASER ?= goreleaser
GOVULNCHECK ?= govulncheck
GOSEC ?= gosec

# Security tools, pinned (CI installs these with make security-tools).
GOVULNCHECK_VERSION := v1.10.0
GOSEC_VERSION := v2.30.0

# Fuzz targets, as package:Target, run one after the other by make fuzz.
FUZZ_TARGETS := ./config:FuzzParse ./config:FuzzParseKey ./device:FuzzIpcSet ./cmd/igctl:FuzzPubkey
FUZZTIME ?= 30s

MAKEFLAGS += --no-print-directory
export GO111MODULE := on
# Only look at this repository's git data, never a parent directory's.
export GIT_CEILING_DIRECTORIES := $(realpath $(CURDIR)/..)

# Version, commit and commit date, injected into the binary (see version.go).
GIT_TAG := $(shell git describe --tags --match 'v[0-9]*' --dirty 2>/dev/null)
VERSION ?= $(patsubst v%,%,$(or $(GIT_TAG),v0.2.0-dev))
COMMIT := $(shell git rev-parse --short=12 HEAD 2>/dev/null)$(shell git diff --quiet HEAD 2>/dev/null || echo -dirty)
DATE := $(shell TZ=UTC git log -1 --format=%cd --date=format-local:%Y-%m-%dT%H:%M:%SZ 2>/dev/null)

# Static binary: no cgo, so no dependency on the C library. -trimpath and
# -s -w make it smaller and independent of the build directory.
# Every binary the tests run is built the same way (make build TAGS=...
# OUT=...): the AppArmor profile refuses a binary that loads libc.
export CGO_ENABLED := 0
LDFLAGS := -s -w -X main.Version=$(VERSION) -X main.Commit=$(COMMIT) -X main.Date=$(DATE)
# Build tags (TAGS=interguard_bench for the BGP bench) and the directory
# make build writes to. Set with := so that only the command line changes
# them (make build OUT=DIR), never a variable of the environment; OUT is not
# BINDIR, the install directory above.
TAGS :=
OUT := .
GOBUILD := $(GO) build -trimpath -tags "$(TAGS)" -ldflags "$(LDFLAGS)"

DIST_PLATFORMS := linux/amd64 linux/arm64

all: build

build:
	$(GOBUILD) -o $(OUT)/interguard .
	$(GOBUILD) -o $(OUT)/igctl ./cmd/igctl

test:
	$(GO) test ./...

lint:
	@unformatted="$$(gofmt -l .)"; if [ -n "$$unformatted" ]; then \
		echo "Not formatted with gofmt:"; echo "$$unformatted"; exit 1; fi
	$(GO) vet ./...
	$(GO) vet -tags integration ./...
	$(GO) vet -tags interguard_bench ./...
	@command -v $(STATICCHECK) >/dev/null || { echo "staticcheck not found: go install honnef.co/go/tools/cmd/staticcheck@latest"; exit 1; }
	$(STATICCHECK) ./...
	$(STATICCHECK) -tags integration ./...
	$(STATICCHECK) -tags interguard_bench ./...
	@bad="$$(grep -rn --include='*.go' '#nosec' . | grep -vE '#nosec G[0-9]{3}( G[0-9]{3})* -- [^ ]')" || true; \
		if [ -n "$$bad" ]; then echo "#nosec needs rule IDs and a reason: // #nosec G304 -- why"; echo "$$bad"; exit 1; fi

vulncheck:
	@command -v $(GOVULNCHECK) >/dev/null || { echo "govulncheck not found: make security-tools"; exit 1; }
	$(GOVULNCHECK) ./...

gosec:
	GOSEC=$(GOSEC) tests/security/gosec.sh dist

fuzz:
	@set -e; for t in $(FUZZ_TARGETS); do \
		echo "== $${t#*:} ($${t%%:*}, $(FUZZTIME))"; \
		$(GO) test -run '^$$' -fuzz "^$${t#*:}$$" -fuzztime $(FUZZTIME) $${t%%:*}; \
	done

security-tools:
	$(GO) install golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION)
	$(GO) install github.com/securego/gosec/v2/cmd/gosec@$(GOSEC_VERSION)

dist:
	@mkdir -p dist
	@set -e; for p in $(DIST_PLATFORMS); do \
		os=$${p%/*}; arch=$${p#*/}; \
		for cmd in interguard:. igctl:./cmd/igctl; do \
			out=dist/$${cmd%%:*}-$(VERSION)-$$os-$$arch; echo "building $$out"; \
			GOOS=$$os GOARCH=$$arch $(GOBUILD) -o $$out $${cmd#*:}; \
		done; \
	done
	cd dist && sha256sum interguard-$(VERSION)-* igctl-$(VERSION)-* > interguard-$(VERSION).sha256sums
	@cat dist/interguard-$(VERSION).sha256sums

# Local packages, without publishing anything (see .goreleaser.yaml).
# GORELEASER_CURRENT_TAG: without it, before the first v* tag, goreleaser
# would take its version from the tags inherited from wireguard-go.
package:
	@command -v $(GORELEASER) >/dev/null || { echo "goreleaser not found: go install github.com/goreleaser/goreleaser/v2@latest"; exit 1; }
	GORELEASER_CURRENT_TAG=v$(patsubst %-dirty,%,$(VERSION)) $(GORELEASER) release --snapshot --clean

install: build
	install -v -d "$(DESTDIR)$(BINDIR)"
	install -v -m 0755 interguard "$(DESTDIR)$(BINDIR)/interguard"
	install -v -m 0755 igctl "$(DESTDIR)$(BINDIR)/igctl"
	@$(MAKE) install-systemd
	install -v -d -m 0700 "$(DESTDIR)$(SYSCONFDIR)/interguard"
	install -v -m 0600 contrib/packaging/hub.conf.example "$(DESTDIR)$(SYSCONFDIR)/interguard/hub.conf.example"
	install -v -m 0644 contrib/packaging/hub.env.example "$(DESTDIR)$(SYSCONFDIR)/interguard/hub.env.example"
	install -v -m 0644 contrib/packaging/exporter.env.example "$(DESTDIR)$(SYSCONFDIR)/interguard/exporter.env.example"

install-systemd:
	install -v -d "$(DESTDIR)$(SYSTEMDUNITDIR)"
	install -v -m 0644 contrib/systemd/interguard@.service "$(DESTDIR)$(SYSTEMDUNITDIR)/interguard@.service"
	install -v -m 0644 contrib/systemd/interguard-exporter.service "$(DESTDIR)$(SYSTEMDUNITDIR)/interguard-exporter.service"

clean:
	rm -rf interguard dist

.PHONY: all build test lint vulncheck gosec fuzz security-tools dist package install install-systemd clean

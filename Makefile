PREFIX ?= /usr
DESTDIR ?=
BINDIR ?= $(PREFIX)/bin
SYSTEMDUNITDIR ?= $(PREFIX)/lib/systemd/system
export GO111MODULE := on

all: generate-version-and-build

MAKEFLAGS += --no-print-directory

generate-version-and-build:
	@export GIT_CEILING_DIRECTORIES="$(realpath $(CURDIR)/..)" && \
	tag="$$(git describe --dirty 2>/dev/null)" && \
	ver="$$(printf 'package main\n\nconst Version = "%s"\n' "$$tag")" && \
	[ "$$(cat version.go 2>/dev/null)" != "$$ver" ] && \
	echo "$$ver" > version.go && \
	git update-index --assume-unchanged version.go || true
	@$(MAKE) interguard

interguard: $(wildcard *.go) $(wildcard */*.go)
	go build -v -o "$@"

install: interguard
	@install -v -d "$(DESTDIR)$(BINDIR)" && install -v -m 0755 "$<" "$(DESTDIR)$(BINDIR)/interguard"

install-systemd:
	@install -v -d "$(DESTDIR)$(SYSTEMDUNITDIR)" && install -v -m 0644 contrib/systemd/interguard@.service "$(DESTDIR)$(SYSTEMDUNITDIR)/interguard@.service"

test:
	go test ./...

clean:
	rm -f interguard

.PHONY: all clean test install install-systemd generate-version-and-build

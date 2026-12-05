//go:build !windows

/* SPDX-License-Identifier: MIT
 *
 * Copyright (C) 2026 gilles67.
 */

package main

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/gilles67/interguard/config"
)

const (
	genkeyHelp = `Prints a new private key, in base64, like wg genkey. Keep it secret:

  umask 077; igctl genkey > /etc/interguard/wan1.key

Warns on stderr when the output goes to a file that others can read.
`
	pubkeyHelp = `Reads a private key on stdin and prints its public key, like wg pubkey:

  igctl pubkey < /etc/interguard/wan1.key

Fails, without printing the input, when it is not a key.
`
	genpskHelp = `Prints a new preshared key, in base64, like wg genpsk. Keep it secret:

  umask 077; igctl genpsk > /etc/interguard/wan1-paris.psk

Warns on stderr when the output goes to a file that others can read.
`
)

// maxKeyInput bounds what pubkey reads: a key is one line.
const maxKeyInput = 1024

func runGenkey(args []string, e *env) int { return printNewKey(args, e, "genkey", true) }
func runGenpsk(args []string, e *env) int { return printNewKey(args, e, "genpsk", false) }

// printNewKey prints 32 random bytes in base64, clamped as a Curve25519
// private key if private.
func printNewKey(args []string, e *env, name string, private bool) int {
	if len(args) > 0 {
		return usage(e, lookup(name))
	}
	var k [config.KeyLen]byte
	if _, err := rand.Read(k[:]); err != nil {
		fmt.Fprintf(e.stderr, "igctl %s: unable to read random bytes: %v\n", name, err)
		return exitError
	}
	if private {
		clamp(&k)
	}
	warnReadable(e)
	fmt.Fprintln(e.stdout, base64.StdEncoding.EncodeToString(k[:]))
	return exitOK
}

// clamp makes k a valid Curve25519 private key, as wg genkey does.
func clamp(k *[config.KeyLen]byte) {
	k[0] &= 248
	k[31] = (k[31] & 127) | 64
}

// warnReadable warns, like wg, when stdout is a regular file that others can
// read: the key is then not secret.
func warnReadable(e *env) {
	f, ok := e.stdout.(*os.File)
	if !ok {
		return
	}
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0o007 == 0 {
		return
	}
	fmt.Fprintln(e.stderr, "Warning: writing to a file that others can read.")
	fmt.Fprintln(e.stderr, "Consider setting the umask to 077 and trying again.")
}

func runPubkey(args []string, e *env) int {
	if len(args) > 0 {
		return usage(e, lookup("pubkey"))
	}
	b, err := io.ReadAll(io.LimitReader(e.stdin, maxKeyInput+1))
	if err != nil {
		fmt.Fprintf(e.stderr, "igctl pubkey: unable to read stdin: %v\n", err)
		return exitError
	}
	k, err := config.ParseSecretKey(strings.TrimSpace(string(b)))
	if len(b) > maxKeyInput || err != nil {
		fmt.Fprintln(e.stderr, "igctl pubkey: the input is not a private key: expected 44 characters of base64 encoding 32 bytes, as printed by igctl genkey")
		return exitError
	}
	pub, err := k.PublicKey()
	if err != nil {
		fmt.Fprintln(e.stderr, "igctl pubkey: the input is not a usable private key")
		return exitError
	}
	fmt.Fprintln(e.stdout, pub)
	return exitOK
}

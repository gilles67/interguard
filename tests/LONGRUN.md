# Long runs: scale and soak tests

How to run `tests/scale.sh` and `tests/soak.sh` on a machine of your own, for days if
needed, and send the results back. What they measure and their pass criteria are in
[`docs/testing.md`](../docs/testing.md), "Scale and soak tests".

Each run writes a directory, `longrun-results/<script>-<UTC date-time>/` under the
current directory (or `--out DIR`), and packs it as `DIR.tar.gz`. The tarball holds
everything needed to judge the run without the machine: `summary.txt` (the verdict, PASS,
FAIL or INCOMPLETE, per criterion with the measured value and the threshold), the samples
(`soak.csv`) or measurements (`results.txt`), the hub's log, `machine.txt` (`uname -a`,
OS, CPU model and count, memory, `go version`, `interguard version`), `command.txt`, and
the start and end times. **Send back the `.tar.gz` files.**

The scripts run everything in their own mount namespace (a private `/run`, network
namespaces `hub` and `sites`, one veth between them): nothing is left behind, whether
the run ends, fails, is stopped, or is killed. As root they need nothing else; as a normal
user they run in a user namespace instead.

## Before you start

A Debian (or Ubuntu) machine with the kernel modules `tun`, `veth` and `nf_tables`, and:

```sh
apt install make git iproute2 iputils-ping nftables python3 tar
git clone https://github.com/gilles67/interguard && cd interguard
git checkout COMMIT        # the commit you were asked to test
```

and Go from https://go.dev/dl/, the release named by the `toolchain` line of `go.mod`,
first in `PATH` (`export PATH=/usr/local/go/bin:$PATH`). Debian's `golang-go` is older
than the `go` line of `go.mod` and does not download a newer toolchain by itself.

## The commands, in order

All as root, from the repository's directory.

**1. Check the machine** (a few seconds each). Each line says OK, or what is missing:

```sh
tests/scale.sh --check-only --peers 200
tests/soak.sh --check-only
```

**2. Scale test, 200 peers** (about 1 minute, of which half is the build):

```sh
tests/scale.sh --peers 200
```

It prints its steps, then `summary.txt`, and the path of the tarball.

**3. Soak test, 72 hours** (72 h plus about 5 minutes: build, 150 s of warm-up, 60 s of
settling at the end). Run it under systemd, so that closing the SSH session does not
stop it:

```sh
systemd-run --unit=ig-soak --collect --same-dir \
    --setenv=PATH="$PATH" --setenv=HOME="$HOME" \
    tests/soak.sh --duration 72h
```

`--same-dir` keeps the current directory (results in `./longrun-results/`),
`--setenv` passes the `PATH` where `go` is and the Go build cache. (`tmux` works too:
`tmux new -s soak 'tests/soak.sh --duration 72h'`, then `Ctrl-b d` to detach and `tmux
attach -t soak` to come back.)

## Following a run

```sh
journalctl -u ig-soak -f                          # its output, live
cat longrun-results/soak-*/progress.txt           # updated every minute
tail -n 3 longrun-results/soak-*/soak.csv          # the latest samples
systemctl status ig-soak                          # still running?
```

`progress.txt` gives the UTC time, the seconds elapsed, the time reached out of the
duration, the disturbances so far and the latest sample.

## Stopping early

```sh
systemctl stop ig-soak            # or Ctrl-C in a terminal or tmux
```

The script writes `summary.txt` with the verdict **INCOMPLETE**, the time reached and the
criteria measured on the samples taken so far, packs the tarball and cleans up. If it was
killed (`kill -9`, power cut), the namespaces disappear with it; the directory then has
no `summary.txt`, but `soak.csv`, `progress.txt` and the hub's log are there: send the
directory as it is (`tar czf soak.tar.gz longrun-results/soak-*`).

When the unit has ended, `journalctl -u ig-soak` keeps its output, and the last lines
name the tarball.

# chronytop

[![CI](https://github.com/geerlingguy/chronytop/actions/workflows/ci.yml/badge.svg)](https://github.com/geerlingguy/chronytop/actions/workflows/ci.yml)

A TUI for [chrony](https://chrony-project.org) NTP time server monitoring, in the style of [btop](https://github.com/aristocratos/btop).

![chronytop demo](resources/chronytop.gif)

It graphs NTP requests per second, and shows server counters, the clients chrony is rate limiting the most, sources, tracking, bandwidth, and CPU and memory use (including chronyd's).

If the server handles NTS, the requests graph shows the NTS share of each bar in cyan, with the NTS rate in its title, and the server panel adds NTS and NTS-KE counters. These only appear once chronyd has served NTS. chrony counts NTS requests together with symmetric-key ones as "authenticated", so any symmetric-key clients are included.

The net panel's "UDP in" line splits incoming UDP by IPv4 and IPv6, from the kernel's counters. chrony doesn't count requests by IP version, so this includes all UDP on the machine (DNS, WireGuard, etc.), which is close to the NTP split on a dedicated NTP server.

Panels resize with the terminal, and can be shown or hidden.

## Requirements

- Linux, with chronyd 4.3 or later (older versions may work, but aren't tested)
- Root (or `sudo`) for the server and offenders panels, or see [Running without root](#running-without-root)

chronytop is a single static binary with no dependencies outside the Go standard library, so it runs on any distribution (Debian, Ubuntu, Fedora, RHEL, Arch, Alpine, etc.). It talks to chronyd directly over its Unix command socket, or over UDP with `-host`; `chronyc` isn't needed.

## Install

Download the binary for your architecture from [Releases](https://github.com/geerlingguy/chronytop/releases), and install it:

```
sudo install --owner=root --group=root --mode=755 chronytop-linux-amd64 /usr/local/bin/chronytop
```

Or build it from source with Go 1.24 or later:

```
CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o chronytop .
```

Packagers can change the default socket path with `-ldflags "-X main.defaultSocket=/run/chrony/chronyd.sock"`.

## Usage

```
sudo chronytop
```

| Option | Default | Description |
| --- | --- | --- |
| `-i` | `1s` | Sample interval (500ms to 10s) |
| `-p` | `1000` | Minimum packets since chronyd started for a client to be listed in offenders |
| `-socket` | `/var/run/chrony/chronyd.sock` | chronyd's Unix command socket (if chronyd's is elsewhere, e.g. under `/opt` with Entware) |
| `-host` | | Monitor chronyd over UDP instead: host, `host:port` or `[IPv6]:port` (default port 323) |
| `-version` | | Print the version and exit |

| Key | Action |
| --- | --- |
| `1`-`7` | Show/hide a panel |
| `+` / `-` | Slower / faster sampling |
| `?` / `h` | Show/hide help |
| `Esc` | Close help, or quit |
| `q` | Quit |

Visible panels and the sample interval are saved when you quit, to `~/.config/chronytop/chronytop.conf` (`/root/.config/...` when run with `sudo`), and restored on the next run. `-i` overrides the saved interval.

The offenders list is refreshed in the background, every 10 seconds or less often on busy servers (see [Performance](#performance)).

### Remote monitoring

`chronytop -host ntp.example.com` monitors another server, which needs to allow it in `chrony.conf`:

```
bindcmdaddress 0.0.0.0
cmdallow 192.0.2.20
opencommands activity manual rtcdata smoothing sourcename sources sourcestats tracking serverstats clients
```

`opencommands` (chrony 4.7+) replaces the defaults, so the list repeats them before adding `serverstats` and `clients`. The net and system panels aren't shown for remote hosts.

## Performance

Most of chronytop's CPU use, and chronyd's while it runs, goes to fetching the offenders list: chronyd returns 8 clients per reply, so a list of 100,000 clients takes about 12,500 round trips. chronytop spaces fetches so they take at most 1/20 of the time (every 10 seconds, or longer if a fetch takes more than half a second), and the footer shows the current interval.

On very busy servers, you can cut the cost further:

- **Raise `-p`** (e.g. `-p 10000`): chronyd filters by packet count itself, so fewer clients are listed and fetched. The count is cumulative since chronyd started, so a regular client polling every 64 seconds passes 1000 in under a day.
- **Hide the offenders panel** (press `3`): chronytop doesn't fetch the list while the panel is hidden, and remembers that next time.

## Running without root

If chronyd's Unix socket isn't at the default path or isn't accessible, chronytop uses UDP on localhost, like `chronyc`. That shows everything except the server and offenders panels, since chronyd only answers `serverstats` and `clients` over UDP if allowed:

**chrony 4.7 or later:** add the `opencommands` line above to `chrony.conf` (`/etc/chrony/chrony.conf` on Debian and Ubuntu, `/etc/chrony.conf` elsewhere), restart chronyd, and run `chronytop` as any user. Only localhost can send these queries unless `cmdallow` says otherwise.

**Older versions:** adding your user to chrony's group (`_chrony` on Debian and Ubuntu, `chrony` on Fedora, RHEL, and Arch) only works if that group can write to `/run/chrony`, since chronytop creates its reply socket there. Check with `ls -ld /run/chrony`. If it shows `drwxrwx---`, add your user to the group, then log out and back in:

```
sudo usermod --append --groups _chrony $USER
```

Debian and Ubuntu don't make that directory group-writable, so this doesn't work there; use `sudo` instead. Where it does work, it gives full access to chronyd's control socket, so members of the group can also step the clock or change sources.

## Security

Since it usually runs as root, chronytop:

- Only sends read-only monitoring commands to chronyd, and never resets its counters or runs other programs.
- Only reads local stats from `/proc`, and only uses UDP with `-host` or the localhost fallback.
- Creates its reply socket beside chronyd's socket, under a random name, and removes it on exit.
- Only writes its settings file, and only if you changed a setting. It skips the file and its directories unless they're owned by the user running chronytop (so a non-root `HOME` under `sudo` is ignored), and saves through a temporary file, so it never follows a symlink.
- Strips non-printable characters from everything it displays, so data from chrony can't inject terminal escape sequences.

CI runs `go vet`, `staticcheck`, `gosec`, and `govulncheck` on every change, and tests against chronyd 4.3, 4.6, and the latest release.

## Testing

```
go test -race ./...
CHRONYTOP_TEST_CHRONYD="$(command -v chronyd)" go test -run TestChronydIntegration -v
```

The first uses fake daemons; the second starts its own chronyd on loopback.

## License

MIT

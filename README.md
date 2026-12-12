# pacclean

A small Go daemon-less cleaner for the pacman package cache, packaged as an
Arch Linux systemd service + timer.

It is a policy-based replacement for `paccache -r`:

- keeps the newest **N** versions of every package (`--keep`, default `2`)
- **never** deletes the version that is currently installed
- can prune further when the cache grows past a cap (`--max-cache-size`) or the
  filesystem gets low on free space (`--min-free`)
- removes matching `.sig` files, including signatures whose package is gone
- skips entirely while pacman is running a transaction (`/var/lib/pacman/db.lck`)
- uses a lock file so overlapping runs are safe
- compares versions with the same algorithm as `libalpm` (`vercmp`)
- ships a hardened oneshot service (`systemd-analyze security`: 3.1 OK) and a
  man page

## Recommended frequency: daily

Use a **daily** timer. That is what this package installs:

```ini
[Timer]
OnCalendar=daily
RandomizedDelaySec=1h
AccuracySec=1h
Persistent=true
```

Reasoning:

- A cache scan is cheap (a few thousand directory entries), so running daily
  costs effectively nothing.
- `paccache.timer` upstream uses `weekly`, which is fine for *version-count*
  pruning. But a busy machine can download tens of GB in a week (this machine
  had 138 GB cached); weekly leaves the disk full for up to seven days.
- `Persistent=true` catches up on missed runs after the machine was off.
- `RandomizedDelaySec` avoids hitting the mirrors or disk at the same instant
  as every other machine.

Because the tool is idempotent and policy-driven, running it daily is safe: it
does nothing when the cache is already within limits. If you prefer the Arch
default, change `OnCalendar=daily` to `OnCalendar=weekly`.

Tune the policy in `/etc/systemd/system/pacclean.service.d/override.conf`:

```ini
[Service]
ExecStart=
ExecStart=/usr/bin/pacclean --keep 2 --max-cache-size 20G --min-free 10%
```

## Usage

```sh
pacclean --dry-run --verbose     # show what would be removed
pacclean                         # prune with defaults (keep 2)
pacclean --keep 1               # more aggressive
pacclean --max-cache-size 20G   # hard cache cap
pacclean --min-free 10%         # free-space floor (percent of the filesystem)
pacclean --remove-uninstalled   # drop every cached version of uninstalled pkgs
```

| Flag | Default | Meaning |
| --- | --- | --- |
| `--cache-dir` | `/var/cache/pacman/pkg` | cache to scan |
| `--pacman-db` | `/var/lib/pacman` | checked for `db.lck` (skip if busy) |
| `--keep` | `2` | newest versions kept per package |
| `--max-cache-size` | `0` (off) | prune extra above this size (`20G`, `1GiB`, …) |
| `--min-free` | off | prune extra when free space is below `5G` or `10%` |
| `--remove-uninstalled` | off | remove all cached versions of uninstalled packages |
| `--dry-run` | off | report only |
| `--verbose` | off | list every file |

## Build

```sh
make            # local binary
make test       # go test (cross-checks vercmp when available)
makepkg -si     # builds the v0.1.0 tag and installs the package
sudo systemctl enable --now pacclean.timer
```

`--dry-run` is a good first thing to run after installing:

```sh
sudo pacclean --dry-run --verbose
```

## Notes

- The service keeps the newest version of each package even if that version is
  not installed, so a downgrade is still possible from the cache.
- The installed version is matched against `pacman -Q`; if the local database
  is unreadable the tool exits without deleting anything.
- No network access and no daemon: it is a `Type=oneshot` unit.

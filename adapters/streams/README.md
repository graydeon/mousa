# Streams

`collect.py` pulls logs and data from anywhere a shell command can reach and keeps them as plain day files for searching with ripgrep. One config line per stream, one command for all of them, Python 3.11 or later, standard library only.

## Config

`~/.config/mousa/streams`, one stream per line, fields quoted like a shell:

```
# name         every  command                                         [text filter]
here-journal   5m     'bin/journal -'
host1-journal  5m     'bin/journal host1'                              'grep -v sshd-session; test $? -le 1'
host1-guests   15m    'bin/pve-guests host1'
host1-vm7      15m    'bin/vm-journal host1 7'
host1-tasks    15m    'bin/pve-tasks host1'
host1-api      15m    'bin/file-tail host1 /var/log/pveproxy/access.log'
proxy-log      15m    'bin/file-tail host1 /var/log/caddy/access.log pct exec 4 -- docker exec caddy'
containers     15m    'bin/docker-logs'
alerts         5m     'PROM=http://prom:9090 bin/prom "ALERTS{alertstate=\"firing\"}" 300'
switch-syslog  ask    'LOKI=http://loki:3100 bin/loki switch-syslog'
cpu-hourly     ask    'PROM=http://prom:9090 bin/prom "avg by (instance) (1 - rate(node_cpu_seconds_total{mode=\"idle\"}[1h]))" 3600'
```

- `every` is how often the stream is due (`30s`, `5m`, `1h`, `1d`), or `ask` for a stream that runs only on request. A stream is due once four fifths of `every` have passed, so a timer that fires a little early does not skip a turn.
- The command runs with `SINCE` and `UNTIL` (Unix seconds) set. The window starts where the last good run ended, so a command that honours both neither skips nor repeats lines.
- A source with its own cursor can end its output with a line `-- cursor: X` (journalctl `--show-cursor` does). `X` is kept beside the stream and given back as `CURSOR` next time. A journal read by cursor never misses an entry that arrived late.
- The optional text filter turns the raw output into searchable text (JSON to lines, numbers to a summary). It gets the same variables.

Write `bin/` as the full path to this folder. The helpers in `bin/` are short shell scripts; read them before use:

- `journal HOST` (`-` for this machine) and `vm-journal HOST VMID` (Proxmox guest agent) read a journal by cursor, so no entry is missed or repeated. The guest agent caps its output; a backlog bigger than that cap fails every run (see the runs log). To skip the backlog, delete the stream's `cursor` and `source-cursor`: the next run starts one interval back.
- `pve-guests HOST` reads the journal of every running Proxmox container for the window; a container whose journal cannot be read is skipped without an error. `pve-tasks HOST` lists Proxmox tasks started in the window.
- `file-tail HOST PATH [RUNNER...]` reads what was appended to a file since the last run, by device, inode and byte offset. Existing inode-only cursors keep their offsets for the first pull if the inode still matches. A rotated file starts again at its beginning; lines written to the old file after the last run are lost. A line still being written when read is split in two. The helper needs Linux procfs and GNU coreutils. If the file shrinks during a read, the run fails and retries; a truncate-and-regrow inside one read can remain indistinguishable. It uses the private `-- cursor-bytes:` marker so the raw capture keeps exact bytes, including a partial final line and trailing blank lines; NUL bytes are kept in raw files but shown as U+FFFD in the searchable text.
- `docker-logs [HOST [RUNNER...]]` reads every running Docker container for the window, on this machine or inside a guest (`docker-logs host1 pct exec 9 --`). If listing containers or reading a container fails, the collector retries the window.
- `condense` is a text filter: lines that differ only in times, long numbers, decimals and hex IDs become the first of them plus ` [xN]`. A health check every second becomes one line per run. Short numbers such as status codes stay apart. Use it after any other filter (`'jq ... | bin/condense'`); search the raw file when you need every exact value.
- `pihole HOST [RUNNER...]` reads Pi-hole's DNS query database read-only for the window: time, client, type, domain, status (Pi-hole's numeric codes). A busy network makes tens of thousands of lines an hour, so an `ask` stream fits.
- `loki JOB [FILTER]` and `prom QUERY STEP` ask Loki and Prometheus for the window. The Loki helper uses Bash and fails the window if any page fails. Loki answers in pages of 5000 lines; lines that share a nanosecond across a page boundary can be skipped.

## Run

```bash
python3 adapters/streams/collect.py                      # every due stream; run it from a 5-minute timer
python3 adapters/streams/collect.py host1-journal        # one stream now
python3 adapters/streams/collect.py cpu-hourly --since 2026-12-01 --until 2026-12-02
```

A stream can also own the periodic Markdown session tree refresh described in
[../sessions/README.md](../sessions/README.md):

```text
sessions 75m 'python3 /path/to/adapters/sessions/refresh.py "$HOME/.local/share/mousa/sessions"'
```

This refreshes the existing tree. The refresh leaves stdout empty, so the collector
tracks only the run status rather than copying session prose into stream logs. A
75-minute stream becomes due at 60 minutes on a five-minute timer because the
collector runs streams at 80% of their configured interval. Use this instead of a
separate session refresh timer; it is not a replacement for the reader check timer.
The collector's per-command timeout applies to the refresh, so do not remove the old
timer before verifying that one catch-up pass succeeds within its configured timeout.

A window asked for with `--since` goes to its own file and does not move the stream's cursor; asking again replaces that file. Exit status is 1 if any stream failed; the others still run.

## Files

Under `~/.local/share/mousa/streams/` (private, created mode 0700):

- `<name>/<YYYY-MM-DD>.log`: scrubbed text, appended per run, named by the UTC day of the window's last second. A window that crosses midnight goes wholly into the later day. Search with `rg words ~/.local/share/mousa/streams/`.
- `<name>/<YYYY-MM-DD>.raw.gz`: the command's output exactly as received, one gzip member per run (`zcat` or `rg -z` read it).
- `<name>/cursor` (window end), `<name>/source-cursor`, `<name>/last` (the last run line).
- Day text files older than 7 days are gzipped on the next run (`--gzip-after DAYS`); `rg -z` searches them.
- `runs-YYYY-MM.log`: one line per run: `<time> <name> ok|fail <since> <until> <text lines> <raw bytes> <seconds>`.
- `CATALOG`: one line per stream: name, every, last window end, day files, text bytes, last status and time.

A failed command or filter writes no day file and does not move the cursor, so the next run retries the same window. An invalid window cursor or source cursor also holds that stream without advancing it, while other streams still run; the catalog marks the window cursor as `invalid`. A capture write failure leaves cursors unchanged. Failed appends roll back to their prior lengths; asked windows stage both files before replacing them individually. A failure after capture but before cursor publication can cause a duplicate on retry. The runs log and `<name>/last` still record command and capture failures. Do not copy what a monitoring system already keeps: make it an `ask` stream and keep only the answers you asked for.

## What changed: digest

```bash
python3 adapters/streams/digest.py              # today so far, against the 7 days before
python3 adapters/streams/digest.py --day 2026-12-05 --top 10
```

No separate timer. One collector line appends each run under `digest/`:

```text
digest 6h 'python3 /path/to/adapters/streams/digest.py'
```

The directory named `digest` is never read, and `--skip NAME` (repeatable) leaves out others, so a run cannot list itself. It opens with the error-like kinds of line that no earlier day of the same stream had, across all streams, most frequent first. For a stream without earlier days it prints only its most frequent error-like lines, and says so once at the top. For each other stream with something to say it prints a volume line when the day has at least 50 lines and runs at three times or a third of the median day (pro rata for today), and the kinds of line never seen in the earlier days, most frequent first, error-like ones (`!`) ahead. Each points at `NAME/DAY.log:LINE`. Lines are compared after the `condense` mask (times, long numbers, decimals, hex IDs) and then every remaining digit, so status codes and short counts fold together. `condense` still keeps those short numbers apart. No state: it reads the day files each time. Lines matching a regular expression in `~/.config/mousa/digest-ignore` (one per line, `#` comments; `--ignore FILE`) are never shown: keep it to clearly harmless lines.

From a digest line to the evidence:

```bash
cd ~/.local/share/mousa/streams
sed -n '120,140p' NAME/DAY.log                         # the line and its neighbours
rg -F 'error writing block' NAME/                      # every day it appears
rg -z -F 'error writing block' NAME/DAY.raw.gz         # each raw occurrence, unfolded
rg -l -F 'sda' */DAY.log                               # other streams that mention it
```

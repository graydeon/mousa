# Streams

`collect.py` pulls logs and data from anywhere a shell command can reach and keeps them as plain day files for searching with ripgrep. One config line per stream, one command for all of them, Python standard library only.

## Config

`~/.config/mousa/streams`, one stream per line, fields quoted like a shell:

```
# name         every  command                                                     [text filter]
host1-journal  5m     'if [ -n "$CURSOR" ]; then o="--after-cursor=$CURSOR"; else o="--since=@$SINCE"; fi; ssh host1 journalctl -q -o short-iso --show-cursor "\"$o\""'
host1-tasks    15m    'ssh host1 pvesh get /cluster/tasks --output-format json' 'jq -r ".[] | select(.starttime >= $SINCE and .starttime < $UNTIL) | [(.starttime|todate), .node, .type, .id, .user, .status] | @tsv"'
ct101-journal  5m     'ssh host1 pct exec 101 -- journalctl -q -o short-iso --since=@$SINCE --until=@$UNTIL'
proxy-errors   1h     'ssh proxy journalctl -q -u caddy -p warning --since=@$SINCE --until=@$UNTIL'
cpu-hourly     ask    'curl -sG "$PROM/api/v1/query_range" --data-urlencode "query=avg by (instance) (rate(node_cpu_seconds_total{mode!=\"idle\"}[5m]))" -d start=$SINCE -d end=$UNTIL -d step=3600' 'jq -r ".data.result[] | .metric.instance as \$i | .values[] | [(.[0]|todate), \$i, .[1]] | @tsv"'
```

- `every` is how often the stream is due (`30s`, `5m`, `1h`, `1d`), or `ask` for a stream that runs only on request.
- The command runs with `SINCE` and `UNTIL` (Unix seconds) set. The window starts where the last good run ended, so a command that honours both neither skips nor repeats lines.
- A source with its own cursor can end its output with a line `-- cursor: X` (journalctl `--show-cursor` does). `X` is kept beside the stream and given back as `CURSOR` next time. A journal read by cursor never misses an entry that arrived late.
- The optional text filter turns the raw output into searchable text (JSON to lines, numbers to a summary). It gets the same variables.

## Run

```bash
python3 adapters/streams/collect.py                      # every due stream; run it from a 5-minute timer
python3 adapters/streams/collect.py host1-journal        # one stream now
python3 adapters/streams/collect.py cpu-hourly --since 2026-12-01 --until 2026-12-02
```

A window asked for with `--since` goes to its own file and does not move the stream's cursor; asking again replaces that file. Exit status is 1 if any stream failed; the others still run.

## Files

Under `~/.local/share/mousa/streams/` (private, created mode 0700):

- `<name>/<YYYY-MM-DD>.log`: scrubbed text, appended per run, named by the UTC day the window ended. Search with `rg words ~/.local/share/mousa/streams/`.
- `<name>/<YYYY-MM-DD>.raw.gz`: the command's output exactly as received, one gzip member per run (`zcat` or `rg -z` read it).
- `<name>/cursor` (window end), `<name>/source-cursor`, `<name>/last` (the last run line).
- `runs.log`: one line per run: `<time> <name> ok|fail <since> <until> <text lines> <raw bytes> <seconds>`.
- `CATALOG`: one line per stream: name, every, last window end, day files, text bytes, last status and time.

A failed command or filter writes nothing and does not move the cursor, so the next run retries the same window. A run killed after writing but before saving its cursor repeats that one window next time: a duplicate, never a gap. Do not copy what a monitoring system already keeps: make it an `ask` stream and keep only the answers you asked for.

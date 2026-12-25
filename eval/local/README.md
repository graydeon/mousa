# Replay

Replays ordered tool calls against three recall policies, offline, on a
temporary store that is removed afterwards. No model is called.

```sh
go run ./eval/local replay
go run ./eval/local replay --no-latency --format json
```

| Arm | Policy |
| --- | --- |
| `pull_only` | No hook. Only a `mousa query` call in the trace reaches memory. |
| `always_inject` | Every tool call queries with its command, path and error, and shows the top 3 notes within 400 bytes. |
| `deterministic_push` | The hook's gate, on the events the installed hooks receive. |

## Metrics

- Trigger rate: injections per tool call. The target is below 5%.
- Recall: labelled points where the arm injected every labelled note.
- False interruption: an injection at a call or compaction not labelled as a
  rescue. The rate is over all such points. An injection of the wrong note at a
  labelled point counts as a miss, not as a false interruption.
- Injected bytes per session: bytes of injected text over sessions.
- Background LLM tokens: zero by construction, not measured.
- Latency: in process by default, with the store and state already open.
  `--hook-binary PATH` also runs that built `mousa hook` once per hooked call
  and times the whole process.

Without latency (`--no-latency`), two runs print the same bytes.

## Fixtures

`testdata/*.jsonl` holds one synthetic session per file, one line per note,
call or compaction. `{"filler":N}` expands to N ordinary successful calls. All
files share one store. `rescue` names the notes that would help at that point.

## Your own transcripts

```sh
go run ./eval/local replay --transcripts ~/.claude/projects --max-sessions 20
```

Transcripts are only read. The output holds counts and times: no commands,
errors, paths, note text or session IDs. There are no labels, so recall and
false interruptions print as `n/a`.

The store is seeded as `mousa init` would be, from up to 300 transcript files
older by modification time than the replayed ones. Older files that repeat a
replayed call are left out. Your own notes are not in it.

What this mode covers, and how it differs from the live hook:

- A session is one transcript file, including a subagent's own file.
- Only calls with a recorded result are replayed. A result marked as an error
  is replayed as `PostToolUseFailure`, which may include calls you denied or
  interrupted.
- A compaction is a user row marked `isCompactSummary`.
- Notes are dated at the time of the run, not of the original session.
- There is no 50 ms deadline, so nothing is lost to a timeout.

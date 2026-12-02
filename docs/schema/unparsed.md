# unparsed.jsonl

JSON Lines: one line per file the snapshot did not parse whole. These are the files
behind the counts of `quality.census` in [receipt.json](receipt.md), named one by one.

The receipt keeps counts, the most frequent causes and capped samples, so it stays
the same size on any repository. This file is for a reader that needs to know
whether a particular file was seen: an empty answer about a file listed here means
the graph did not read it, not that the file has nothing in it.

Three kinds of file are listed:

- `skipped`: an extractor claims the file and it produced no fact. `cause` is the
  one `census.top_skip_causes` counts it under.
- `excluded_by_kind`: no enabled extractor claims the file. `kind` is its extension,
  as `census.excluded_kinds` counts it.
- `partial`: the file produced facts and its parser left an error node, so what
  follows the error may be unread. The census counts it as parsed. `cause` is the
  parse error.

Files dropped by an ignore glob are not listed: the configuration excluded them, and
`skipped_sample` names the globs.

The file is written beside facts.jsonl on every snapshot, empty when every file was
parsed whole. `receipt.json` lists it in `output_hashes` when this run wrote it. A
graph that was restored from disk and written again without its file lists (it holds
the counts and not the files) is written without this file, and an earlier one is
removed, rather than written incomplete.

## Line object

| Field | Type | Present when | Meaning |
|---|---|---|---|
| `repo` | string | the file has a repository label | Repository label |
| `file` | string | always | Path relative to the repository |
| `bucket` | string | always | `skipped`, `excluded_by_kind` or `partial` |
| `cause` | string | `skipped` and `partial` | Why the file produced no fact, or the parse error |
| `kind` | string | `excluded_by_kind` | The file's extension, or `(no extension)` |

Lines are sorted by `repo`, then `file`.

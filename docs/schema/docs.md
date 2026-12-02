# docs.jsonl

JSON Lines: one line per symbol or module that carries a `doc` in
[facts.jsonl](facts.md), holding the whole comment its author wrote on it, and one
line per file whose own doc is not its module's (see [File docs](#file-docs)).

`doc` in facts.jsonl is the comment's first paragraph, cut at 300 bytes, because
every reader of the graph pays for what a fact holds. This file is for a reader
that indexes the comments themselves: a search index, an embedding store, a
documentation site. Join a line to its fact by `id`.

The file is written by the `docs` renderer, which is on by default. A
configuration that lists `renderers:` without it writes no `docs.jsonl`. A
snapshot with nothing documented writes the file empty. `receipt.json` lists it
in `output_hashes` when this run wrote it, so a reader can tell the file from one
an earlier run left behind.

In a multi-repo run every repository's output directory receives the same file,
covering the whole linked graph; each line names its repository.

## Line object

| Field | Type | Present when | Meaning |
|---|---|---|---|
| `id` | string, 32 lowercase hex chars | always | The fact's `id` in facts.jsonl. Ids are identities, not unique keys: two overloads share one, and each is its own line |
| `repo` | string | the fact has a repository label | Repository label |
| `kind` | string | always | `symbol` or `module` |
| `name` | string | always | The fact's name |
| `file` | string | always | The fact's file; for a module, its directory. On a file doc line, the file the comment opens |
| `line` | int | the fact has a line | 1-based line of the declaration |
| `file_doc` | bool | a file doc line | `true`: the line is the doc of the file `file` names, not of the module itself. Absent on every other line |
| `doc` | string | always | The whole comment: its lines without the indentation they share, one blank line between paragraphs and none at either end, comment markers removed. Cut at a word and ended with `...` past 8 KiB. Equal to the fact's `doc` when the comment is one paragraph |

Lines are sorted by `id`, a fact's own line before its file doc lines, file doc
lines by `file`, then by `line` and `doc`. A line repeated exactly is written once.

## File docs

A module is a directory, and its `doc` is the package's: the docstring of a Python
`__init__.py`, the inner doc of a Rust `lib.rs`, `main.rs` or `mod.rs`, the file-level
block of a TypeScript index file. The other files of the directory may each open with a
doc of their own. Each is a line with `file_doc: true`:

| Language | A file's own doc |
|---|---|
| Python | The module docstring of a file other than `__init__.py` |
| Rust | The `//!` or `/*! */` doc opening a file that is not its module's own doc file. A `foo.rs` beside a `foo/` directory documents that module, and is not repeated here |
| TypeScript / JavaScript | A JSDoc block among the comments opening a file other than the index file its directory's doc comes from, carrying `@fileoverview`, `@file`, `@overview`, `@module` or `@packageDocumentation`. A bare JSDoc block is the first export's, and a licence comment nobody's |

Other languages have no such convention, and their files get no line.

The line's `id`, `repo`, `kind` and `name` are its module's, so it joins to the
module fact; `file` is the file's path, in the module's directory. It carries no
`line`. The module need not have a `doc` of its own: such a module has file doc
lines and no other. facts.jsonl does not hold file docs, not even as a summary. A
reader that predates `file_doc` keys such a line by a file no fact has.

What counts as a comment, per language, is the same as for `doc`: see the `doc`
prop in [facts.md](facts.md).

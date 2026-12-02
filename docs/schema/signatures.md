# signatures.jsonl

JSON Lines: one line per function, method, getter, class, interface, struct or enum,
holding its declaration as written, up to its body, on one line.

facts.jsonl holds what a symbol is and how it connects, not how it is written. This file
is for a reader that shows a symbol without its source, or indexes it for search. Join a
line to its fact by `id`.

The file is written by the `signatures` renderer, which is off by default. Turn it on by
listing it in `renderers:` in `mcp-arch.yaml`, with the renderers you keep:

```yaml
renderers: [llm_context, flows, docs, signatures]
```

The text is read from the source files again when the snapshot is written, so the graph
holds none of it, and facts.jsonl is the same with the renderer on or off. A snapshot
with no such symbol writes the file empty. `receipt.json` lists it in `output_hashes`
when this run wrote it, so a reader can tell the file from one an earlier run left
behind.

In a multi-repo run the file covers the whole linked graph, and each line names its
repository; each repository's source is read from its own checkout.

## Line object

| Field | Type | Present when | Meaning |
|---|---|---|---|
| `id` | string, 32 lowercase hex chars | always | The fact's `id` in facts.jsonl. Overloads share one, and each is its own line |
| `repo` | string | the fact has a repository label | Repository label |
| `kind` | string | always | `symbol` |
| `name` | string | always | The fact's name |
| `file` | string | always | The fact's file |
| `line` | int | always | 1-based line of the declaration |
| `signature` | string | always | The declaration, see below |

Lines are sorted by `id`, then `line`, then `signature`. A line repeated exactly is
written once. Text is written without HTML escaping: `->` is `->`, not `->`.

## What the signature holds

The declaration's text from its own line, after any annotation lines (`@Override`,
`#[inline]`, `[Attr]`, including an annotation whose arguments run over several lines),
up to where its body opens, joined into one line. A decorator above a Python `def` is
not on the declaration's line and is not included. Whitespace runs become one space,
none is left just inside a bracket, and a trailing comma before a closing bracket or at
the end, left by a list broken across lines, is dropped. Past 2 KiB it is cut at a word
and ended with `...`.

It is read from the text, not from each language's syntax tree. Lines are read on
while the declaration is open: inside parentheses or brackets, or into a next line that
continues it (one that starts with `{`, `->`, `throws`, `where`, `extends` and the like,
or after a line ending in `,` or `->`, or that brings the parameters after a C return
type on its own line). It stops at the body's opener outside parentheses and brackets:

- a `{`, or in a `.py` or `.pyi` file a `:` after the parameters;
- a `=>`, or a ` = ` after the parameters: `fun f() = x` is `fun f()`;
- a `;` that ends the declaration, as in an abstract method.

What that means for a reader:

- A brace inside a return type written out as an object type stops the signature there.
- A bracket inside a string literal in a default value is counted as a bracket.
- A declaration with no opener (a Ruby `def`) ends on the first line where its brackets
  are closed and the next line does not continue it.

A symbol gets no line when its file cannot be read when the snapshot is written, or when
its declaration's text does not contain the last part of its name: then the span no
longer describes the file on disk.

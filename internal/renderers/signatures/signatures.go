// Package signatures writes signatures.jsonl: the declaration of each function, method
// and type, as written, up to its body, one symbol per line.
//
// facts.jsonl holds what a symbol is and how it connects, not how it is written. A
// reader that shows a symbol without its source, or indexes it for search, wants the
// line a programmer would read first, and reads it here, joined to facts.jsonl by id.
//
// The text is read from the source files again when the snapshot is rendered, so the
// graph carries none of it, in memory or in facts.jsonl.
package signatures

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/enola-labs/enola/internal/facts"
)

// Name is the renderer's name in a config's renderers list.
const Name = "signatures"

// ArtifactName is the file the renderer writes.
const ArtifactName = "signatures.jsonl"

// Line is one line of signatures.jsonl. ID is the fact's id in facts.jsonl.
type Line struct {
	ID        string `json:"id"`
	Repo      string `json:"repo,omitempty"`
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	File      string `json:"file"`
	Line      int    `json:"line"`
	Signature string `json:"signature"`
}

// kinds are the symbol kinds with a declaration worth reading: what can be called, and
// the types that hold it. A variable's or a constant's line is its value.
var kinds = map[string]bool{
	facts.SymbolFunc: true, facts.SymbolMethod: true, facts.SymbolGetter: true,
	facts.SymbolClass: true, facts.SymbolInterface: true, facts.SymbolStruct: true,
	facts.SymbolEnum: true,
}

type Renderer struct{}

func New() *Renderer { return &Renderer{} }

func (r *Renderer) Name() string { return Name }

// Render writes nothing: the text is in the source files. See RenderSource.
func (r *Renderer) Render(context.Context, *facts.Snapshot) ([]facts.Artifact, error) {
	return nil, nil
}

// RenderSource produces signatures.jsonl, sorted by id, then line, then text, with
// exact repeats dropped. It reads each file once. A symbol whose file cannot be read,
// or whose declaration line does not name it, gets no line: its span no longer
// describes the file on disk. The file is written empty when no symbol has one, so a
// consumer can tell "none" from "not run".
func (r *Renderer) RenderSource(ctx context.Context, _ *facts.Snapshot, store *facts.Store, repoPaths map[string]string) ([]facts.Artifact, error) {
	type at struct{ root, rel string }
	byFile := map[at][]int{}
	all := store.FactsRef()
	for i := range all {
		f := &all[i]
		if f.Kind != facts.KindSymbol || f.File == "" || f.Line <= 0 || f.EndLine < f.Line || !kinds[f.PropString("symbol_kind")] {
			continue
		}
		root := repoPaths[f.Repo]
		if root == "" {
			continue
		}
		rel := f.File
		if f.RepoPrefixed {
			rel = strings.TrimPrefix(rel, f.Repo+"/")
		}
		k := at{root, rel}
		byFile[k] = append(byFile[k], i)
	}
	files := make([]at, 0, len(byFile))
	for k := range byFile {
		files = append(files, k)
	}
	sort.Slice(files, func(i, j int) bool {
		if files[i].root != files[j].root {
			return files[i].root < files[j].root
		}
		return files[i].rel < files[j].rel
	})

	var lines []Line
	for _, k := range files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		src, err := os.ReadFile(filepath.Join(k.root, filepath.FromSlash(k.rel)))
		if err != nil {
			continue
		}
		starts := lineStarts(src)
		python := strings.HasSuffix(k.rel, ".py") || strings.HasSuffix(k.rel, ".pyi")
		for _, i := range byFile[k] {
			f := &all[i]
			if f.Line > len(starts) {
				continue
			}
			sig := facts.Signature(src[starts[f.Line-1]:], 1, f.EndLine-f.Line+1, python)
			if sig == "" || !strings.Contains(sig, shortName(f.Name)) {
				continue
			}
			lines = append(lines, Line{
				ID: f.Identity(), Repo: f.Repo, Kind: f.Kind, Name: f.Name,
				File: f.File, Line: f.Line, Signature: sig,
			})
		}
	}
	sort.Slice(lines, func(i, j int) bool {
		a, b := lines[i], lines[j]
		if a.ID != b.ID {
			return a.ID < b.ID
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		return a.Signature < b.Signature
	})
	// Written without HTML escaping: `->`, `<T>` and `&self` are most of what a
	// signature is, and a consumer reading `\u003e` has to undo it.
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	for i, l := range lines {
		if i > 0 && l == lines[i-1] {
			continue
		}
		if err := enc.Encode(l); err != nil {
			return nil, err
		}
	}
	return []facts.Artifact{{Name: ArtifactName, Content: buf.Bytes(), Type: "application/x-ndjson"}}, nil
}

// shortName is the last part of a symbol's name, the one its declaration writes:
// `place` for `shop/cart.Cart.place`.
func shortName(name string) string {
	if i := strings.LastIndexAny(name, "./:#"); i >= 0 {
		return name[i+1:]
	}
	return name
}

// lineStarts returns the byte offset at which each line of src begins.
func lineStarts(src []byte) []int {
	starts := []int{0}
	for i, b := range src {
		if b == '\n' {
			starts = append(starts, i+1)
		}
	}
	return starts
}

// Package docsjsonl writes docs.jsonl: the comment each documented symbol and module
// carries, in full, one fact per line.
//
// facts.jsonl holds a fact's doc, the first paragraph of its comment, because every
// reader of the graph pays for what it holds. A reader that indexes the comments
// themselves wants all of the text, and reads it here, joined to facts.jsonl by id.
package docsjsonl

import (
	"bytes"
	"context"
	"encoding/json"
	"path"
	"sort"

	"github.com/enola-labs/enola/internal/facts"
)

// Name is the renderer's name in a config's renderers list.
const Name = "docs"

// ArtifactName is the file the renderer writes.
const ArtifactName = "docs.jsonl"

// Line is one line of docs.jsonl. ID is the fact's id in facts.jsonl; Doc is the
// whole comment, or the fact's doc when that is all of it.
//
// A FileDoc line is the doc of one file of a module, not the module's own: ID is the
// module's, and File is the file the comment opens. A reader that predates it keys
// the line by a file no fact has, and so leaves it alone.
type Line struct {
	ID      string `json:"id"`
	Repo    string `json:"repo,omitempty"`
	Kind    string `json:"kind"`
	Name    string `json:"name"`
	File    string `json:"file"`
	Line    int    `json:"line,omitempty"`
	FileDoc bool   `json:"file_doc,omitempty"`
	Doc     string `json:"doc"`
}

type Renderer struct{}

func New() *Renderer { return &Renderer{} }

func (r *Renderer) Name() string { return Name }

// Render writes nothing: the full texts are in the store's side table, not on the
// snapshot's facts. See RenderStore.
func (r *Renderer) Render(context.Context, *facts.Snapshot) ([]facts.Artifact, error) {
	return nil, nil
}

// RenderStore produces docs.jsonl, sorted by id, the fact's own line before its
// files' lines by file, then by line and text, with exact
// repeats dropped: two overloads share an id, and the same comment recorded twice
// is one line. It is written empty for a snapshot with no documented fact, so a
// consumer can tell "none" from "not run".
func (r *Renderer) RenderStore(_ context.Context, _ *facts.Snapshot, store *facts.Store) ([]facts.Artifact, error) {
	var lines []Line
	for _, f := range store.FactsRef() {
		key := facts.FactKey{Repo: f.Repo, Kind: f.Kind, Name: f.Name, File: f.File}
		if f.Kind == facts.KindModule {
			for base, text := range store.FileDocs(key) {
				lines = append(lines, Line{
					ID: f.Identity(), Repo: f.Repo, Kind: f.Kind, Name: f.Name,
					File: path.Join(f.File, base), FileDoc: true, Doc: text,
				})
			}
		}
		doc := f.PropString(facts.PropDoc)
		if doc == "" {
			continue
		}
		if full := store.DocText(key); full != "" {
			doc = full
		}
		lines = append(lines, Line{
			ID: f.Identity(), Repo: f.Repo, Kind: f.Kind,
			Name: f.Name, File: f.File, Line: f.Line, Doc: doc,
		})
	}
	sort.Slice(lines, func(i, j int) bool {
		a, b := lines[i], lines[j]
		if a.ID != b.ID {
			return a.ID < b.ID
		}
		if a.FileDoc != b.FileDoc {
			return !a.FileDoc
		}
		if a.FileDoc && a.File != b.File {
			return a.File < b.File
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		return a.Doc < b.Doc
	})
	var buf bytes.Buffer
	for i, l := range lines {
		if i > 0 && l == lines[i-1] {
			continue
		}
		b, err := json.Marshal(l)
		if err != nil {
			return nil, err
		}
		buf.Write(b)
		buf.WriteByte('\n')
	}
	return []facts.Artifact{{Name: ArtifactName, Content: buf.Bytes(), Type: "application/x-ndjson"}}, nil
}

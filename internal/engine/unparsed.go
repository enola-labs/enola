package engine

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"sort"

	"github.com/enola-labs/enola/internal/facts"
)

// unparsedArtifact names every file a snapshot did not parse whole: the files behind the
// census counts on the receipt, one JSON line each. See facts.FileCensus.Files.
const unparsedArtifact = "unparsed.jsonl"

// unparsedCensuses are the censuses whose files make up b's graph: each member's in a
// graph of several repositories, the snapshot's own otherwise.
func (b *snapshotBundle) unparsedCensuses() []*facts.FileCensus {
	if len(b.members) > 1 {
		out := make([]*facts.FileCensus, 0, len(b.members))
		for _, m := range b.members {
			out = append(out, m.Census)
		}
		return out
	}
	if b.snapshot == nil {
		return nil
	}
	return []*facts.FileCensus{b.snapshot.Meta.Census}
}

// renderUnparsed is unparsed.jsonl for b, sorted by repository and then file, or false
// when some census of b has no list: a graph restored from a receipt, which holds the
// counts and not the files. A file written from it would read as "nothing missed".
// It is written empty when every file was parsed, so a reader can tell "none" from
// "not written".
func renderUnparsed(b *snapshotBundle) ([]byte, bool) {
	var all []facts.UnparsedFile
	for _, c := range b.unparsedCensuses() {
		if c == nil || !c.FilesListed {
			return nil, false
		}
		all = append(all, c.Files...)
	}
	sort.SliceStable(all, func(i, j int) bool {
		if all[i].Repo != all[j].Repo {
			return all[i].Repo < all[j].Repo
		}
		return all[i].File < all[j].File
	})
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	for _, u := range all {
		if err := enc.Encode(u); err != nil {
			return nil, false
		}
	}
	return buf.Bytes(), true
}

// restoreUnparsed gives the censuses restored with a graph the file lists unparsed.jsonl
// in f holds, so a graph that is extended and written again writes them back for the
// repositories it did not re-read. Each line goes to the census of its repository; a
// census with no line is listed and empty, since the file names every file of the
// graph that was not parsed whole.
func restoreUnparsed(f *os.File, single *facts.SnapshotMeta, members map[string]facts.SnapshotMeta) error {
	info, err := f.Stat()
	if err != nil {
		return err
	}
	byRepo := map[string][]facts.UnparsedFile{}
	sc := bufio.NewScanner(io.NewSectionReader(f, 0, info.Size()))
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		var u facts.UnparsedFile
		if err := json.Unmarshal(sc.Bytes(), &u); err != nil {
			return err
		}
		byRepo[u.Repo] = append(byRepo[u.Repo], u)
	}
	if err := sc.Err(); err != nil {
		return err
	}
	list := func(m *facts.SnapshotMeta) {
		if m.Census == nil {
			return
		}
		c := *m.Census
		c.Files, c.FilesListed = byRepo[m.RepoLabel], true
		m.Census = &c
	}
	if len(members) > 1 {
		for path, m := range members {
			list(&m)
			members[path] = m
		}
		return nil
	}
	list(single)
	return nil
}

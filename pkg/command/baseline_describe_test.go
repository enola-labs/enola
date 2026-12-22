package command

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/engine"
	"github.com/enola-labs/enola/internal/facts"
)

// A cluster's baseline meta carries its anchor member's provenance. What the
// baseline describes is every member, each with its own commit, so a dirty
// member that is not the anchor is not hidden behind the anchor's clean one.
func TestDescribeBaseline_ClusterListsEveryMember(t *testing.T) {
	dir := t.TempDir()
	members := []facts.SnapshotMeta{
		{RepoPath: "/src/api", RepoLabel: "api", Git: &facts.GitInfo{Ref: "main", Commit: "aaaaaaaaaaaaaaaa", Remote: "github.com/org/api"}},
		{RepoPath: "/src/web", RepoLabel: "web", Git: &facts.GitInfo{Ref: "feature", Commit: "bbbbbbbbbbbbbbbb", Dirty: true}},
	}
	data, err := json.Marshal(members)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, engine.MembersMetaFile), data, 0o644); err != nil {
		t.Fatal(err)
	}
	snap := &facts.Snapshot{Meta: facts.SnapshotMeta{RepoPath: "/src/api", Git: members[0].Git}}

	var b strings.Builder
	describeBaseline(&b, snap, dir)
	got := b.String()
	for _, want := range []string{
		"  Repos:     a cluster of 2 repositories\n             api  /src/api\n             web  /src/web\n",
		"  Git:       api  main @ aaaaaaaaaaaa",
		"             web  feature @ bbbbbbbbbbbb",
		"dirty (uncommitted changes)",
		"  Remote:    api  github.com/org/api\n",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "Repo: ") {
		t.Fatalf("a cluster baseline must not name one member as its repository:\n%s", got)
	}
}

func TestDescribeBaseline_OneRepositoryUnchanged(t *testing.T) {
	snap := &facts.Snapshot{Meta: facts.SnapshotMeta{RepoPath: "/src/api", Git: &facts.GitInfo{Ref: "main", Commit: "aaaaaaaaaaaaaaaa"}}}
	var b strings.Builder
	describeBaseline(&b, snap, t.TempDir())
	if got := b.String(); !strings.Contains(got, "  Repo:      /src/api\n  Git:       main @ aaaaaaaaaaaa") || strings.Contains(got, "Repos:") {
		t.Fatalf("single-repository baseline changed:\n%s", got)
	}
}

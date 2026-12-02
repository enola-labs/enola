package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/enola-labs/enola/internal/facts"
)

// The tests in this file run the built binary the way a consumer that loads the
// snapshot into its own store does (docs/INTEGRATING.md): `enola --generate
// <repo>` as a subprocess, then nothing but the contract artifacts.
//
// internal/facts/wireformat_test.go pins the field NAMES by marshaling structs,
// and the goldens pin extractor output per language. Neither runs the binary,
// and neither checks what a reader relies on ACROSS the artifacts: that a
// target_id names a fact that is in the file, that the receipt counts the file
// it sits beside, that an unchanged tree keeps its snapshot_id. Those are the
// assertions here. They are invariants rather than goldens: an extractor change
// that adds, removes or renames facts must not have to touch this file.

const consumerFixtures = "../../internal/engine/testdata/repos"

type consumerSnapshot struct {
	dir      string
	facts    []map[string]any
	ids      map[string]map[string]any // fact id -> one record carrying it
	receipt  map[string]any
	insights []map[string]any
}

// generateAsConsumer runs `enola --generate <target>` with the environment pair
// INTEGRATING.md step 2 prescribes, and returns stderr. Stdout is discarded: it
// is not part of the contract.
func generateAsConsumer(t *testing.T, bin, home, workDir, target string, extra ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, append([]string{"--generate", target}, extra...)...)
	cmd.Dir = workDir
	cmd.Env = append(sandboxEnv(home), "ENOLA_NO_PROMPTS=1")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("enola --generate %s: %v\n%s", target, err, stderr.String())
	}
	return stderr.String()
}

func copyFixture(t *testing.T, name, dst string) string {
	t.Helper()
	src := filepath.Join(consumerFixtures, filepath.FromSlash(name))
	if err := os.CopyFS(dst, os.DirFS(src)); err != nil {
		t.Fatalf("copying fixture %s: %v", name, err)
	}
	return dst
}

// decodeJSON decodes with UseNumber, so an integer field that started arriving
// as 1.0 or "1" is distinguishable from 1.
func decodeJSON(t *testing.T, data []byte, into any) {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(into); err != nil {
		t.Fatalf("decoding %.80q: %v", data, err)
	}
}

func readConsumerSnapshot(t *testing.T, repo string) consumerSnapshot {
	t.Helper()
	return readConsumerSnapshotDir(t, filepath.Join(repo, ".enola"))
}

func readConsumerSnapshotDir(t *testing.T, dir string) consumerSnapshot {
	t.Helper()
	snap := consumerSnapshot{dir: dir, ids: map[string]map[string]any{}}
	read := func(name string) []byte {
		data, err := os.ReadFile(filepath.Join(snap.dir, name))
		if err != nil {
			t.Fatalf("contract artifact missing after a successful run: %v", err)
		}
		return data
	}

	for i, line := range bytes.Split(bytes.TrimRight(read("facts.jsonl"), "\n"), []byte("\n")) {
		var fact map[string]any
		decodeJSON(t, line, &fact)
		if fact == nil {
			t.Fatalf("facts.jsonl line %d is not a JSON object: %.80q", i+1, line)
		}
		snap.facts = append(snap.facts, fact)
		if id, ok := fact["id"].(string); ok {
			snap.ids[id] = fact
		}
	}

	decodeJSON(t, read("receipt.json"), &snap.receipt)

	// A reader iterates insights.json; `null` for "no findings" would be a type error.
	raw := bytes.TrimSpace(read("insights.json"))
	if !bytes.HasPrefix(raw, []byte("[")) {
		t.Fatalf("insights.json must be a JSON array, got %.40q", raw)
	}
	decodeJSON(t, raw, &snap.insights)
	return snap
}

func isFactID(v any) bool {
	s, ok := v.(string)
	if !ok || len(s) != 32 {
		return false
	}
	return strings.Trim(s, "0123456789abcdef") == ""
}

func nonEmptyString(v any) bool {
	s, ok := v.(string)
	return ok && s != ""
}

// wholeNumber reports whether v was written as a JSON integer, and its value.
func wholeNumber(v any) (int64, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	i, err := n.Int64()
	return i, err == nil
}

// assertFactsContract checks the per-record shape and the references between
// records. It returns how many resolved references it followed, so a caller can
// tell a passing run from a run that had nothing to check.
func assertFactsContract(t *testing.T, snap consumerSnapshot) (targetIDs int) {
	t.Helper()
	identity := map[string][4]string{}
	for i, fact := range snap.facts {
		where := "facts.jsonl line " + strconv.Itoa(i+1)
		for _, key := range []string{"kind", "name", "repo"} {
			if !nonEmptyString(fact[key]) {
				t.Errorf("%s: %q must be a non-empty string, got %#v", where, key, fact[key])
			}
		}
		if !isFactID(fact["id"]) {
			t.Errorf("%s: id must be 32 lowercase hex characters, got %#v", where, fact["id"])
			continue
		}
		for _, key := range []string{"line", "end_line"} {
			if v, present := fact[key]; present {
				if _, ok := wholeNumber(v); !ok {
					t.Errorf("%s: %q must be an integer, got %#v", where, key, v)
				}
			}
		}

		// The id is derived from (repo, kind, name, file). Records may share
		// one, and a reader collapses them onto one node, which is only sound
		// while they agree on all four.
		file, _ := fact["file"].(string)
		key := [4]string{fact["repo"].(string), fact["kind"].(string), fact["name"].(string), file}
		id := fact["id"].(string)
		if prev, seen := identity[id]; seen && prev != key {
			t.Errorf("%s: id %s is shared by %v and %v", where, id, prev, key)
		}
		identity[id] = key

		relations, _ := fact["relations"].([]any)
		for _, entry := range relations {
			relation, ok := entry.(map[string]any)
			if !ok || !nonEmptyString(relation["kind"]) || !nonEmptyString(relation["target"]) {
				t.Errorf("%s: relation must be {kind, target, target_id?}, got %#v", where, entry)
				continue
			}
			targetID, present := relation["target_id"]
			if !present {
				continue
			}
			if !isFactID(targetID) || snap.ids[targetID.(string)] == nil {
				t.Errorf("%s: relation %v -> %v carries target_id %#v, which names no fact in the snapshot",
					where, relation["kind"], relation["target"], targetID)
				continue
			}
			targetIDs++
		}
	}
	return targetIDs
}

func assertReceiptContract(t *testing.T, snap consumerSnapshot) {
	t.Helper()
	receipt := snap.receipt
	if v, ok := wholeNumber(receipt["format_version"]); !ok || v != 1 {
		t.Errorf("receipt format_version must be the integer 1, got %#v", receipt["format_version"])
	}
	for _, key := range []string{"snapshot_id", "enola_version", "extractor_version", "generated_at"} {
		if !nonEmptyString(receipt[key]) {
			t.Errorf("receipt %q must be a non-empty string, got %#v", key, receipt[key])
		}
	}
	if v, ok := wholeNumber(receipt["fact_count"]); !ok || int(v) != len(snap.facts) {
		t.Errorf("receipt fact_count = %#v, facts.jsonl has %d records", receipt["fact_count"], len(snap.facts))
	}
	if v, ok := wholeNumber(receipt["insight_count"]); !ok || int(v) != len(snap.insights) {
		t.Errorf("receipt insight_count = %#v, insights.json has %d entries", receipt["insight_count"], len(snap.insights))
	}

	hashes, _ := receipt["output_hashes"].(map[string]any)
	for _, name := range []string{"facts.jsonl", "insights.json"} {
		data, err := os.ReadFile(filepath.Join(snap.dir, name))
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(data)
		if want := "sha256:" + hex.EncodeToString(sum[:]); hashes[name] != want {
			t.Errorf("receipt output_hashes[%q] = %#v, the file on disk hashes to %s", name, hashes[name], want)
		}
	}

	quality, ok := receipt["quality"].(map[string]any)
	if !ok {
		t.Fatalf("receipt quality must be an object, got %#v", receipt["quality"])
	}
	counts := map[string]int64{}
	for _, key := range []string{"files_seen", "files_parsed", "parse_errors"} {
		v, ok := wholeNumber(quality[key])
		if !ok {
			t.Errorf("receipt quality.%s must be an integer, got %#v", key, quality[key])
		}
		counts[key] = v
	}
	if counts["files_parsed"] > counts["files_seen"] {
		t.Errorf("receipt quality: files_parsed %d exceeds files_seen %d", counts["files_parsed"], counts["files_seen"])
	}
}

// assertInsightsContract returns how many evidence fact_ids it resolved.
func assertInsightsContract(t *testing.T, snap consumerSnapshot) (factIDs int) {
	t.Helper()
	for i, insight := range snap.insights {
		if !nonEmptyString(insight["title"]) || !nonEmptyString(insight["source"]) {
			t.Errorf("insight %d: title and source must be non-empty strings, got %#v / %#v",
				i, insight["title"], insight["source"])
		}
		evidence, _ := insight["evidence"].([]any)
		for _, entry := range evidence {
			item, ok := entry.(map[string]any)
			if !ok {
				t.Errorf("insight %d: evidence entry must be an object, got %#v", i, entry)
				continue
			}
			factID, present := item["fact_id"]
			if !present {
				continue
			}
			if !isFactID(factID) || snap.ids[factID.(string)] == nil {
				t.Errorf("insight %q cites fact_id %#v, which names no fact in the snapshot", insight["title"], factID)
				continue
			}
			factIDs++
		}
	}
	return factIDs
}

// assertFlowsContract checks flows.json against the facts it points at, and
// returns how many flows it holds. Every id in it is a fact id a reader joins
// on, so one that names no fact is a broken edge in the reader's graph.
func assertFlowsContract(t *testing.T, snap consumerSnapshot) int {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(snap.dir, "flows.json"))
	if err != nil {
		t.Fatalf("contract artifact missing after a successful run: %v", err)
	}
	hashes, _ := snap.receipt["output_hashes"].(map[string]any)
	sum := sha256.Sum256(data)
	if want := "sha256:" + hex.EncodeToString(sum[:]); hashes["flows.json"] != want {
		t.Errorf("receipt output_hashes[\"flows.json\"] = %#v, the file on disk hashes to %s", hashes["flows.json"], want)
	}

	var doc map[string]any
	decodeJSON(t, data, &doc)
	if _, ok := doc["roots"].(map[string]any); !ok {
		t.Errorf("flows.json roots must be an object, got %#v", doc["roots"])
	}
	// A reader iterates flows; `null` for "no flows" would be a type error.
	flows, ok := doc["flows"].([]any)
	if !ok {
		t.Fatalf("flows.json flows must be an array, got %#v", doc["flows"])
	}
	if total, ok := wholeNumber(doc["total"]); !ok || int(total) < len(flows) {
		t.Errorf("flows.json total = %#v, with %d flows listed", doc["total"], len(flows))
	}

	names := func(id any) bool { return isFactID(id) && snap.ids[id.(string)] != nil }
	// A reference carries the name and file of the fact its id names, so a reader
	// that shows one and joins on the other shows the fact it joined.
	agrees := func(where, what string, ref map[string]any, kind string) {
		if !names(ref["id"]) {
			t.Errorf("%s: %s id %#v names no fact in the snapshot", where, what, ref["id"])
			return
		}
		fact := snap.ids[ref["id"].(string)]
		if kind != "" && fact["kind"] != kind {
			t.Errorf("%s: %s id %#v names a %v, not a %s", where, what, ref["id"], fact["kind"], kind)
		}
		if ref["name"] != fact["name"] || asString(ref["file"]) != asString(fact["file"]) {
			t.Errorf("%s: %s is %v in %v, its id names %v in %v",
				where, what, ref["name"], ref["file"], fact["name"], fact["file"])
		}
	}
	flowNames := map[string]bool{}
	for _, entry := range flows {
		flow, _ := entry.(map[string]any)
		flowNames[asString(flow["name"])] = true
	}
	seen := map[string]bool{}
	for i, entry := range flows {
		flow, _ := entry.(map[string]any)
		where := fmt.Sprintf("flow %d (%v)", i+1, flow["name"])
		if !isFactID(flow["id"]) || seen[flow["id"].(string)] {
			t.Errorf("%s: id %#v must be 32 hex characters and unique", where, flow["id"])
			continue
		}
		seen[flow["id"].(string)] = true
		if rank, ok := wholeNumber(flow["rank"]); !ok || int(rank) != i+1 {
			t.Errorf("%s: rank = %#v at position %d", where, flow["rank"], i+1)
		}
		for _, key := range []string{"name", "mechanism", "summary"} {
			if !nonEmptyString(flow[key]) {
				t.Errorf("%s: %q must be a non-empty string, got %#v", where, key, flow[key])
			}
		}
		entryRef, _ := flow["entry"].(map[string]any)
		agrees(where, "entry", entryRef, "symbol")
		routes, _ := flow["routes"].([]any)
		for _, r := range routes {
			route, _ := r.(map[string]any)
			agrees(where, "route", route, "route")
		}
		nested, _ := flow["nested_in"].([]any)
		for _, outer := range nested {
			if !flowNames[asString(outer)] {
				t.Errorf("%s: nested_in names %#v, which is no flow in the file", where, outer)
			}
		}
		metrics, _ := flow["metrics"].(map[string]any)
		for _, key := range []string{"reach", "modules", "max_depth", "unresolved_calls"} {
			if _, ok := wholeNumber(metrics[key]); !ok {
				t.Errorf("%s: metrics.%s must be an integer, got %#v", where, key, metrics[key])
			}
		}
		placed := map[string]bool{}
		stages, _ := flow["stages"].([]any)
		for j, st := range stages {
			stage, _ := st.(map[string]any)
			if order, ok := wholeNumber(stage["order"]); !ok || int(order) != j+1 {
				t.Errorf("%s: stage %d has order %#v", where, j+1, stage["order"])
			}
			if !names(stage["id"]) {
				t.Errorf("%s: stage %v carries id %#v, which names no fact in the snapshot", where, stage["name"], stage["id"])
				continue
			}
			agrees(where, "stage", stage, "")
			// A stage sits under the entry (no parent) or under an earlier stage.
			if parent, present := stage["parent"]; present && !placed[fmt.Sprint(parent)] {
				t.Errorf("%s: stage %v names parent %#v, which is no earlier stage", where, stage["name"], parent)
			}
			placed[stage["id"].(string)] = true
		}
	}
	return len(flows)
}

// assertDocsContract checks docs.jsonl against facts.jsonl, which it is joined to
// by id, and returns how many lines it holds. Each line names a fact, agrees with
// it on what the id is derived from, and holds the comment the fact's doc prop
// summarizes; every fact with a doc prop has its line. A file_doc line is the doc of
// one file of a module: it names the module, and a file in the module's directory.
func assertDocsContract(t *testing.T, snap consumerSnapshot) int {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(snap.dir, "docs.jsonl"))
	if err != nil {
		t.Fatalf("contract artifact missing after a successful run: %v", err)
	}
	hashes, _ := snap.receipt["output_hashes"].(map[string]any)
	sum := sha256.Sum256(data)
	if want := "sha256:" + hex.EncodeToString(sum[:]); hashes["docs.jsonl"] != want {
		t.Errorf("receipt output_hashes[\"docs.jsonl\"] = %#v, the file on disk hashes to %s", hashes["docs.jsonl"], want)
	}

	// Overloads share an id and may carry different comments, so an id has a set
	// of doc props, and a line must summarize to one of them.
	summaries := map[string]map[string]bool{}
	for _, fact := range snap.facts {
		doc, _ := propsOf(fact)[facts.PropDoc].(string)
		if doc == "" {
			continue
		}
		id := fact["id"].(string)
		if summaries[id] == nil {
			summaries[id] = map[string]bool{}
		}
		summaries[id][doc] = true
	}

	covered := map[string]bool{}
	var count int
	for i, raw := range bytes.Split(data, []byte("\n")) {
		if len(raw) == 0 {
			continue
		}
		count++
		where := "docs.jsonl line " + strconv.Itoa(i+1)
		var line map[string]any
		decodeJSON(t, raw, &line)
		if !isFactID(line["id"]) || snap.ids[line["id"].(string)] == nil {
			t.Errorf("%s: id %#v names no fact in facts.jsonl", where, line["id"])
			continue
		}
		id := line["id"].(string)
		fact := snap.ids[id]
		if v, present := line["file_doc"]; present {
			if v != true {
				t.Errorf("%s: file_doc is written only as true, got %#v", where, v)
			}
			for _, key := range []string{"repo", "kind", "name"} {
				if asString(line[key]) != asString(fact[key]) {
					t.Errorf("%s: %s = %#v, the module its id names has %#v", where, key, line[key], fact[key])
				}
			}
			if asString(fact["kind"]) != facts.KindModule {
				t.Errorf("%s: a file doc names a %v, not a module", where, fact["kind"])
			}
			if file := asString(line["file"]); path.Dir(file) != path.Clean(asString(fact["file"])) {
				t.Errorf("%s: file %q is not in the module's directory %q", where, file, fact["file"])
			}
			if facts.DocSummary(asString(line["doc"])) == "" {
				t.Errorf("%s: a file doc with no text", where)
			}
			continue
		}
		for _, key := range []string{"repo", "kind", "name", "file"} {
			if asString(line[key]) != asString(fact[key]) {
				t.Errorf("%s: %s = %#v, the fact its id names has %#v", where, key, line[key], fact[key])
			}
		}
		if v, present := line["line"]; present {
			if _, ok := wholeNumber(v); !ok {
				t.Errorf("%s: line must be an integer, got %#v", where, v)
			}
		}
		doc := asString(line["doc"])
		if !summaries[id][facts.DocSummary(doc)] {
			t.Errorf("%s: the comment of %v summarizes to %q, which is no doc prop the fact carries (%v)",
				where, line["name"], facts.DocSummary(doc), summaries[id])
		}
		covered[id] = true
	}
	for id := range summaries {
		if !covered[id] {
			t.Errorf("fact %v (%s) carries a doc prop and has no line in docs.jsonl", snap.ids[id]["name"], id)
		}
	}
	return count
}

func propsOf(fact map[string]any) map[string]any {
	props, _ := fact["props"].(map[string]any)
	return props
}

func TestConsumerContract_SingleRepository(t *testing.T) {
	bin := enolaBinary(t)
	home := t.TempDir()
	repo := copyFixture(t, "python_sample", filepath.Join(t.TempDir(), "shop"))

	// The repository is both the argument and the working directory, so a
	// repository-local mcp-arch.yaml is honored and no other one can be.
	stderr := generateAsConsumer(t, bin, home, repo, repo)

	// A consumer records the resolved-configuration line with its ingestion log.
	var configLine string
	for _, line := range strings.Split(stderr, "\n") {
		if strings.HasPrefix(line, "enola:") {
			configLine = line
			break
		}
	}
	if !strings.Contains(configLine, "using built-in defaults") {
		t.Errorf("stderr must report the resolved configuration on an `enola:` line, got %q", configLine)
	}

	snap := readConsumerSnapshot(t, repo)
	assertReceiptContract(t, snap)
	if n := assertFactsContract(t, snap); n == 0 {
		t.Error("no relation in the snapshot carries a target_id; the reference checks ran on nothing")
	}
	if n := assertInsightsContract(t, snap); n == 0 {
		t.Error("no insight evidence carries a fact_id; the reference checks ran on nothing")
	}
	if n := assertFlowsContract(t, snap); n == 0 {
		t.Error("flows.json lists no flow; the reference checks ran on nothing")
	}
	if n := assertDocsContract(t, snap); n == 0 {
		t.Error("docs.jsonl holds no comment; the join checks ran on nothing")
	}
	if docs, err := os.ReadFile(filepath.Join(snap.dir, "docs.jsonl")); err != nil || !bytes.Contains(docs, []byte(`"file_doc":true`)) {
		t.Error("docs.jsonl holds no file doc; the file doc checks ran on nothing")
	}

	// Every fact of a single-repository snapshot carries the same label, and
	// without a git remote that label is the checkout directory name.
	symbolKinds := map[string]bool{}
	for _, fact := range snap.facts {
		if fact["repo"] != "shop" {
			t.Fatalf("fact %v is labelled repo %#v, want the directory name \"shop\"", fact["name"], fact["repo"])
		}
		if fact["kind"] == "symbol" {
			kind, _ := propsOf(fact)["symbol_kind"].(string)
			symbolKinds[kind] = true
		}
	}
	// A reader derives method ownership from these three values.
	for _, kind := range []string{"class", "method", "function"} {
		if !symbolKinds[kind] {
			t.Errorf("no symbol with symbol_kind %q in a Python fixture that declares one (saw %v)", kind, symbolKinds)
		}
	}

	// snapshot_id is what a consumer keys "nothing changed, skip the load" on.
	generateAsConsumer(t, bin, home, repo, repo)
	again := readConsumerSnapshot(t, repo)
	if again.receipt["snapshot_id"] != snap.receipt["snapshot_id"] {
		t.Errorf("snapshot_id changed across two runs over an unchanged tree: %v then %v",
			snap.receipt["snapshot_id"], again.receipt["snapshot_id"])
	}
	// flows.json is byte-stable over an unchanged tree, as facts.jsonl is.
	firstHashes, _ := snap.receipt["output_hashes"].(map[string]any)
	againHashes, _ := again.receipt["output_hashes"].(map[string]any)
	for _, name := range []string{"flows.json", "docs.jsonl"} {
		if firstHashes[name] != againHashes[name] {
			t.Errorf("%s changed across two runs over an unchanged tree: %v then %v",
				name, firstHashes[name], againHashes[name])
		}
	}
}

func TestConsumerContract_NoFindingsIsAnEmptyArray(t *testing.T) {
	bin := enolaBinary(t)
	repo := filepath.Join(t.TempDir(), "tiny")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "main.go"), []byte("package main\n\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	generateAsConsumer(t, bin, t.TempDir(), repo, repo)

	snap := readConsumerSnapshot(t, repo)
	if len(snap.insights) != 0 {
		t.Skipf("the fixture now yields %d insight(s); it no longer exercises the empty case", len(snap.insights))
	}
	assertReceiptContract(t, snap)
	assertFactsContract(t, snap)
	// A main that calls nothing is an entry and not a flow: the file is written
	// with an empty list, never left out and never null.
	if n := assertFlowsContract(t, snap); n != 0 {
		t.Errorf("a program that calls nothing has no flow, got %d", n)
	}
	// Nothing is documented: the file is written empty, never left out.
	if n := assertDocsContract(t, snap); n != 0 {
		t.Errorf("a program with no comment has no docs line, got %d", n)
	}
}

// A cluster config in the form a consumer generates: absolute, JSON-quoted
// member paths, in a directory that is none of the members. One member is a
// git clone whose directory name differs from its remote's repository name.
func TestConsumerContract_Cluster(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	bin := enolaBinary(t)
	home := t.TempDir()
	checkouts := t.TempDir()
	server := copyFixture(t, "ts_express_multirepo/server", filepath.Join(checkouts, "srv-checkout"))
	consumer := copyFixture(t, "ts_express_multirepo/consumer", filepath.Join(checkouts, "consumer"))
	// The fixture's handlers call nothing, so it has no flow. Two entries that call
	// into the client, one through the other, give the cluster flows and a nested
	// one. The inner entry sits in its own directory: two mains of one module share
	// a symbol name, and the call between them would not resolve. They are written to the copy so the goldens that share the fixture stay
	// as they are.
	entries := map[string]string{
		"report/main.ts": "import { listOrdersThroughHelper } from \"../ordersClient\";\n\n" +
			"// main prints the orders the server holds.\n" +
			"export async function main() {\n  console.log(await listOrdersThroughHelper());\n}\n",
		"cli.ts": "import { createOrderThroughHelper } from \"./ordersClient\";\n" +
			"import { main as report } from \"./report/main\";\n\n" +
			"// main places an order, then prints what the server holds.\n" +
			"export async function main() {\n  await createOrderThroughHelper({});\n  await report();\n}\n",
	}
	if err := os.MkdirAll(filepath.Join(consumer, "src", "report"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, src := range entries {
		if err := os.WriteFile(filepath.Join(consumer, "src", filepath.FromSlash(name)), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", server, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
		cmd.Env = sandboxEnv(home)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q")
	git("add", "-A")
	git("commit", "-q", "-m", "fixture")
	git("remote", "add", "origin", "https://example.com/acme/server.git")

	configDir := t.TempDir()
	config := filepath.Join(configDir, "cluster.yaml")
	lines := []string{"repos:"}
	for _, member := range []string{server, consumer} {
		quoted, err := json.Marshal(member)
		if err != nil {
			t.Fatal(err)
		}
		lines = append(lines, "  - "+string(quoted))
	}
	if err := os.WriteFile(config, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// The whole linked graph lands once, in the directory --out names, and no member's
	// own .enola receives a copy of it.
	out := filepath.Join(t.TempDir(), "graph")
	generateAsConsumer(t, bin, home, configDir, config, "--out", out)
	for _, member := range []string{server, consumer} {
		if _, err := os.Stat(filepath.Join(member, ".enola", "facts.jsonl")); err == nil {
			t.Errorf("%s received a copy of the cluster's graph", filepath.Base(member))
		}
	}
	snap := readConsumerSnapshotDir(t, out)
	assertReceiptContract(t, snap)
	assertFactsContract(t, snap)
	assertInsightsContract(t, snap)
	if n := assertFlowsContract(t, snap); n == 0 {
		t.Error("the cluster's flows.json lists no flow; the reference checks ran on nothing")
	}
	if flows, err := os.ReadFile(filepath.Join(snap.dir, "flows.json")); err != nil || !bytes.Contains(flows, []byte(`"nested_in"`)) {
		t.Error("no flow of the cluster is nested in another; the nested_in checks ran on nothing")
	}
	if n := assertDocsContract(t, snap); n == 0 {
		t.Error("the cluster's docs.jsonl holds no comment; the join checks ran on nothing")
	}

	// A member is labelled by its remote's repository name, else by its
	// directory name. A consumer maps labels back to members with exactly that
	// rule, reading the remote from the member's entry in the cluster's receipt.
	labels := map[string]bool{}
	for _, fact := range snap.facts {
		labels[fact["repo"].(string)] = true
	}
	if len(labels) != 2 || !labels["server"] || !labels["consumer"] {
		t.Errorf("repo labels = %v, want exactly server (from the remote) and consumer (from the directory)", labels)
	}
	members, _ := snap.receipt["members"].([]any)
	var serverEntry map[string]any
	for _, m := range members {
		if entry, _ := m.(map[string]any); entry["repo"] == "server" {
			serverEntry = entry
		}
	}
	if len(members) != 2 || serverEntry == nil {
		t.Fatalf("the cluster's receipt has %d member entries and none for server: %#v", len(members), members)
	}
	gitInfo, _ := serverEntry["git"].(map[string]any)
	if gitInfo["remote"] != "example.com/acme/server" {
		t.Errorf("the git member's entry git.remote = %#v, want the normalized remote", gitInfo["remote"])
	}

	// A client call carries its calling symbol and the server routes it
	// reaches, each by name and by resolved id.
	var linked int
	for _, fact := range snap.facts {
		props := propsOf(fact)
		if fact["kind"] != "route" || props["role"] != "client" {
			continue
		}
		if callerID, present := props["caller_id"]; present {
			caller := snap.ids[asString(callerID)]
			if caller == nil || caller["kind"] != "symbol" || caller["name"] != props["caller"] {
				t.Errorf("client route %v: caller_id %#v does not name the symbol %#v", fact["name"], callerID, props["caller"])
			}
		}
		matches, _ := props["matched_routes"].([]any)
		for _, entry := range matches {
			match, _ := entry.(map[string]any)
			route := snap.ids[asString(match["id"])]
			if route == nil || route["kind"] != "route" || route["name"] != match["name"] || route["repo"] != match["repo"] {
				t.Errorf("client route %v: matched_routes entry %#v does not name a route fact", fact["name"], entry)
				continue
			}
			if fact["repo"] == "consumer" && route["repo"] == "server" && props["caller_id"] != nil {
				linked++
			}
		}
	}
	if linked == 0 {
		t.Error("no client route in consumer resolved to a route in server with a caller_id; the cluster was not linked")
	}
}

func asString(v any) string {
	s, _ := v.(string)
	return s
}

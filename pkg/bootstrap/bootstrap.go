package bootstrap

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/enola-labs/enola/internal/clientspec"
	"github.com/enola-labs/enola/internal/clilog"
	"github.com/enola-labs/enola/internal/config"
	"github.com/enola-labs/enola/internal/engine"
	"github.com/enola-labs/enola/internal/explainers/complexity"
	"github.com/enola-labs/enola/internal/explainers/constraints"
	"github.com/enola-labs/enola/internal/explainers/coverage"
	crossrepoexp "github.com/enola-labs/enola/internal/explainers/crossrepo"
	"github.com/enola-labs/enola/internal/explainers/cycles"
	"github.com/enola-labs/enola/internal/explainers/deadmethods"
	"github.com/enola-labs/enola/internal/explainers/depth"
	"github.com/enola-labs/enola/internal/explainers/domain"
	"github.com/enola-labs/enola/internal/explainers/entrypoints"
	"github.com/enola-labs/enola/internal/explainers/finalinherit"
	"github.com/enola-labs/enola/internal/explainers/godclass"
	"github.com/enola-labs/enola/internal/explainers/hotspots"
	"github.com/enola-labs/enola/internal/explainers/importclosure"
	"github.com/enola-labs/enola/internal/explainers/intentcheck"
	"github.com/enola-labs/enola/internal/explainers/layers"
	"github.com/enola-labs/enola/internal/explainers/messagingcoverage"
	packwerkexp "github.com/enola-labs/enola/internal/explainers/packwerk"
	"github.com/enola-labs/enola/internal/explainers/queryloops"
	"github.com/enola-labs/enola/internal/explainers/surface"
	"github.com/enola-labs/enola/internal/explainers/unusedroutes"
	"github.com/enola-labs/enola/internal/explainers/vendoredcandidates"
	"github.com/enola-labs/enola/internal/extractors/ansibleextractor"
	"github.com/enola-labs/enola/internal/extractors/asyncapiextractor"
	"github.com/enola-labs/enola/internal/extractors/avroextractor"
	"github.com/enola-labs/enola/internal/extractors/cppextractor"
	"github.com/enola-labs/enola/internal/extractors/dartextractor"
	"github.com/enola-labs/enola/internal/extractors/dbtextractor"
	"github.com/enola-labs/enola/internal/extractors/dotnetextractor"
	"github.com/enola-labs/enola/internal/extractors/goextractor"
	"github.com/enola-labs/enola/internal/extractors/grpcextractor"
	"github.com/enola-labs/enola/internal/extractors/hclextractor"
	"github.com/enola-labs/enola/internal/extractors/helmextractor"
	"github.com/enola-labs/enola/internal/extractors/javaextractor"
	"github.com/enola-labs/enola/internal/extractors/k8sextractor"
	"github.com/enola-labs/enola/internal/extractors/kotlinextractor"
	"github.com/enola-labs/enola/internal/extractors/lookmlextractor"
	"github.com/enola-labs/enola/internal/extractors/manifestextractor"
	"github.com/enola-labs/enola/internal/extractors/mdintent"
	"github.com/enola-labs/enola/internal/extractors/openapiextractor"
	"github.com/enola-labs/enola/internal/extractors/phpextractor"
	"github.com/enola-labs/enola/internal/extractors/pythonextractor"
	"github.com/enola-labs/enola/internal/extractors/regoextractor"
	"github.com/enola-labs/enola/internal/extractors/rubyextractor"
	"github.com/enola-labs/enola/internal/extractors/rustextractor"
	"github.com/enola-labs/enola/internal/extractors/scalaextractor"
	"github.com/enola-labs/enola/internal/extractors/swiftextractor"
	"github.com/enola-labs/enola/internal/extractors/tsextractor"
	"github.com/enola-labs/enola/internal/extractors/vespaextractor"
	"github.com/enola-labs/enola/internal/facts"
	"github.com/enola-labs/enola/internal/history"
	"github.com/enola-labs/enola/internal/linkers/binders/clientseam"
	"github.com/enola-labs/enola/internal/linkers/binders/deployedcode"
	"github.com/enola-labs/enola/internal/linkers/binders/emberresolver"
	"github.com/enola-labs/enola/internal/linkers/binders/frameworkroots"
	"github.com/enola-labs/enola/internal/linkers/binders/generatedclients"
	"github.com/enola-labs/enola/internal/linkers/binders/generatedreach"
	"github.com/enola-labs/enola/internal/linkers/binders/grpcclientfqn"
	"github.com/enola-labs/enola/internal/linkers/binders/grpcimpl"
	"github.com/enola-labs/enola/internal/linkers/binders/httphandler"
	"github.com/enola-labs/enola/internal/linkers/binders/importaliases"
	"github.com/enola-labs/enola/internal/linkers/binders/inheritedcalls"
	"github.com/enola-labs/enola/internal/linkers/binders/jvmforeign"
	"github.com/enola-labs/enola/internal/linkers/binders/kmpswift"
	"github.com/enola-labs/enola/internal/linkers/binders/messagingcontract"
	"github.com/enola-labs/enola/internal/linkers/binders/mixinowner"
	"github.com/enola-labs/enola/internal/linkers/binders/moduleedges"
	"github.com/enola-labs/enola/internal/linkers/binders/openapiimpl"
	"github.com/enola-labs/enola/internal/linkers/binders/pythonimports"
	"github.com/enola-labs/enola/internal/linkers/binders/releaseaddresses"
	"github.com/enola-labs/enola/internal/linkers/binders/stimulusresolver"
	"github.com/enola-labs/enola/internal/linkers/binders/storageclients"
	"github.com/enola-labs/enola/internal/linkers/binders/storedfuncs"
	"github.com/enola-labs/enola/internal/linkers/binders/swiftc"
	"github.com/enola-labs/enola/internal/linkers/binders/swiftmetal"
	"github.com/enola-labs/enola/internal/linkers/binders/testexercises"
	"github.com/enola-labs/enola/internal/linkers/binders/topiccalls"
	"github.com/enola-labs/enola/internal/linkers/binders/uniffi"
	"github.com/enola-labs/enola/internal/linkers/binders/unmatchedroutes"
	"github.com/enola-labs/enola/internal/linkers/binders/vendoredspecs"
	"github.com/enola-labs/enola/internal/linkers/binders/warehouselineage"
	"github.com/enola-labs/enola/internal/linkers/binders/workflowsteps"
	"github.com/enola-labs/enola/internal/linkers/binders/workloadsource"
	deploymentsignal "github.com/enola-labs/enola/internal/linkers/crossrepo/signals/deployment"
	graphqlsignal "github.com/enola-labs/enola/internal/linkers/crossrepo/signals/graphqlsig"
	httpsignal "github.com/enola-labs/enola/internal/linkers/crossrepo/signals/http"
	importsignal "github.com/enola-labs/enola/internal/linkers/crossrepo/signals/imports"
	kafkasignal "github.com/enola-labs/enola/internal/linkers/crossrepo/signals/kafka"
	sharedcodesignal "github.com/enola-labs/enola/internal/linkers/crossrepo/signals/sharedcode"
	workflowsignal "github.com/enola-labs/enola/internal/linkers/crossrepo/signals/workflow"
	"github.com/enola-labs/enola/internal/linkers/vocab"
	"github.com/enola-labs/enola/internal/metrics"
	"github.com/enola-labs/enola/internal/orphans"
	"github.com/enola-labs/enola/internal/perf"
	"github.com/enola-labs/enola/internal/renderers/docsjsonl"
	"github.com/enola-labs/enola/internal/renderers/flowsjson"
	"github.com/enola-labs/enola/internal/renderers/llmcontext"
	"github.com/enola-labs/enola/internal/renderers/signatures"
	"github.com/enola-labs/enola/internal/resolve"
	"github.com/enola-labs/enola/internal/server"
	"github.com/enola-labs/enola/internal/workspace"
	"github.com/enola-labs/enola/pkg/plan"

	pkghistory "github.com/enola-labs/enola/pkg/history"
	"github.com/enola-labs/enola/pkg/plugin"
	"github.com/enola-labs/enola/pkg/status"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Engine wraps the internal engine with a public interface.
type Engine struct {
	eng *engine.Engine
}

// Store returns the underlying fact store.
func (e *Engine) Store() *facts.Store {
	return e.eng.Store()
}

// BindersByStage names every binder the engine runs on each snapshot, split by the
// stage it declares, each in registration order.
func (e *Engine) BindersByStage() (preLink, postLink []string) {
	for _, b := range e.eng.Binders() {
		if b.Stage() == plugin.StagePreLink {
			preLink = append(preLink, b.Name())
		} else {
			postLink = append(postLink, b.Name())
		}
	}
	return preLink, postLink
}

// Snapshot returns the last generated snapshot, or nil.
func (e *Engine) Snapshot() *facts.Snapshot {
	return e.eng.Snapshot()
}

// Drift is the set of files that moved since the snapshot was taken. Aliased rather
// than redefined so its methods (Any, Count, Summary) come with it and the two
// packages cannot drift apart.
type Drift = engine.Drift

// Drift reports whether the loaded snapshot still matches repoPath's working tree, by
// re-walking and re-hashing. It re-reads every walked file, so it belongs at a
// deliberate decision point (a diff, a validation) rather than on a hot read path.
func (e *Engine) Drift(repoPath string) (Drift, error) {
	return e.eng.Drift(repoPath)
}

func (e *Engine) DriftFromMeta(repoPath string, meta facts.SnapshotMeta) (Drift, error) {
	return e.eng.DriftFromMeta(repoPath, meta)
}

func (e *Engine) MetaFor(repoPath string) facts.SnapshotMeta {
	return e.eng.MetaFor(repoPath)
}

// ActiveRepo returns the absolute repo path of the currently loaded snapshot,
// or "" if none is loaded. Used to attribute tool usage to the repo a call
// actually operated on.
func (e *Engine) ActiveRepo() string {
	if snap := e.eng.Snapshot(); snap != nil {
		return snap.Meta.RepoPath
	}
	return ""
}

// ActiveGraphDir is the directory holding the loaded graph: the repository's own
// output dir, or a cluster's own directory. Empty when nothing is loaded.
func (e *Engine) ActiveGraphDir() string {
	if members := e.eng.Members(); len(members) > 1 {
		return e.eng.GraphDir(members)
	}
	if repo := e.ActiveRepo(); repo != "" {
		return e.eng.OutputDir(repo)
	}
	return ""
}

// SetSnapshot sets the snapshot (used when auto-loading from disk).
func (e *Engine) SetSnapshot(snap *facts.Snapshot) {
	e.eng.SetSnapshot(snap)
}

// RestoreFromDir restores a persisted snapshot into the engine (see engine.RestoreFromDir).
func (e *Engine) RestoreFromDir(dir string, repoPaths map[string]string, singleRepoLabel string) error {
	return e.eng.RestoreFromDir(dir, repoPaths, singleRepoLabel)
}

// ExtractFiles returns the facts for a few files of the tree at root, with no snapshot.
func (e *Engine) ExtractFiles(ctx context.Context, root, repoLabel string, files []string) ([]facts.Fact, error) {
	return e.eng.ExtractFiles(ctx, root, repoLabel, files)
}

// IgnoredFiles is which of files ExtractFiles leaves out by the ignore settings.
func (e *Engine) IgnoredFiles(root string, files []string) ([]string, error) {
	return e.eng.IgnoredFiles(root, files)
}

// SetPersistCache controls whether the per-extractor cache is written to disk.
func (e *Engine) SetPersistCache(persist bool) {
	e.eng.SetPersistCache(persist)
}

// ResolveFactFile returns the absolute filesystem path for a fact's File field.
func (e *Engine) ResolveFactFile(f *facts.Fact) string {
	return e.eng.ResolveFactFile(f)
}

// RepoPaths returns the repo label -> absolute path mapping.
func (e *Engine) RepoPaths() map[string]string {
	return e.eng.RepoPaths()
}

// Config returns the engine config.
func (e *Engine) Config() *config.Config {
	return e.eng.Config()
}

// Resolver returns the name resolver over the engine's loaded graph.
func (e *Engine) Resolver() resolve.Resolver {
	r := resolve.Resolver{Store: e.eng.Store(), RepoPaths: e.eng.RepoPaths()}
	if snap := e.eng.Snapshot(); snap != nil {
		r.RepoPath = snap.Meta.RepoPath
	}
	return r
}

// ResolverFor is Resolver over a recorded revision, whose graph is built for this
// call and not published.
func (e *Engine) ResolverFor(snap *facts.Snapshot) resolve.Resolver {
	return resolve.Resolver{Store: e.eng.GraphOf(snap.Facts), RepoPaths: e.eng.RepoPaths(), RepoPath: snap.Meta.RepoPath}
}

// GenerateCluster is engine.Engine.GenerateCluster: repoPaths indexed as one linked
// graph, published once. A failure names the repository it happened in.
func (e *Engine) GenerateCluster(ctx context.Context, repoPaths []string, appendFirst bool) ([]*facts.Snapshot, error) {
	return e.eng.GenerateCluster(ctx, repoPaths, appendFirst)
}

// GenerateSnapshot runs the full pipeline: walk -> extract -> explain -> render.
func (e *Engine) GenerateSnapshot(ctx context.Context, repoPath string, appendMode bool) (*facts.Snapshot, error) {
	return e.eng.GenerateSnapshot(ctx, repoPath, appendMode)
}

// WriteArtifacts writes all snapshot artifacts to the output directory.
func (e *Engine) WriteArtifacts(repoPath string) error {
	return e.eng.WriteArtifacts(repoPath)
}

// CheckUnchanged reports whether the graph of members on disk is what a generate would
// write now; see engine.Engine.CheckUnchanged.
func (e *Engine) CheckUnchanged(members []string) engine.Unchanged {
	return e.eng.CheckUnchanged(members)
}

// SetRestoreDocTexts makes a restore read the whole doc comments back, for a graph
// that will be extended; see engine.Engine.SetRestoreDocTexts.
func (e *Engine) SetRestoreDocTexts(on bool) { e.eng.SetRestoreDocTexts(on) }

// WriteGraph writes the published graph where it belongs: one repository's into its
// own output directory, a cluster's into the cluster's; see engine.Engine.WriteGraph.
func (e *Engine) WriteGraph() error {
	return e.eng.WriteGraph()
}

// WriteGlobalReceipt refreshes the graph-wide receipt at ~/.enola/receipt.json
// and this workspace's own copy under ~/.enola/graphs/.
func (e *Engine) WriteGlobalReceipt() error {
	return e.eng.WriteGlobalReceipt()
}

// SetSessionClient records the PID of the agent session this engine serves, which
// keys the session receipt a restart restores from. NewServer sets it to the
// server's parent process.
func (e *Engine) SetSessionClient(pid int) {
	e.eng.SetSessionClient(pid)
}

// GraphReceipt returns the receipt for the graph THIS engine currently holds,
// assembled in memory. A viewer with several servers running must use this
// rather than reading ~/.enola/receipt.json, which describes whichever process
// generated a snapshot last. Nil when no snapshot is loaded.
func (e *Engine) GraphReceipt() *facts.GraphReceipt {
	return e.eng.GraphReceipt()
}

// DashboardState returns one immutable publication for a dashboard request.
// Its store, snapshot, and graph receipt always describe the same generation.
func (e *Engine) DashboardState() (*facts.Store, *facts.Snapshot, *facts.GraphReceipt) {
	return e.eng.DashboardState()
}

// SetBaseline pins the on-disk snapshot of the graph of members as the diff
// baseline: one repository's, or a cluster's in its own directory.
func (e *Engine) SetBaseline(members ...string) error {
	return e.eng.SetBaseline(members...)
}

// GraphDir is the directory holding the graph of members; see engine.Engine.GraphDir.
func (e *Engine) GraphDir(members []string) string {
	return e.eng.GraphDir(members)
}

// GraphMeta is the meta the graph of members writes; see engine.Engine.GraphMeta.
func (e *Engine) GraphMeta(members []string) facts.SnapshotMeta {
	return e.eng.GraphMeta(members)
}

// OutputDir returns the absolute .enola output directory for repoPath.
// CurrentMeta returns the identity half of the SnapshotMeta this engine would write,
// without parsing anything — enough for diff.CompareMeta to say whether a baseline is
// still usable.
func (e *Engine) CurrentMeta(repoPath string) *facts.SnapshotMeta { return e.eng.CurrentMeta(repoPath) }

func (e *Engine) OutputDir(repoPath string) string {
	return e.eng.OutputDir(repoPath)
}

// LoadSnapshotDir reads a persisted snapshot (facts.jsonl + insights.json +
// snapshot.meta.json) from dir into an in-memory Snapshot for diffing.
func LoadSnapshotDir(dir string) (*facts.Snapshot, error) {
	return engine.LoadSnapshotDir(dir)
}

// GetArtifact returns the content of a named artifact.
func (e *Engine) GetArtifact(name string) ([]byte, error) {
	return e.eng.GetArtifact(name)
}

// RegisterExtractor adds an extractor to the engine.
func (e *Engine) RegisterExtractor(ext plugin.Extractor) {
	e.eng.RegisterExtractor(ext)
}

func (e *Engine) Extractors() []plugin.Extractor {
	return e.eng.Extractors()
}

// RegisterExplainer adds an explainer to the engine.
func (e *Engine) RegisterExplainer(exp plugin.Explainer) {
	e.eng.RegisterExplainer(exp)
}

// RegisterRenderer adds a renderer to the engine.
func (e *Engine) RegisterRenderer(rnd plugin.Renderer) {
	e.eng.RegisterRenderer(rnd)
}

// Server wraps the MCP server with a public interface.
type Server struct {
	srv *server.Server
}

// Run starts the MCP server on the stdio transport.
func (s *Server) Run(ctx context.Context) error {
	return s.srv.Run(ctx)
}

// RestoreInBackground restores this workspace's graph with AutoLoadSnapshot while the
// server is already serving, so the handshake is immediate and a closed stdin ends the
// process mid-restore. Tool calls wait for it. Call it once, before Run.
func (s *Server) RestoreInBackground(eng *Engine, cfg *config.Config) {
	s.srv.RestoreInBackground(func() map[string]int {
		corpus, notice := autoLoad(eng, cfg)
		s.srv.AddNotice(notice)
		return corpus
	})
}

// SetToolCallback sets a callback invoked once per completed tool call, with the
// tool name, the absolute repo path the call operated on, whether it succeeded,
// its response size and any snapshot detail — everything the value model needs
// that cannot be recovered from a call count afterwards.
//
// It fires for every tool registered on the server, including any added after
// construction.
func (s *Server) SetToolCallback(cb func(status.ToolCall)) {
	s.srv.SetToolCallback(cb)
}

// SeedCorpus publishes the corpus of a graph restored from disk, so queries are
// priced against it before this process takes a snapshot of its own. Pass the map
// returned by AutoLoadSnapshot, and call it before Run.
func (s *Server) SeedCorpus(byRepo map[string]int) {
	s.srv.SeedCorpus(byRepo)
}

// MCP returns the underlying MCP server. It is the handle the end-to-end tests use
// to connect an in-memory transport and drive this server as a real client would,
// and to register a test-only tool against the same server and engine.
func (s *Server) MCP() *mcp.Server {
	return s.srv.MCPServer()
}

func PlanEngineFactory(cfg *config.Config) plan.EngineFactory {
	return func() (plan.Generator, error) {
		eng, err := engine.New(cfg)
		if err != nil {
			return nil, err
		}
		registerOSSPlugins(eng, cfg)
		wrapped := &Engine{eng: eng}
		wrapped.SetPersistCache(false)
		return wrapped, nil
	}
}

// Options controls bootstrap behavior.
type Options struct {
	// ConfigPath is the path to the YAML config file. Default: "mcp-arch.yaml".
	ConfigPath string
}

// defaultConfigName is the config file every command looks for when none is named.
const defaultConfigName = "mcp-arch.yaml"

// ResolveConfig loads the effective configuration and returns it alongside a
// one-line description of WHERE it came from, for the caller to print.
//
// The description is not decoration. A config governs which extractors run and
// which paths are ignored, so a run against the wrong config does not fail — it
// quietly analyses something other than what was asked for. The case that made
// this necessary: a config predating the Rust extractor, sitting next to a
// `go build` output, disabled Rust for every repository that binary was ever
// pointed at, from any directory, with no warning and no mention of Rust in the
// log. Naming the resolved path on every command converts that from a silent
// wrong answer into an obvious one.
//
// Lookup order: the given path (or mcp-arch.yaml) relative to the working
// directory, then — only for an unpacked bundle, see bundledConfigDir — a copy
// beside the executable. Built-in defaults when neither exists.
//
// A config that EXISTS but cannot be used is an error, not a fallback. The two
// cases look similar and are not: a missing mcp-arch.yaml means "no preferences,
// use the defaults", while an unparseable one — or one naming an output.dir that
// cannot be honoured — means the user configured something and it is not in force.
// Falling back there substitutes `repo: "."`, so a typo makes enola analyse the
// working directory and present the result as an answer about the repository the
// config named. The CLI already learned this once, for an explicitly-named path
// that does not exist (see the default case in cmd/enola/main.go); this is the same
// rule for a file that is present and wrong.
func ResolveConfig(cfgPath string) (*config.Config, string, error) {
	if cfgPath == "" {
		cfgPath = defaultConfigName
	}

	cfg, err := config.Load(cfgPath)
	if err == nil {
		return cfg, "enola: using config " + cfg.SourcePath, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return nil, "", err
	}

	if !filepath.IsAbs(cfgPath) {
		if exeDir, ok := bundledConfigDir(); ok {
			bundled, bErr := config.Load(filepath.Join(exeDir, cfgPath))
			if bErr == nil {
				wd, _ := os.Getwd()
				return bundled, fmt.Sprintf("enola: using config %s (found next to the enola binary, not in %s)",
					bundled.SourcePath, wd), nil
			}
			if !errors.Is(bErr, fs.ErrNotExist) {
				return nil, "", bErr
			}
		}
	}

	wd, _ := os.Getwd()
	return config.Default(), fmt.Sprintf("enola: no %s in %s, using built-in defaults", cfgPath, wd), nil
}

// bundledConfigDir returns the executable's directory when a config sitting there
// should be honoured, and false otherwise.
//
// The fallback is defensible for a distribution unpacked as a unit — binary and
// config shipped together, run from anywhere. It is indefensible for an INSTALLED
// binary: a config beside enola on PATH governs every invocation from every
// directory that has no config of its own, which is most of them, and the user has
// no reason to connect the two. Being on PATH is what separates the cases, so an
// exe directory that is a PATH entry is refused.
func bundledConfigDir() (string, bool) {
	exePath, err := os.Executable()
	if err != nil {
		return "", false
	}
	// Resolve symlinks: a Homebrew-style /usr/local/bin/enola -> ../Cellar/... link
	// is an installed binary, and its real directory is where a bundled config would
	// live. Best-effort — an unresolvable link falls back to the literal path.
	if resolved, rErr := filepath.EvalSymlinks(exePath); rErr == nil {
		exePath = resolved
	}
	exeDir := filepath.Clean(filepath.Dir(exePath))

	for _, entry := range filepath.SplitList(os.Getenv("PATH")) {
		if entry == "" {
			continue
		}
		if abs, aErr := filepath.Abs(entry); aErr == nil {
			entry = abs
		}
		if filepath.Clean(entry) == exeDir {
			return "", false
		}
	}
	return exeDir, true
}

// NewEngine creates an Engine with every built-in plugin registered. Use the
// returned Engine's methods to add further plugins before starting the server or
// generating snapshots.
func NewEngine(opts Options) (*Engine, *config.Config, error) {
	cfg, note, err := ResolveConfig(opts.ConfigPath)
	if err != nil {
		return nil, nil, err
	}
	fmt.Fprintln(os.Stderr, note)
	if notice := clientspec.UnsupportedNotice(cfg.Clients); notice != "" {
		fmt.Fprint(os.Stderr, "warning: "+notice)
	}

	eng, err := NewEngineFromConfig(cfg)
	if err != nil {
		return nil, nil, err
	}
	return eng, cfg, nil
}

// NewEngineFromConfig creates an Engine with all OSS plugins registered from a config
// already resolved, for a caller that adjusts one (a folder of repositories indexed as a
// cluster keeps every other setting in force).
func NewEngineFromConfig(cfg *config.Config) (*Engine, error) {
	eng, err := engine.New(cfg)
	if err != nil {
		return nil, fmt.Errorf("failed to create engine: %w", err)
	}
	registerOSSPlugins(eng, cfg)
	return &Engine{eng: eng}, nil
}

// RecordHistory wires the architecture history to an engine: every snapshot the engine
// writes is appended as a revision, unless the config turns recording off. The engine
// knows nothing about the history; this adapter is the whole connection, which is why
// it sits in the composition root. Exported for the tests that build a bare engine and
// still need a history to assert on.
func RecordHistory(eng *engine.Engine, cfg *config.Config) {
	if !cfg.HistoryEnabled() {
		return
	}
	recorder := history.NewRecorder(history.RecorderOptions{
		Dir:          cfg.History.Dir,
		Blobs:        cfg.HistoryBlobsEnabled(),
		WorkingKeep:  cfg.History.WorkingKeep,
		RevisionKeep: cfg.History.RevisionKeep,
		BlobKeep:     cfg.History.BlobKeep,
	})
	eng.SetSnapshotRecorder(func(rec engine.SnapshotRecord) {
		recorder.Record(history.Record{
			RepoPath:    rec.RepoPath,
			Meta:        rec.Meta,
			Snapshot:    rec.Snapshot,
			FactsPath:   rec.FactsPath,
			PreviousDir: rec.PreviousDir,
			Members:     rec.Members,
			Parents:     rec.Parents,
			Repos: func() []pkghistory.RepoRef {
				states := rec.Repos()
				if len(states) == 0 {
					return nil
				}
				refs := make([]pkghistory.RepoRef, 0, len(states))
				for _, st := range states {
					refs = append(refs, pkghistory.RepoRef{Label: st.Label, Commit: st.Commit, Dirty: st.Dirty, Identity: st.Identity})
				}
				return refs
			},
		})
	})
}

func registerOSSPlugins(eng *engine.Engine, cfg *config.Config) {
	RecordHistory(eng, cfg)

	// Register all OSS extractors
	eng.RegisterExtractor(cppextractor.New())
	eng.RegisterExtractor(asyncapiextractor.New())
	eng.RegisterExtractor(dotnetextractor.New())
	eng.RegisterExtractor(goextractor.New())
	eng.RegisterExtractor(manifestextractor.New())
	eng.RegisterExtractor(mdintent.New())
	eng.RegisterExtractor(grpcextractor.New())
	eng.RegisterExtractor(hclextractor.New())
	eng.RegisterExtractor(ansibleextractor.New())
	eng.RegisterExtractor(k8sextractor.New())
	eng.RegisterExtractor(helmextractor.New())
	eng.RegisterExtractor(javaextractor.New())
	eng.RegisterExtractor(kotlinextractor.New())
	eng.RegisterExtractor(openapiextractor.New())
	eng.RegisterExtractor(phpextractor.New())
	eng.RegisterExtractor(pythonextractor.New())
	eng.RegisterExtractor(tsextractor.New())
	eng.RegisterExtractor(swiftextractor.New())
	eng.RegisterExtractor(rubyextractor.New())
	eng.RegisterExtractor(rustextractor.New())
	eng.RegisterExtractor(scalaextractor.New())
	eng.RegisterExtractor(dartextractor.New())
	eng.RegisterExtractor(vespaextractor.New())
	eng.RegisterExtractor(dbtextractor.New())
	eng.RegisterExtractor(lookmlextractor.New())
	eng.RegisterExtractor(avroextractor.New())
	eng.RegisterExtractor(regoextractor.New())

	// Resolve the linking vocabulary once and hand it to everything that matches under
	// it, so the signals and the unmatched-route binder cannot disagree about what
	// counts as a generic path. An invalid overlay is reported and the defaults used;
	// the same fallback the engine applies, kept here so it is visible at wiring time.
	linkVocab, err := cfg.LinkingVocab()
	if err != nil {
		clilog.Warnf("[bootstrap] invalid linking vocabulary, using defaults: %v", err)
		linkVocab = vocab.Default()
	}

	// Register all OSS binders. Stage() decides when each runs relative to cross-repo
	// linking, and a binder reading a stage-mate's output declares it
	// (plugin.OrderedBinder), so the order here is presentation only — see plugin.Binder.
	eng.RegisterBinder(clientseam.New())
	eng.RegisterBinder(grpcclientfqn.New())
	eng.RegisterBinder(emberresolver.New())
	eng.RegisterBinder(grpcimpl.New())
	eng.RegisterBinder(httphandler.New())
	eng.RegisterBinder(mixinowner.New())
	eng.RegisterBinder(inheritedcalls.New())
	eng.RegisterBinder(storedfuncs.New())
	eng.RegisterBinder(kmpswift.New())
	eng.RegisterBinder(jvmforeign.New())
	eng.RegisterBinder(uniffi.New())
	eng.RegisterBinder(swiftc.New())
	eng.RegisterBinder(swiftmetal.New())
	eng.RegisterBinder(storageclients.New())
	eng.RegisterBinder(frameworkroots.New())
	eng.RegisterBinder(moduleedges.New())
	eng.RegisterBinder(workloadsource.New())
	eng.RegisterBinder(releaseaddresses.New())
	eng.RegisterBinder(deployedcode.New())
	eng.RegisterBinder(workflowsteps.New())
	eng.RegisterBinder(stimulusresolver.New())
	eng.RegisterBinder(vendoredspecs.New())
	eng.RegisterBinder(openapiimpl.New())
	eng.RegisterBinder(generatedclients.New())
	eng.RegisterBinder(generatedreach.New())
	eng.RegisterBinder(messagingcontract.New())
	eng.RegisterBinder(topiccalls.New())
	eng.RegisterBinder(warehouselineage.New())
	eng.RegisterBinder(unmatchedroutes.New(linkVocab))
	eng.RegisterBinder(testexercises.New(linkVocab))
	eng.RegisterBinder(importaliases.New())
	eng.RegisterBinder(pythonimports.New())
	eng.RegisterBinder(pythonimports.NewInherited())

	// Register all OSS cross-repo signals. Phase() decides when each runs, so the
	// order here is presentation only — see plugin.CrossRepoSignal.
	eng.RegisterCrossRepoSignal(httpsignal.New(linkVocab))
	eng.RegisterCrossRepoSignal(importsignal.New())
	eng.RegisterCrossRepoSignal(kafkasignal.New(linkVocab))
	eng.RegisterCrossRepoSignal(graphqlsignal.New())
	eng.RegisterCrossRepoSignal(deploymentsignal.New())
	eng.RegisterCrossRepoSignal(workflowsignal.New())
	eng.RegisterCrossRepoSignal(sharedcodesignal.New(linkVocab))

	// Register all OSS explainers
	eng.RegisterExplainer(cycles.New())
	eng.RegisterExplainer(layers.New())
	eng.RegisterExplainer(crossrepoexp.New())
	eng.RegisterExplainer(coverage.New())
	eng.RegisterExplainer(unusedroutes.New())
	eng.RegisterExplainer(domain.New())
	eng.RegisterExplainer(queryloops.New())
	eng.RegisterExplainer(deadmethods.New())
	eng.RegisterExplainer(entrypoints.New())
	eng.RegisterExplainer(messagingcoverage.New())
	eng.RegisterExplainer(godclass.New())
	eng.RegisterExplainer(hotspots.New())
	eng.RegisterExplainer(depth.New())
	eng.RegisterExplainer(surface.New())
	eng.RegisterExplainer(complexity.New())
	eng.RegisterExplainer(intentcheck.New())
	eng.RegisterExplainer(constraints.New())
	eng.RegisterExplainer(vendoredcandidates.New())
	eng.RegisterExplainer(importclosure.New())
	eng.RegisterExplainer(metrics.NewExplainer())
	eng.RegisterExplainer(orphans.NewExplainer())
	eng.RegisterExplainer(perf.NewExplainer())
	eng.RegisterExplainer(packwerkexp.New())
	eng.RegisterExplainer(finalinherit.New())

	// Register all OSS renderers
	eng.RegisterRenderer(llmcontext.New(cfg.Output.MaxContextTokens))
	eng.RegisterRenderer(flowsjson.New())
	eng.RegisterRenderer(docsjsonl.New())
	eng.RegisterRenderer(signatures.New())
}

// NewServer creates an MCP server wired to the given Engine.
func NewServer(eng *Engine, cfg *config.Config) (*Server, error) {
	srv, err := server.New(eng.eng, cfg)
	if err != nil {
		return nil, err
	}
	srv.SetPlanEngineFactory(PlanEngineFactory(cfg))
	// The three analyzers that own a tool as well as an explainer. They register on
	// the server's own MCP server, so its value middleware observes their calls like
	// any other tool's and prices them once; a plugin reporting its own calls could
	// forget to, or remember twice. Each takes the accessor rather than a store,
	// because a handler must read whatever the latest snapshot published. Wired here,
	// beside their explainers, so the server does not have to know which analyzers
	// the binary carries.
	metrics.Register(srv.MCPServer(), eng.eng.Store)
	orphans.Register(srv.MCPServer(), eng.eng.Store)
	perf.Register(srv.MCPServer(), eng.eng.Store)
	// A server's parent is the agent session it serves, and it outlives an MCP
	// restart; its receipts are keyed by it so a restart restores this session's graph.
	eng.eng.SetSessionClient(os.Getppid())
	srv.SetReloader(func() map[string]int {
		corpus, notice := autoLoad(eng, cfg)
		srv.AddNotice(notice)
		return corpus
	})
	// The one place the soft memory limit is worth announcing. ConfigureRuntime is
	// silent (see its doc) because a working default is not news on every CLI
	// invocation — but a server is long-lived, holds whole graphs in memory, and its
	// log is what somebody reads after it was OOM-killed. Logged here rather than in
	// internal/server so it cannot depend on which binary started the server, and
	// because internal/server cannot reach this package.
	log.Printf("[runtime] %s", MemoryLimitLine())
	return &Server{srv: srv}, nil
}

// ServeOptions configure a served instance; see NewServedServer.
type ServeOptions struct {
	// Roots are the directories every path a call names or reaches must lie in.
	Roots []string
	// MaxConcurrent caps tool calls running at once; zero means the CPU count.
	MaxConcurrent int
	// CallTimeout cancels a tool call that runs longer; zero means no limit.
	CallTimeout time.Duration
	// MemoryBudget is the estimated memory the graphs held for sessions may take
	// before the least recently used one is unloaded; zero means no budget.
	MemoryBudget int64
	// Restore names the repositories this instance serves, fixed: their graph is
	// restored from disk at start, every session is served it, the tools that would
	// index are left out, and it is reloaded when its artifacts on disk change. Each
	// must lie inside Roots. Empty, consumers index what they ask about.
	Restore []string
	// ReloadInterval is how often a fixed instance looks for newer artifacts; zero
	// means 5 seconds.
	ReloadInterval time.Duration
	// OnPhase is told when the instance has loaded, reloaded, built, restored or
	// unloaded a graph; nil is told nothing. MarkMemPhase reports each to the memory
	// instrument.
	OnPhase func(phase string, factCount int)
}

// HTTPOptions configure the transport of a served instance.
type HTTPOptions struct {
	// Tokens are the accepted bearer tokens. At least one is required.
	Tokens []string
	// SessionTimeout closes a session idle this long; zero means 30 minutes.
	SessionTimeout time.Duration
}

// ServedPool is a served instance: every MCP session is served by a server and engine
// of its own, and graphs are shared between sessions through the pool.
type ServedPool struct {
	pool *server.Pool
}

// NewServedPool creates a served instance for consumers over Streamable HTTP. A
// session's server differs from NewServer's in what it leaves out as much as in what
// it adds: no agent session (receipts and pins are not keyed to the server's parent,
// which is a shell or a service manager, not an agent), no reload from the
// machine-wide receipt (that tracks the agent's workspace, not this server's), and
// the confinement, allowlist and limits of opts. It returns the resolved roots for
// the caller to report. Repositories in opts.Restore are loaded into the pool in the
// background.
func NewServedPool(ctx context.Context, cfg *config.Config, opts ServeOptions) (*ServedPool, []string, error) {
	roots, err := server.NewRoots(opts.Roots)
	if err != nil {
		return nil, nil, err
	}
	var unread int
	for _, p := range opts.Restore {
		if err := roots.Confine(p); err != nil {
			// A graph handed over as its directory is read from that directory, so it
			// can be served where its repositories are not checked out, or not under
			// a root. Only the tools that quote source come up short for those, and
			// they still cannot read outside the roots.
			if cfg.Output.GraphDir != "" {
				unread++
				continue
			}
			return nil, nil, err
		}
	}
	if unread > 0 {
		log.Printf("[serve] %d of the graph's %d repositories are not checked out under a root: the graph answers for them, source excerpts do not", unread, len(opts.Restore))
	}
	// One drift memo for every session: proving a pooled graph current for a second
	// session then stats the files the first one already hashed.
	drift := engine.NewDriftMemo()
	build := func(sc server.ServeConfig) (*server.Server, error) {
		eng, err := NewEngineFromConfig(cfg)
		if err != nil {
			return nil, err
		}
		eng.eng.UseDriftMemo(drift)
		srv, err := server.NewServed(eng.eng, cfg, sc)
		if err != nil {
			return nil, err
		}
		srv.SetPlanEngineFactory(PlanEngineFactory(cfg))
		metrics.Register(srv.MCPServer(), eng.eng.Store)
		orphans.Register(srv.MCPServer(), eng.eng.Store)
		perf.Register(srv.MCPServer(), eng.eng.Store)
		return srv, nil
	}
	restore := func(eng *engine.Engine, repoPaths []string) error {
		return RestoreSnapshot(&Engine{eng: eng}, repoPaths)
	}
	pool, err := server.NewPool(server.ServeConfig{
		Roots:          roots,
		MaxConcurrent:  opts.MaxConcurrent,
		CallTimeout:    opts.CallTimeout,
		MemoryBudget:   opts.MemoryBudget,
		ReloadInterval: opts.ReloadInterval,
		OnPhase:        opts.OnPhase,
	}, build, restore, cfg.GraphOutputDir)
	if err != nil {
		return nil, nil, err
	}
	log.Printf("[runtime] %s", MemoryLimitLine())
	if len(opts.Restore) > 0 {
		if err := pool.ServeFixed(ctx, opts.Restore); err != nil {
			return nil, nil, err
		}
	}
	return &ServedPool{pool: pool}, roots, nil
}

// PoolStats is what a served instance holds.
type PoolStats = server.PoolStats

// Stats reports what the pool holds now.
func (p *ServedPool) Stats() PoolStats { return p.pool.Stats() }

// HTTPHandler returns the authenticated Streamable HTTP handler RunHTTP serves, for a
// caller that runs its own listener, or a test.
func (p *ServedPool) HTTPHandler(o HTTPOptions) (http.Handler, error) {
	return p.pool.HTTPHandler(o.internal())
}

// RunHTTP serves the instance over Streamable HTTP on ln until ctx is cancelled.
func (p *ServedPool) RunHTTP(ctx context.Context, ln net.Listener, o HTTPOptions) error {
	return p.pool.RunHTTP(ctx, ln, o.internal())
}

func (o HTTPOptions) internal() server.HTTPConfig {
	return server.HTTPConfig{Tokens: o.Tokens, SessionTimeout: o.SessionTimeout}
}

// GraphStateFunc returns a callback reporting what this engine currently holds,
// for status.Tracker.SetGraphFunc. It is what lets a user with several servers
// running tell them apart — each instance record then names the repos, snapshot
// and fact counts of its own process rather than of whichever one wrote last.
//
// The callback is invoked on every status write, so it only reads the published
// (immutable) snapshot bundle and never blocks on IO.
func GraphStateFunc(eng *Engine) status.GraphFunc {
	return func() status.GraphState {
		g := status.GraphState{PrimaryRepo: eng.ActiveRepo()}

		snap := eng.Snapshot()
		if snap != nil {
			g.SnapshotID = snap.Meta.SnapshotID
			if t, err := time.Parse(time.RFC3339, snap.Meta.GeneratedAt); err == nil {
				g.SnapshotAt = t
			}
			g.FactCount = snap.Meta.FactCount
			g.InsightCount = snap.Meta.InsightCount
		}

		store := eng.Store()
		repos := eng.RepoPaths()
		if len(repos) == 0 && snap != nil && snap.Meta.RepoPath != "" {
			// Single-repo graph: RepoPaths stays empty until a repo is appended.
			repos = map[string]string{snap.Meta.Label(): snap.Meta.RepoPath}
		}
		for label, path := range repos {
			r := status.InstanceRepo{Label: label, Path: path}
			if store != nil {
				r.FactCount = store.CountByRepo(label)
			}
			g.Repos = append(g.Repos, r)
		}
		sort.Slice(g.Repos, func(i, j int) bool { return g.Repos[i].Label < g.Repos[j].Label })
		return g
	}
}

// AutoLoadSnapshot restores an existing snapshot from disk if available, so queries
// (and the analyzers) work immediately after a restart WITHOUT a
// generate_snapshot call.
//
// It prefers a graph registry listing every repo in the graph and their paths, so
// a restart restores the WHOLE multi-repo graph — not just cfg.Repo — with no
// extractor runs. Three registries exist and are tried in order:
//
//  1. ~/.enola/graphs/sessions/<workspace>.<client>.json — the receipt of the graph
//     THIS agent session held, when the engine knows its session (SetSessionClient).
//  2. ~/.enola/graphs/<workspace>.json — the receipt for THIS workspace (cfg.Repo).
//  3. ~/.enola/receipt.json — the machine-wide receipt, describing whichever
//     server generated a snapshot last.
//
// The session file comes first because several agent sessions started in one
// directory share a workspace, and the workspace file holds whichever of them
// snapshotted last. The workspace file comes before the shared one because a user
// typically runs several servers at once, one per agent terminal: reading the shared
// file would restore a sibling terminal's repo set into this process. The shared file
// remains the fallback for graphs snapshotted before the workspace receipt existed.
// Failing all three, it falls back to a single-repo restore of cfg.Repo. Either way it restores facts +
// insights + the snapshot meta (incl. generated_at, which the freshness check
// needs), unlike the old facts-only load.
//
// It publishes a fresh bundle via engine.RestoreFromDir. This is safe ONLY because
// it runs single-threaded at startup, before the MCP server begins serving tool
// calls — no reader can observe a half-built store. Callers must keep it strictly
// before Server.Run.
// It returns the parsed-source size of each restored repo, keyed by absolute
// path, or nil when nothing was restored. That map comes from the SAME receipt
// the facts came from, which is the point of returning it rather than letting the
// caller resolve one independently: the two could otherwise disagree, and a
// server would size its graph by a repo set it is not actually holding. Pass it
// to Server.SeedCorpus so queries are priced against the restored graph without
// waiting for a snapshot this process did not need to take.
func AutoLoadSnapshot(eng *Engine, cfg *config.Config) map[string]int {
	corpus, _ := autoLoad(eng, cfg)
	return corpus
}

// autoLoad is AutoLoadSnapshot plus the notice a server owes its agent when the
// graph it restored belongs to another agent session that is still running: that
// graph was chosen for a different conversation, and nothing else would tell this
// one. Empty when the graph is this session's own, or its writer has ended.
func autoLoad(eng *Engine, cfg *config.Config) (map[string]int, string) {
	client := eng.eng.SessionClient()
	pruneEndedSessions(cfg.Repo, client)

	// Preferred path: the graph this session itself held before a restart.
	if client > 0 {
		if gr, err := engine.LoadSessionReceipt(cfg.Repo, client); err == nil && len(gr.Repos) > 0 {
			if restoreFromGlobalReceipt(eng, cfg, gr) {
				return corpusFromReceipt(gr), ""
			}
			log.Printf("[bootstrap] session receipt present but multi-repo restore incomplete; trying the workspace receipt")
		}
	}

	// Next: this workspace's own graph.
	if gr, err := engine.LoadWorkspaceReceipt(cfg.Repo); err == nil && len(gr.Repos) > 0 {
		if restoreFromGlobalReceipt(eng, cfg, gr) {
			return corpusFromReceipt(gr), siblingNotice(gr, client)
		}
		log.Printf("[bootstrap] workspace receipt present but multi-repo restore incomplete; trying the machine-wide receipt")
	}

	// Fallback: the machine-wide registry — but only when it actually describes
	// this workspace. It is written by every server on the machine, so adopting it
	// blindly would restore a graph another agent terminal snapshotted, which is
	// the cross-talk the workspace receipt above exists to prevent.
	if gr, err := engine.LoadGlobalReceipt(); err == nil && len(gr.Repos) > 0 && receiptCovers(gr, cfg.Repo) {
		if restoreFromGlobalReceipt(eng, cfg, gr) {
			return corpusFromReceipt(gr), siblingNotice(gr, client)
		}
		log.Printf("[bootstrap] global receipt present but multi-repo restore incomplete; falling back to single-repo")
	}

	// Fallback: single-repo restore of cfg.Repo.
	repoPath, err := filepath.Abs(cfg.Repo)
	if err != nil {
		return nil, ""
	}
	dir := cfg.OutputDirFor(repoPath)
	if _, err := os.Stat(filepath.Join(dir, "facts.jsonl")); err != nil {
		return nil, "" // nothing on disk; start empty
	}
	// A folder of repositories restores through its workspace receipt above, as the
	// multi-repo graph it is. A snapshot of it as ONE repository is what the session
	// hooks once left there by accident: every repository the user has, 9M facts and a
	// 6 GB facts.jsonl, loaded before the server read stdin, so a quit did not end it.
	if workspace.IsFolderOfRepos(repoPath) {
		log.Printf("[bootstrap] not restoring %s: it is a folder of repositories, and its snapshot there indexes them all as one", dir)
		return nil, ""
	}
	// The label from the snapshot on disk, not from the directory it sits in. The map
	// below is what repo-scoped queries and fact counts are keyed by, so guessing it
	// from the path restores a graph whose facts nothing can find — silently, as an
	// empty result rather than an error.
	label := restoredLabel(dir, repoPath)
	if err := restoreWhole(eng, dir, map[string]string{label: repoPath}, label); err != nil {
		clilog.Warnf("[bootstrap] warning: failed to restore snapshot from %s: %v", dir, err)
		return nil, ""
	}
	log.Printf("[bootstrap] restored single-repo snapshot for %s", label)

	// No graph receipt on this path, so read the size from the snapshot we just
	// restored — it carries the same measurement.
	if snap := eng.Snapshot(); snap != nil && snap.Meta.SourceBytes > 0 {
		return map[string]int{repoPath: int(snap.Meta.SourceBytes / charsPerToken)}, ""
	}
	return nil, ""
}

// siblingNotice says, once, that the restored graph is another running session's.
// Empty when this session wrote it, when its writer is unknown (a receipt from before
// writers were recorded) or was a CLI run, or when that session has ended: adopting
// the graph of a finished session is resuming the workspace, not cross-talk.
func siblingNotice(gr *facts.GraphReceipt, client int) string {
	if gr.Writer == nil || gr.Writer.ClientPID <= 0 || gr.Writer.ClientPID == client || !status.ProcessAlive(gr.Writer.ClientPID) {
		return ""
	}
	return fmt.Sprintf("Restored the latest graph for this workspace (%s), snapshotted by another running agent session at %s. "+
		"If this session works on different code, call generate_snapshot to load it.", gr.RepoLabels(6), gr.GeneratedAt)
}

// pruneEndedSessions removes the session receipts of agent sessions that are no longer
// running, keeping this one's. They only ever answer a restart of their own session.
func pruneEndedSessions(repo string, client int) {
	receipts, err := engine.SessionReceipts(repo)
	if err != nil {
		return
	}
	for pid, path := range receipts {
		if pid != client && !status.ProcessAlive(pid) {
			_ = os.Remove(path)
		}
	}
}

// LoadDashboardSnapshot restores exactly the scope selected by the dashboard
// command. An explicit multi-repository config restores its graph; an ordinary
// repository launch reads only that repository's own snapshot and never adopts
// an accumulated MCP workspace graph by surprise.
func LoadDashboardSnapshot(eng *Engine, cfg *config.Config) bool {
	if len(cfg.Repos) > 1 {
		repos, err := cfg.RepoPaths()
		if err != nil || len(repos) == 0 {
			return false
		}
		dir := cfg.GraphOutputDir(repos)
		paths, err := memberLabels(dir, repos, cfg.OutputDirFor)
		if err != nil {
			return false
		}
		return eng.RestoreFromDir(dir, paths, "") == nil
	}
	repoPath, err := filepath.Abs(cfg.Repo)
	if err != nil {
		return false
	}
	dir := cfg.OutputDirFor(repoPath)
	label := restoredLabel(dir, repoPath)
	if err := eng.RestoreFromDir(dir, map[string]string{label: repoPath}, label); err != nil {
		return false
	}
	return true
}

// RestoreSnapshot loads the on-disk snapshot under its recorded labels, refusing one without readable insights.
func RestoreSnapshot(eng *Engine, repoPaths []string) error {
	if len(repoPaths) == 0 {
		return errors.New("no repository to restore")
	}
	dir := eng.GraphDir(repoPaths)
	raw, err := os.ReadFile(filepath.Join(dir, "insights.json"))
	if err != nil {
		return fmt.Errorf("reading insights from %s: %w", dir, err)
	}
	var insights []facts.Insight
	if err := json.Unmarshal(raw, &insights); err != nil {
		return fmt.Errorf("reading insights from %s: %w", dir, err)
	}

	paths, err := memberLabels(dir, repoPaths, eng.OutputDir)
	if err != nil {
		return err
	}
	single := ""
	if len(repoPaths) == 1 {
		single = restoredLabel(dir, repoPaths[0])
	}
	return eng.RestoreFromDir(dir, paths, single)
}

// restoredLabel reads the repo label recorded in a snapshot directory, falling back to
// the checkout directory name when the snapshot predates the recorded label — which is
// exactly what labelled the facts in that older snapshot.
// memberLabels maps each repository of the graph in dir to the label its facts carry.
// A cluster's directory records them in members.json; a member absent there (a graph
// written by an older enola, into each member) is labelled from its own output dir.
func memberLabels(dir string, repoPaths []string, outputDirFor func(string) string) (map[string]string, error) {
	recorded, _ := engine.ReadMembersMeta(dir)
	paths := make(map[string]string, len(repoPaths))
	for _, repoPath := range repoPaths {
		label := ""
		if abs, err := filepath.Abs(repoPath); err == nil {
			if m, ok := recorded[abs]; ok {
				label = m.RepoLabel
			}
		}
		if label == "" {
			label = restoredLabel(outputDirFor(repoPath), repoPath)
		}
		if other, taken := paths[label]; taken {
			return nil, fmt.Errorf("%s and %s are both labelled %q", other, repoPath, label)
		}
		paths[label] = repoPath
	}
	return paths, nil
}

// RestoreStoredSnapshot restores the graph in dir, a snapshot output directory read on
// its own: kept by a consumer apart from the repositories, or read where they are no
// longer checked out. No repository is read and nothing is generated. Labels and paths
// come from the snapshot's own meta and members.json when it has them; facts.jsonl
// alone is enough, since every fact carries its repository label.
func RestoreStoredSnapshot(eng *Engine, dir string) error {
	paths := map[string]string{}
	recorded, _ := engine.ReadMembersMeta(dir)
	for abs, m := range recorded {
		if m.RepoLabel != "" {
			paths[m.RepoLabel] = abs
		}
	}
	single := ""
	if len(recorded) <= 1 {
		if data, err := os.ReadFile(filepath.Join(dir, "snapshot.meta.json")); err == nil {
			var meta facts.SnapshotMeta
			if json.Unmarshal(data, &meta) == nil && meta.RepoLabel != "" {
				single = meta.RepoLabel
				paths[single] = meta.RepoPath
			}
		}
	}
	return eng.RestoreFromDir(dir, paths, single)
}

func restoredLabel(dir, repoPath string) string {
	data, err := os.ReadFile(filepath.Join(dir, "snapshot.meta.json"))
	if err != nil {
		return filepath.Base(repoPath)
	}
	var meta facts.SnapshotMeta
	if err := json.Unmarshal(data, &meta); err != nil || meta.RepoLabel == "" {
		return filepath.Base(repoPath)
	}
	return meta.RepoLabel
}

// charsPerToken converts source bytes to tokens, matching the heuristic used
// throughout the engine and the value model.
const charsPerToken = 4

// corpusFromReceipt projects a graph receipt into the corpus map the server
// prices queries with. Repos whose size was never recorded (a receipt written
// before the field existed) are omitted rather than entered as zero, so a partial
// receipt under-reports instead of claiming a repo has no source.
func corpusFromReceipt(gr *facts.GraphReceipt) map[string]int {
	out := make(map[string]int, len(gr.Repos))
	for _, r := range gr.Repos {
		if r.SourceBytes > 0 && r.Path != "" {
			out[r.Path] = int(r.SourceBytes / charsPerToken)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// receiptCovers reports whether a graph receipt includes the given workspace
// repo, i.e. whether restoring it would give this server its OWN graph. Paths are
// compared canonically (absolute, symlinks resolved) because a receipt records
// the path as the writing server resolved it.
func receiptCovers(gr *facts.GraphReceipt, repo string) bool {
	want, err := filepath.Abs(repo)
	if err != nil {
		return false
	}
	if resolved, err := filepath.EvalSymlinks(want); err == nil {
		want = resolved
	}
	for _, r := range gr.Repos {
		got := r.Path
		if resolved, err := filepath.EvalSymlinks(got); err == nil {
			got = resolved
		}
		if got == want {
			return true
		}
	}
	return false
}

// restoreFromGlobalReceipt reloads the complete multi-repo graph named by the
// global receipt. In append/multi-repo mode WriteArtifacts writes the ENTIRE
// in-memory store to each repo's .enola, so the most-recently-generated repo dir
// holds every repo's facts; that dir is loaded once (facts are already tagged with
// their repo labels). Returns false if it cannot find a complete snapshot dir, so
// the caller can fall back. repoPaths comes from the receipt so multi-repo file
// resolution works after restore.
func restoreFromGlobalReceipt(eng *Engine, cfg *config.Config, gr *facts.GraphReceipt) bool {
	repoPaths := make(map[string]string, len(gr.Repos))
	for _, r := range gr.Repos {
		if r.Path != "" {
			repoPaths[r.Label] = r.Path
		}
	}
	if len(repoPaths) == 0 {
		return false
	}

	completeDir, ok := graphDirOf(gr, cfg)
	if !ok {
		return false
	}

	// Single-repo graph: the file may be untagged, so pass its label; a genuine
	// multi-repo file is already tagged and SetRepoRange leaves it untouched.
	singleLabel := ""
	if len(repoPaths) == 1 {
		for l := range repoPaths {
			singleLabel = l
		}
	}

	if err := restoreWhole(eng, completeDir, repoPaths, singleLabel); err != nil {
		clilog.Warnf("[bootstrap] warning: multi-repo restore from %s failed: %v", completeDir, err)
		return false
	}
	if got := eng.Store().Count(); gr.FactCount > 0 && got != gr.FactCount {
		log.Printf("[bootstrap] note: restored %d facts but global receipt records %d (partial restore from %s)", got, gr.FactCount, completeDir)
	}
	log.Printf("[bootstrap] restored graph of %d repo(s) from %s", len(repoPaths), completeDir)
	return true
}

// restoreWhole restores the graph in dir for a process that holds none yet. When a
// write is publishing the next graph while dir is read, the graph before it, rotated
// into previous/ a moment earlier and whole, is restored instead: a server starting
// mid-write answers from the last complete graph rather than from nothing.
func restoreWhole(eng *Engine, dir string, repoPaths map[string]string, label string) error {
	err := eng.RestoreFromDir(dir, repoPaths, label)
	if !errors.Is(err, engine.ErrGraphChanging) {
		return err
	}
	prev := filepath.Join(dir, engine.PreviousSubdir)
	log.Printf("[bootstrap] %s is being replaced by a newer write; restoring the graph before it from %s", dir, prev)
	return eng.RestoreFromDir(prev, repoPaths, label)
}

// graphDirOf is the directory holding the graph a receipt describes. A cluster's is
// its own directory: the one the receipt recorded, else the one this config gives the
// same members. Failing both, the member directory with the newest snapshot, where an
// older enola wrote a cluster's union.
//
// A cluster whose members are not all on disk is not restored: its directory outlives
// the checkouts it describes, and a graph of repositories that are gone answers about
// files nothing can open.
func graphDirOf(gr *facts.GraphReceipt, cfg *config.Config) (string, bool) {
	if len(gr.Repos) > 1 {
		paths := make([]string, 0, len(gr.Repos))
		for _, r := range gr.Repos {
			if r.Path == "" {
				continue
			}
			if _, err := os.Stat(r.Path); err != nil {
				return "", false
			}
			paths = append(paths, r.Path)
		}
		for _, dir := range []string{gr.GraphDir, cfg.GraphOutputDir(paths)} {
			if dir == "" {
				continue
			}
			if _, err := os.Stat(filepath.Join(dir, "facts.jsonl")); err == nil {
				return dir, true
			}
		}
	}
	return newestSnapshotDir(gr.Repos, cfg.OutputDirFor)
}

// newestSnapshotDir picks the repo snapshot directory with the newest generated_at
// among the graph's repos — the one whose facts.jsonl holds the complete store.
// Returns false when no repo dir has a readable snapshot timestamp.
func newestSnapshotDir(repos []facts.GraphRepoEntry, outputDirFor func(string) string) (string, bool) {
	var bestDir string
	var bestTS time.Time
	found := false
	for _, r := range repos {
		if r.Path == "" {
			continue
		}
		dir := outputDirFor(r.Path)
		ts, ok := snapshotGeneratedAt(dir)
		if !ok {
			continue
		}
		if !found || ts.After(bestTS) {
			bestTS, bestDir, found = ts, dir, true
		}
	}
	return bestDir, found
}

// snapshotGeneratedAt reads the generated_at timestamp from a snapshot dir,
// preferring snapshot.meta.json and falling back to receipt.json.
func snapshotGeneratedAt(dir string) (time.Time, bool) {
	for _, name := range []string{"snapshot.meta.json", "receipt.json"} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			continue
		}
		var m struct {
			GeneratedAt string `json:"generated_at"`
		}
		if err := json.Unmarshal(data, &m); err != nil || m.GeneratedAt == "" {
			continue
		}
		if t, err := time.Parse(time.RFC3339, m.GeneratedAt); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

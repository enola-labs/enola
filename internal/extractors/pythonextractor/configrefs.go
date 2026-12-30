package pythonextractor

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/enola-labs/enola/internal/extractors/sqltables"
	"github.com/enola-labs/enola/internal/facts"
	"github.com/enola-labs/enola/internal/parallel"
	"gopkg.in/yaml.v3"
)

var configuredPythonPath = regexp.MustCompile(`^[A-Za-z_][A-Za-z_0-9]*(\.[A-Za-z_][A-Za-z_0-9]*)*$`)

func isPythonConfigFile(file string) bool {
	switch strings.ToLower(filepath.Ext(file)) {
	case ".yaml", ".yml", ".ini", ".cfg":
		return true
	}
	base := filepath.Base(file)
	return base == "Dockerfile" || strings.HasPrefix(base, "Dockerfile.")
}

// Configuration may belong to another extractor, but still affects Python refs.
func (e *PythonExtractor) AffectsKey(file string) bool {
	return isPythonConfigFile(file) || filepath.Base(file) == "pyproject.toml"
}

// configuredPythonSymbol accepts a whole import path, not prose containing one.
// Factory notation (pkg.module:factory) denotes the same symbol as dotted notation.
func configuredPythonSymbol(value string) string {
	parts := strings.Split(value, ":")
	if len(parts) == 2 && configuredPythonPath.MatchString(parts[0]) && configuredPythonPath.MatchString(parts[1]) {
		return parts[0] + "." + parts[1]
	}
	if len(parts) == 1 && strings.Contains(value, ".") && configuredPythonPath.MatchString(value) {
		return value
	}
	return ""
}

// Configuration references carry no production symbols or coupling. Require an
// actual symbol in the snapshot: arbitrary dotted values, prose and external
// packages must not hide unrelated dead functions through short-name matching.
// classAliases are the module-level `Alias = Class` names of the repository (see
// pySymbolIndex.classAliases): a handler naming an alias links the class it binds.
// imported is moduleImports, read before the import bindings it needs were dropped.
// A handler a contract's topic reaches gets its `subscribes` edge in ff itself, and a
// contract's only handler the tables the contract declares.
func extractConfiguredPythonRefs(ctx context.Context, repoPath string, files, pyFiles []string, ff []facts.Fact, classAliases map[string]string, imported map[string]map[string]string) []facts.Fact {
	modules := make(map[string]bool, len(pyFiles))
	for _, file := range pyFiles {
		modules[strings.TrimSuffix(file, ".py")] = true
	}
	layout := readLayout(files)
	fileIdx := buildSuffixIndex(modules, layout)
	roots := importableRoots(modules, layout)
	reexports := buildReexportIndex(ff, layout)
	reexports.byModule = imported
	symbols := make(map[string]bool)
	symbolAt := make(map[string]int)
	packages := make(map[string]bool)
	for i, f := range ff {
		if f.Kind == facts.KindModule {
			packages[f.Name] = true
		}
		if f.Kind == facts.KindSymbol {
			if !symbols[f.Name] {
				symbolAt[f.Name] = i
			}
			symbols[f.Name] = true
		}
	}
	var configFiles []string
	for _, file := range files {
		if isPythonConfigFile(file) {
			configFiles = append(configFiles, file)
		}
	}
	parsed := parallel.MapFiles(ctx, configFiles, func(file string) configFile {
		src, err := os.ReadFile(filepath.Join(repoPath, file))
		if err != nil {
			return configFile{}
		}
		return readConfigFile(file, src)
	})
	declarers := contractDeclarers(configFiles, parsed)
	aliases := aliasNames(classAliases)
	byDir := contractsByDirectory(configFiles, parsed)
	perFile := make([][]facts.Relation, len(configFiles))
	stepRecords := make([][]map[string]any, len(configFiles))
	handlerRecords := make([][]map[string]any, len(configFiles))
	for i, file := range configFiles {
		seen := make(map[string]bool)
		var rels []facts.Relation
		for _, value := range parsed[i].values {
			path := configuredPythonSymbol(value)
			if path == "" {
				continue
			}
			target, keep := resolveDottedTarget(path, fileIdx, roots, fileDir(file), reexports, symbols)
			if !keep || !symbols[target] {
				// A Lambda Docker CMD commonly uses a sibling module: app.handler.
				dot := strings.LastIndexByte(path, '.')
				localModule := filepath.Join(fileDir(file), strings.ReplaceAll(path[:dot], ".", "/"))
				local := filepath.ToSlash(localModule) + path[dot:]
				if !symbols[local] {
					continue
				}
				target = local
			}
			if !seen[target] {
				seen[target] = true
				rels = append(rels, facts.Relation{Kind: facts.RelCalls, Target: target})
			}
		}
		// A handler declared by separate keys names its class only as the pair; the
		// value walk above sees each half alone and links neither.
		for _, h := range parsed[i].handlers {
			record := handlerRecord(h, func(path string) string {
				target, keep := resolveDottedTarget(path, fileIdx, roots, fileDir(file), reexports, symbols)
				if keep && symbols[target] {
					return target
				}
				// The module may only import the class from the one that declares it.
				if declared := reexports.follow(target, symbols); keep && symbols[declared] && !assignedInModule(repoPath, target) {
					return declared
				}
				// An alias is no symbol, so it is looked up as one more name, and only
				// a hit is followed to the class it binds.
				if len(aliases) == 0 {
					return ""
				}
				if alias, keep := resolveDottedTarget(path, fileIdx, roots, fileDir(file), reexports, aliases); keep {
					if class := classAliases[alias]; class != "" && symbols[class] {
						return class
					}
				}
				return ""
			})
			handlerRecords[i] = append(handlerRecords[i], record)
			target, _ := record["target"].(string)
			if target != "" && !seen[target] {
				seen[target] = true
				rels = append(rels, facts.Relation{Kind: facts.RelCalls, Target: target})
			}
		}
		for _, step := range parsed[i].steps {
			candidates := declarers[step.node]
			record := workflowStepRecord(step, file, candidates)
			if hints := directoryHints(byDir[step.node], step.node); len(hints) > 0 {
				record[workflowStepDirectoryHints] = hints
			}
			stepRecords[i] = append(stepRecords[i], record)
			if record[workflowStepResolution] != workflowStepResolved {
				continue
			}
			target := candidates[0]
			if seen[target] {
				continue
			}
			seen[target] = true
			rels = append(rels, facts.Relation{Kind: facts.RelDependsOn, Target: target})
		}
		perFile[i] = rels
	}
	var out []facts.Fact
	for i, file := range configFiles {
		topics, topicRels := parsed[i].topics.topicFacts(file, packages)
		perFile[i] = append(perFile[i], topicRels...)
		for _, topic := range parsed[i].topics.subscribes {
			for _, target := range parsed[i].topics.receivers(topic.name, handlerRecords[i]) {
				handler := &ff[symbolAt[target]]
				if !handler.HasRelation(facts.RelSubscribes, topic.name) {
					handler.Relations = append(handler.Relations, facts.Relation{Kind: facts.RelSubscribes, Target: topic.name})
				}
			}
		}
		out = append(out, topics...)
		only := parsed[i].topics.onlyHandler(handlerRecords[i])
		for _, table := range parsed[i].tables {
			out = append(out, table.fact(file, packages))
			if only != "" {
				sqltables.LinkTable(&ff[symbolAt[only]], table.name, table.reads, table.writes, packages)
			}
		}
		if len(perFile[i]) == 0 && parsed[i].contract == "" {
			continue
		}
		// A node contract is a node of its own even when it names no code and nothing
		// runs it: the name it declares is what a step in this repository or another
		// one runs it by, and a workflow is one even when none of its steps resolves.
		props := map[string]any{"language": "python", "reference_source": "configuration"}
		if parsed[i].contract != "" {
			props[propContractName] = parsed[i].contract
		}
		if len(stepRecords[i]) > 0 {
			props[propWorkflowSteps] = stepRecords[i]
		}
		if len(handlerRecords[i]) > 0 {
			props[propHandlerRefs] = handlerRecords[i]
		}
		ref := facts.Fact{Kind: facts.KindFileRef, Name: file, File: file, Line: 1,
			Props: props, Relations: perFile[i]}
		for _, table := range parsed[i].tables {
			sqltables.LinkTable(&ref, table.name, table.reads, table.writes, packages)
		}
		out = append(out, ref)
	}
	return out
}

// configFile is what one configuration file contributes: the values that may name
// Python entry points and, for a node contract, the name it declares and the
// workflow steps that run other contracts by name.
type configFile struct {
	values   []string
	contract string
	steps    []workflowStep
	handlers []handlerRef
	topics   contractTopics
	tables   []contractTable
}

// workflowStep is one execution_graph node naming the contract it runs.
type workflowStep struct {
	index int    // position in execution_graph.nodes
	line  int    // line of the step_config.node value
	id    string // node_id, when the step declares one
	node  string // step_config.node as written
}

// propWorkflowSteps records every step of a workflow, resolved or not. A step's
// target is a reference by the contract's schema, so a miss is a fact about the
// repository: no contract declares the name, several do, or the step runs the
// workflow itself. Relations alone cannot say which.
const (
	propContractName       = facts.PropContractName
	propHandlerRefs        = "handler_refs"
	propWorkflowSteps      = facts.PropWorkflowSteps
	workflowStepResolution = "resolution"
	workflowStepResolved   = "resolved"
	workflowStepUnresolved = "unresolved"
	workflowStepAmbiguous  = "ambiguous"
	workflowStepSelf       = "self"

	workflowStepDirectoryHints = "directory_hints"
)

// workflowStepRecord describes how one step resolved. candidates are every
// contract in the workflow's own repository declaring the step's name, sorted;
// unresolved means none there, which cannot tell a misspelling from a contract in
// another repository.
func workflowStepRecord(step workflowStep, file string, candidates []string) map[string]any {
	resolution := workflowStepUnresolved
	switch {
	case len(candidates) > 1:
		resolution = workflowStepAmbiguous
	case len(candidates) == 1 && candidates[0] == file:
		resolution = workflowStepSelf
	case len(candidates) == 1:
		resolution = workflowStepResolved
	}
	record := map[string]any{
		"index":                step.index,
		"line":                 step.line,
		"target":               step.node,
		workflowStepResolution: resolution,
		"candidates":           append([]string{}, candidates...),
	}
	if step.id != "" {
		record["step_id"] = step.id
	}
	return record
}

func readConfigFile(file string, src []byte) configFile {
	switch strings.ToLower(filepath.Ext(file)) {
	case ".yaml", ".yml":
		var root yaml.Node
		if yaml.Unmarshal(src, &root) != nil {
			return configFile{}
		}
		cf := contractNodeRefs(&root)
		cf.values = yamlStringValues(&root)
		return cf
	}
	return configFile{values: configuredPythonValues(file, src)}
}

// contractDeclarers maps the name each node contract declares to the files
// declaring it, sorted. A name with several files links nowhere: a step naming it
// could run any of them.
func contractDeclarers(files []string, parsed []configFile) map[string][]string {
	out := make(map[string][]string)
	for i, cf := range parsed {
		if cf.contract != "" {
			out[cf.contract] = append(out[cf.contract], files[i])
		}
	}
	for _, declared := range out {
		slices.Sort(declared)
	}
	return out
}

// declaredContract is a node contract and the name it declares.
type declaredContract struct {
	path, name string
}

// contractsByDirectory maps the name of the directory holding each node contract to
// the contracts there, sorted by path.
func contractsByDirectory(files []string, parsed []configFile) map[string][]declaredContract {
	out := make(map[string][]declaredContract)
	for i, cf := range parsed {
		if cf.contract != "" {
			dir := filepath.Base(fileDir(files[i]))
			out[dir] = append(out[dir], declaredContract{path: files[i], name: cf.contract})
		}
	}
	for _, list := range out {
		slices.SortFunc(list, func(a, b declaredContract) int { return strings.Compare(a.path, b.path) })
	}
	return out
}

// directoryHints names the contracts in a directory called exactly what a step runs
// that declare another name: the trace a rename leaves when the directory keeps the
// old name. A hint is for a reader. It is no candidate, so it never changes how the
// step resolves or what it links.
func directoryHints(inDir []declaredContract, target string) []map[string]any {
	var out []map[string]any
	for _, c := range inDir {
		if c.name != target {
			out = append(out, map[string]any{"path": c.path, "declares": c.name})
		}
	}
	return out
}

// contractNodeRefs reads a node contract: a document whose top level declares both
// `name` and `node_type`. It returns the declared name, the topics, the tables and, from
// workflow_coordination.workflow_definition.execution_graph.nodes, each step's
// step_config.node: the name of the contract that step runs. Only that path is read,
// so a `node:` value anywhere else names nothing. It also returns the handlers the
// contract declares by separate keys.
func contractNodeRefs(root *yaml.Node) configFile {
	doc := root
	if doc.Kind == yaml.DocumentNode && len(doc.Content) == 1 {
		doc = doc.Content[0]
	}
	name := yamlScalar(yamlKey(doc, "name"))
	if name == "" || yamlScalar(yamlKey(doc, "node_type")) == "" {
		return configFile{}
	}
	graph := doc
	for _, key := range []string{"workflow_coordination", "workflow_definition", "execution_graph", "nodes"} {
		graph = yamlKey(graph, key)
	}
	var steps []workflowStep
	if graph != nil && graph.Kind == yaml.SequenceNode {
		for i, step := range graph.Content {
			value := yamlKey(yamlKey(step, "step_config"), "node")
			if node := yamlScalar(value); node != "" {
				steps = append(steps, workflowStep{index: i, line: value.Line, id: yamlScalar(yamlKey(step, "node_id")), node: node})
			}
		}
	}
	handlers := contractHandlers(doc)
	return configFile{contract: name, steps: steps, handlers: handlers, topics: readContractTopics(doc, handlers), tables: readContractTables(doc)}
}

// handlerRef is a handler a node contract declares by separate keys of one
// mapping: module plus class, or module plus name.
type handlerRef struct {
	path   string // where the mapping is: handler, or handler_routing.handlers[i].handler
	line   int
	module string
	class  string // class, or name when class is absent
	name   string // name, only when class is written too and differs from it
}

// contractHandlers reads the handler mappings a node contract declares: the root
// `handler` and each `handler_routing.handlers[].handler`. A key is only ever paired
// with the other keys of its own mapping, and a mapping anywhere else
// (input_model: {module, class}) declares no handler.
func contractHandlers(doc *yaml.Node) []handlerRef {
	var out []handlerRef
	if ref, ok := handlerMapping(yamlKey(doc, "handler"), rootHandlerPath); ok {
		out = append(out, ref)
	}
	routes := yamlKey(yamlKey(doc, "handler_routing"), "handlers")
	if routes != nil && routes.Kind == yaml.SequenceNode {
		for i, entry := range routes.Content {
			if ref, ok := handlerMapping(yamlKey(entry, "handler"), routedHandlerPath(i)); ok {
				out = append(out, ref)
			}
		}
	}
	return out
}

// rootHandlerPath and routedHandlerPath are where a contract's handler mappings sit.
const rootHandlerPath = "handler"

func routedHandlerPath(i int) string {
	return "handler_routing.handlers[" + strconv.Itoa(i) + "].handler"
}

func handlerMapping(m *yaml.Node, path string) (handlerRef, bool) {
	if m == nil || m.Kind != yaml.MappingNode {
		return handlerRef{}, false
	}
	module, class, name := yamlScalar(yamlKey(m, "module")), yamlScalar(yamlKey(m, "class")), yamlScalar(yamlKey(m, "name"))
	if module == "" && class == "" && name == "" {
		return handlerRef{}, false
	}
	ref := handlerRef{path: path, line: m.Line, module: module, class: class}
	switch {
	case class == "":
		ref.class = name
	case name != "" && name != class:
		ref.name = name
	}
	return ref, true
}

// handlerRecord describes how one declared handler resolved. resolve returns the
// snapshot symbol a dotted path names, or "". Only module.class as a whole is
// looked up: a class with no module, or a module with no class, names nothing, and
// a mapping whose class and name disagree is ambiguous and links neither.
func handlerRecord(h handlerRef, resolve func(string) string) map[string]any {
	record := map[string]any{
		"path":   h.path,
		"line":   h.line,
		"module": h.module,
		"class":  h.class,
	}
	resolution := workflowStepUnresolved
	switch {
	case h.name != "":
		record["name"] = h.name
		resolution = workflowStepAmbiguous
	case h.module != "" && h.class != "" && configuredPythonPath.MatchString(h.module) && configuredPythonPath.MatchString(h.class):
		if target := resolve(h.module + "." + h.class); target != "" {
			record["target"] = target
			resolution = workflowStepResolved
		}
	}
	record[workflowStepResolution] = resolution
	return record
}

// assignedInModule reports whether the source of a target's module assigns the target's
// name, at any depth. An import of that name may then not be the last to bind it.
func assignedInModule(repoPath, target string) bool {
	dot := strings.LastIndexByte(target, '.')
	src, err := os.ReadFile(filepath.Join(repoPath, target[:dot]+".py"))
	if err != nil {
		return false // a package directory: what its __init__.py binds is read already
	}
	name := regexp.QuoteMeta(target[dot+1:])
	return regexp.MustCompile(`(?m)^[ \t]*(?:[\w, \t]*,[ \t]*)?` + name + `[ \t]*(?:,[\w, \t]*)?(?::[^=\n]+)?=[^=]`).Match(src)
}

func yamlKey(n *yaml.Node, key string) *yaml.Node {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i+1]
		}
	}
	return nil
}

func yamlScalar(n *yaml.Node) string {
	if n == nil || n.Kind != yaml.ScalarNode || n.Tag != "!!str" {
		return ""
	}
	return n.Value
}

func yamlStringValues(root *yaml.Node) []string {
	var values []string
	var walk func(*yaml.Node)
	walk = func(n *yaml.Node) {
		if n.Kind == yaml.ScalarNode && n.Tag == "!!str" {
			values = append(values, n.Value)
		}
		for i, child := range n.Content {
			if n.Kind == yaml.MappingNode && i%2 == 0 {
				continue // keys describe settings; only values name entry points
			}
			walk(child)
		}
	}
	walk(root)
	return values
}

func configuredPythonValues(file string, src []byte) []string {
	var values []string
	switch strings.ToLower(filepath.Ext(file)) {
	case ".yaml", ".yml":
		var root yaml.Node
		if yaml.Unmarshal(src, &root) != nil {
			return nil
		}
		values = yamlStringValues(&root)
	case ".ini", ".cfg":
		for _, line := range strings.Split(string(src), "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
				continue
			}
			if _, value, ok := strings.Cut(line, "="); ok {
				values = append(values, strings.TrimSpace(value))
			}
		}
	default:
		for _, line := range strings.Split(string(src), "\n") {
			instruction, value, ok := strings.Cut(strings.TrimSpace(line), " ")
			if !ok || (strings.ToUpper(instruction) != "CMD" && strings.ToUpper(instruction) != "ENTRYPOINT") {
				continue
			}
			var args []string
			if json.Unmarshal([]byte(strings.TrimSpace(value)), &args) == nil && len(args) == 1 {
				values = append(values, args[0])
			}
		}
	}
	return values
}

// aliasNames is the set of alias names, for resolving a dotted path against them.
func aliasNames(classAliases map[string]string) map[string]bool {
	out := make(map[string]bool, len(classAliases))
	for alias := range classAliases {
		out[alias] = true
	}
	return out
}

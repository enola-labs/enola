package pythonextractor

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"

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
func extractConfiguredPythonRefs(ctx context.Context, repoPath string, files, pyFiles []string, ff []facts.Fact) []facts.Fact {
	modules := make(map[string]bool, len(pyFiles))
	for _, file := range pyFiles {
		modules[strings.TrimSuffix(file, ".py")] = true
	}
	layout := readLayout(files)
	fileIdx := buildSuffixIndex(modules, layout)
	roots := importableRoots(modules, layout)
	reexports := buildReexportIndex(ff, layout)
	symbols := make(map[string]bool)
	for _, f := range ff {
		if f.Kind == facts.KindSymbol {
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
	contracts := contractsByName(configFiles, parsed)
	referenced := make(map[string]bool)
	perFile := make([][]facts.Relation, len(configFiles))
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
		for _, node := range parsed[i].steps {
			target, ok := contracts[node]
			if !ok || target == file || seen[target] {
				continue
			}
			seen[target] = true
			referenced[target] = true
			rels = append(rels, facts.Relation{Kind: facts.RelDependsOn, Target: target})
		}
		perFile[i] = rels
	}
	var out []facts.Fact
	for i, file := range configFiles {
		if len(perFile[i]) == 0 && !referenced[file] {
			continue
		}
		// A contract a workflow runs is a node of its own even when it names no code.
		out = append(out, facts.Fact{Kind: facts.KindFileRef, Name: file, File: file, Line: 1,
			Props: map[string]any{"language": "python", "reference_source": "configuration"}, Relations: perFile[i]})
	}
	return out
}

// configFile is what one configuration file contributes: the values that may name
// Python entry points and, for a node contract, the name it declares and the node
// names its workflow steps run.
type configFile struct {
	values   []string
	contract string
	steps    []string
}

func readConfigFile(file string, src []byte) configFile {
	switch strings.ToLower(filepath.Ext(file)) {
	case ".yaml", ".yml":
		var root yaml.Node
		if yaml.Unmarshal(src, &root) != nil {
			return configFile{}
		}
		name, steps := contractNodeRefs(&root)
		return configFile{values: yamlStringValues(&root), contract: name, steps: steps}
	}
	return configFile{values: configuredPythonValues(file, src)}
}

// contractsByName maps the name each node contract declares to its file. A name two
// contracts declare is left out: a step naming it could run either.
func contractsByName(files []string, parsed []configFile) map[string]string {
	out := make(map[string]string)
	dup := make(map[string]bool)
	for i, cf := range parsed {
		if cf.contract == "" {
			continue
		}
		if _, ok := out[cf.contract]; ok {
			dup[cf.contract] = true
			continue
		}
		out[cf.contract] = files[i]
	}
	for name := range dup {
		delete(out, name)
	}
	return out
}

// contractNodeRefs reads a node contract: a document whose top level declares both
// `name` and `node_type`. It returns the declared name and, from
// workflow_coordination.workflow_definition.execution_graph.nodes, each step's
// step_config.node: the name of the contract that step runs. Only that path is read,
// so a `node:` value anywhere else names nothing.
func contractNodeRefs(root *yaml.Node) (string, []string) {
	doc := root
	if doc.Kind == yaml.DocumentNode && len(doc.Content) == 1 {
		doc = doc.Content[0]
	}
	name := yamlScalar(yamlKey(doc, "name"))
	if name == "" || yamlScalar(yamlKey(doc, "node_type")) == "" {
		return "", nil
	}
	graph := doc
	for _, key := range []string{"workflow_coordination", "workflow_definition", "execution_graph", "nodes"} {
		graph = yamlKey(graph, key)
	}
	var steps []string
	if graph != nil && graph.Kind == yaml.SequenceNode {
		for _, step := range graph.Content {
			if node := yamlScalar(yamlKey(yamlKey(step, "step_config"), "node")); node != "" {
				steps = append(steps, node)
			}
		}
	}
	return name, steps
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

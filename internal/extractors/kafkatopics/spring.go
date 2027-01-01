package kafkatopics

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/enola-labs/enola/internal/extractors/jvmsrc"
)

// A topic given by a Spring property: `topics = "${orders.topic}"`, or a field or
// parameter with `@Value("${orders.topic}")`. The property is looked up in the
// configuration files of the module the code is in. One that files or profiles give
// different values names nothing, and one that none gives has the placeholder's default.
const (
	topicFromProperty = "property"
	topicFromDefault  = "property_default"
)

// HasPlaceholder says whether a text names a Spring property.
func HasPlaceholder(text string) bool { return strings.Contains(text, "${") }

// Properties are the values the Spring configuration of a repository gives, by module
// directory and key.
type Properties struct {
	repoPath string
	files    []string
	modules  map[string]map[string][]string
}

// NewProperties reads nothing yet: most repositories name no topic by a property.
func NewProperties(repoPath string, files []string) *Properties {
	return &Properties{repoPath: repoPath, files: files}
}

const mainSources = "src/main/"

// springModule is the directory of the build module a file under src/main belongs to.
func springModule(relFile string) (string, bool) {
	if i := strings.LastIndex("/"+relFile, "/"+mainSources); i >= 0 {
		return relFile[:i], true
	}
	return "", false
}

func (p *Properties) load() {
	p.modules = map[string]map[string][]string{}
	for _, relFile := range p.files {
		module, ok := springModule(relFile)
		if !ok || !jvmsrc.SpringConfigFile(relFile) || !strings.Contains(relFile[len(module):], mainSources+"resources/") {
			continue
		}
		src, err := os.ReadFile(filepath.Join(p.repoPath, filepath.FromSlash(relFile)))
		if err != nil {
			continue
		}
		values := p.modules[module]
		if values == nil {
			values = map[string][]string{}
			p.modules[module] = values
		}
		add := func(key, value string) {
			if !slices.Contains(values[key], value) {
				values[key] = append(values[key], value)
			}
		}
		if strings.HasSuffix(relFile, ".properties") {
			jvmsrc.EachProperty(string(src), add)
		} else {
			eachYAMLValue(src, add)
		}
	}
}

// eachYAMLValue visits the values of each document of a YAML file by their dotted keys.
func eachYAMLValue(src []byte, visit func(key, value string)) {
	var walk func(n *yaml.Node, key string)
	walk = func(n *yaml.Node, key string) {
		switch n.Kind {
		case yaml.ScalarNode:
			if key != "" {
				visit(key, n.Value)
			}
		case yaml.MappingNode:
			for i := 0; i+1 < len(n.Content); i += 2 {
				name := n.Content[i].Value
				if key != "" {
					name = key + "." + name
				}
				walk(n.Content[i+1], name)
			}
		case yaml.SequenceNode:
			for i, item := range n.Content {
				walk(item, key+"["+strconv.Itoa(i)+"]")
			}
		}
	}
	decoder := yaml.NewDecoder(bytes.NewReader(src))
	for {
		var doc yaml.Node
		if err := decoder.Decode(&doc); errors.Is(err, io.EOF) || err != nil {
			return
		}
		if len(doc.Content) > 0 {
			walk(doc.Content[0], "")
		}
	}
}

// maxPlaceholders bounds a value that leads back to itself.
const maxPlaceholders = 16

// Resolve replaces the placeholders of a text in relFile. from says where the text came
// from: the configuration, or the default of a placeholder that it does not set.
func (p *Properties) Resolve(text, relFile string) (resolved, from string, ok bool) {
	if p == nil {
		return "", "", false
	}
	if p.modules == nil {
		p.load()
	}
	module, _ := springModule(relFile)
	values, from := p.modules[module], topicFromProperty
	for range maxPlaceholders {
		start := strings.Index(text, "${")
		if start < 0 {
			return text, from, true
		}
		end := closing(text, start+2)
		if end < 0 {
			return "", "", false
		}
		key, fallback, hasDefault := strings.Cut(text[start+2:end], ":")
		var value string
		switch set := values[key]; {
		case len(set) == 1:
			value = set[0]
		case len(set) == 0 && hasDefault:
			value, from = fallback, topicFromDefault
		default:
			return "", "", false
		}
		text = text[:start] + value + text[end+1:]
	}
	return "", "", false
}

// closing is where the brace opened before from closes.
func closing(text string, from int) int {
	depth := 1
	for i := from; i < len(text); i++ {
		switch text[i] {
		case '{':
			depth++
		case '}':
			if depth--; depth == 0 {
				return i
			}
		}
	}
	return -1
}

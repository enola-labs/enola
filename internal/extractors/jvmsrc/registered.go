package jvmsrc

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/enola-labs/enola/internal/facts"
)

// Classes a framework instantiates by the fully qualified name a resource file
// lists. No code names them, so the file is their reference:
//
//   - META-INF/services/<interface>: the JDK ServiceLoader, a class per line.
//   - META-INF/dubbo[/internal]/<interface>: Dubbo SPI, `key=class` per line.
//   - META-INF/spring.factories and META-INF/spring/aot.factories: Spring's factory
//     files, properties whose values are comma-separated classes.
//   - META-INF/spring/<annotation>.imports: Spring Boot's auto-configurations, a
//     class per line.
//   - application[-<profile>] and bootstrap[-<profile>] .properties, .yml and .yaml:
//     Spring Boot's configuration, whose values can name a class Spring loads
//     (`spring.jpa.properties.hibernate.dialect: com.example.Dialect`). Only values
//     count: a key such as `logging.level.com.example.Service` names a logger.

// RegistrationFile reports whether a file registers classes by name. A Spring file in
// a test source set wires the tests' own context, and is not one.
func RegistrationFile(relFile string) bool {
	if strings.Contains(relFile, "META-INF/services/") || strings.Contains(relFile, "META-INF/dubbo/") {
		return true
	}
	return springRegistrationFile(relFile) && !isTestSource(relFile) && !facts.IsTestPath(relFile)
}

func springRegistrationFile(relFile string) bool {
	return springFactoriesFile(relFile) || SpringConfigFile(relFile) ||
		strings.Contains(relFile, "META-INF/spring/") && strings.HasSuffix(relFile, ".imports")
}

// SpringConfigFile reports whether a file is a Spring Boot configuration file:
// application or bootstrap, with or without a profile, as properties or YAML.
func SpringConfigFile(relFile string) bool {
	base := relFile[strings.LastIndexByte(relFile, '/')+1:]
	ext := filepath.Ext(base)
	switch ext {
	case ".properties", ".yml", ".yaml":
	default:
		return false
	}
	stem := strings.TrimSuffix(base, ext)
	for _, name := range []string{"application", "bootstrap"} {
		if stem == name || strings.HasPrefix(stem, name+"-") {
			return true
		}
	}
	return false
}

func springFactoriesFile(relFile string) bool {
	return strings.HasSuffix(relFile, "META-INF/spring.factories") ||
		strings.HasSuffix(relFile, "META-INF/spring/aot.factories")
}

// RegistrationRefs emits one KindFileRef per registration file among files, with a
// RelCalls edge to each class it lists that resolve names a fact of; resolve returns
// "" for a class the calling extractor does not declare.
func RegistrationRefs(repoPath string, files []string, language string, resolve func(fqn string) string) []facts.Fact {
	var out []facts.Fact
	for _, relFile := range files {
		if !RegistrationFile(relFile) {
			continue
		}
		src, err := os.ReadFile(filepath.Join(repoPath, filepath.FromSlash(relFile)))
		if err != nil {
			continue
		}
		var rels []facts.Relation
		seen := map[string]bool{}
		for _, fqn := range RegisteredClasses(relFile, src) {
			target := resolve(fqn)
			if target == "" || seen[target] {
				continue
			}
			seen[target] = true
			rels = append(rels, facts.Relation{Kind: facts.RelCalls, Target: target})
		}
		if len(rels) == 0 {
			continue
		}
		out = append(out, facts.Fact{
			Kind:      facts.KindFileRef,
			Name:      relFile,
			File:      relFile,
			Line:      1,
			Props:     map[string]any{"language": language},
			Relations: rels,
		})
	}
	return out
}

// ClassResolver returns the rule a registration file's class names resolve by, for an
// extractor that names a type "<dir>.<Type>": the longest declared package that leaves
// a class or interface all declares. It returns "" for a class not declared there.
func ClassResolver(packageDirs map[string][]string, all []facts.Fact) func(fqn string) string {
	types := make(map[string]bool)
	for i := range all {
		switch all[i].PropString("symbol_kind") {
		case facts.SymbolClass, facts.SymbolInterface:
			types[all[i].Name] = true
		}
	}
	return func(fqn string) string {
		for i := strings.LastIndexByte(fqn, '.'); i > 0; i = strings.LastIndexByte(fqn[:i], '.') {
			for _, dir := range packageDirs[fqn[:i]] {
				if name := dir + fqn[i:]; types[name] {
					return name
				}
			}
		}
		return ""
	}
}

// RegisteredClasses returns the class names a registration file lists, in order, each
// as source code writes it: the class loader's `Outer$Inner` is `Outer.Inner`.
func RegisteredClasses(relFile string, src []byte) []string {
	var out []string
	add := func(name string) {
		if name = strings.ReplaceAll(strings.TrimSpace(name), "$", "."); name != "" {
			out = append(out, name)
		}
	}
	if SpringConfigFile(relFile) {
		for _, value := range configValues(relFile, string(src)) {
			for _, item := range strings.Split(strings.Trim(value, "[] "), ",") {
				item = strings.Trim(strings.TrimSpace(item), `"'`)
				if fqn, ok := QualifiedClassName(item); ok {
					add(fqn)
				}
			}
		}
		return out
	}
	if springFactoriesFile(relFile) {
		for _, line := range propertyLines(string(src)) {
			// The key is the extension point, not a class the file registers.
			i := strings.IndexAny(line, "=:")
			if i < 0 {
				continue
			}
			for _, name := range strings.Split(line[i+1:], ",") {
				add(name)
			}
		}
		return out
	}
	for _, line := range strings.Split(string(src), "\n") {
		if i := strings.IndexByte(line, '#'); i >= 0 {
			line = line[:i] // a whole-line or a trailing comment
		}
		if i := strings.IndexByte(line, '='); i >= 0 {
			line = line[i+1:] // Dubbo's "key=class"
		}
		add(line)
	}
	return out
}

// configValues returns the values of a Spring configuration file: what follows the
// first `=` or `:` of a properties line, and what follows a YAML key's `: ` or a
// list item's `- `. Comments are dropped.
func configValues(relFile, src string) []string {
	var out []string
	if strings.HasSuffix(relFile, ".properties") {
		for _, line := range propertyLines(src) {
			if i := strings.IndexAny(line, "=:"); i >= 0 {
				out = append(out, strings.TrimSpace(line[i+1:]))
			}
		}
		return out
	}
	for _, line := range strings.Split(src, "\n") {
		if i := strings.Index(line, " #"); i >= 0 {
			line = line[:i]
		}
		line = strings.TrimSpace(line)
		switch {
		case line == "" || line[0] == '#':
		case strings.HasPrefix(line, "- "):
			out = append(out, strings.TrimSpace(line[2:]))
		default:
			if i := strings.Index(line, ": "); i >= 0 {
				out = append(out, strings.TrimSpace(line[i+2:]))
			}
		}
	}
	return out
}

// EachProperty visits the keys and values of a properties file.
func EachProperty(src string, visit func(key, value string)) {
	for _, line := range propertyLines(src) {
		if i := strings.IndexAny(line, "=:"); i > 0 {
			visit(strings.TrimSpace(line[:i]), strings.TrimSpace(line[i+1:]))
		}
	}
}

// propertyLines returns the logical lines of a properties file: comments and blank
// lines dropped, a line ending in a backslash joined with the next one. A comment
// does not continue, and a comment marker inside a continued value is part of it.
func propertyLines(src string) []string {
	var out []string
	var cur strings.Builder
	continued := false
	for _, line := range strings.Split(src, "\n") {
		line = strings.TrimSpace(line)
		if !continued && (line == "" || line[0] == '#' || line[0] == '!') {
			continue
		}
		continued = strings.HasSuffix(line, `\`)
		cur.WriteString(strings.TrimSuffix(line, `\`))
		if !continued {
			out = append(out, cur.String())
			cur.Reset()
		}
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

// QualifiedClassName returns the class a string literal's text could name, and
// whether it has the shape of a fully qualified name: a package in lower case, then
// a class or a path of nested classes (`a.b.Outer$Inner`), and nothing else.
func QualifiedClassName(text string) (string, bool) {
	segs := strings.FieldsFunc(text, func(r rune) bool { return r == '.' || r == '$' })
	if len(segs) < 2 || len(strings.Join(segs, ".")) != len(text) {
		return "", false
	}
	classes := 0
	for _, s := range segs {
		for i := 0; i < len(s); i++ {
			c := s[i]
			switch {
			case c == '_', c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', i > 0 && c >= '0' && c <= '9':
			default:
				return "", false
			}
		}
		if s[0] >= 'A' && s[0] <= 'Z' {
			classes++
		} else if classes > 0 {
			return "", false // a member after a class: `a.b.Type.member`
		}
	}
	if classes == 0 || classes == len(segs) {
		return "", false
	}
	return strings.Join(segs, "."), true
}

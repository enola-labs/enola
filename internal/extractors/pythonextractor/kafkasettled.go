package pythonextractor

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"

	sitter "github.com/enola-labs/enola/internal/treesitter"
	python "github.com/tree-sitter/tree-sitter-python/bindings/go"
)

// A name names a topic only when the repository binds it once. What a second assignment,
// a loop, `global` in a function or `names.TOPIC = ...` in another file leaves in it is
// not read, so such a name gives no topic.
//
// Only the files that declare a name some client call uses are looked at.
type settledNames struct {
	repoPath string
	files    map[string]*fileBindings
	// written are the keys of the constants another statement assigns as an attribute.
	written map[string]bool
}

// fileBindings are the names one file binds, at module level under "" and in each class
// body under the class's path.
type fileBindings struct {
	scopes map[string]*scopeBindings
	// instances are the module's names that hold an instance of a class of the file.
	instances map[string]string
}

type scopeBindings struct {
	names pyBindings
	// unset counts, per name, the assignments of an environment variable that states no
	// default. The one value beside them is then the default.
	unset map[string]int
}

var pyEnvNoDefault = regexp.MustCompile(`^(os\.)?(getenv\([^,]*\)|environ\.get\([^,]*\)|environ\[[^\]]*\])$`)

// trust says whether a constant holds the one value it is declared with, and what to mark
// that value with.
func (s *settledNames) trust(d constDef) (mark string, ok bool) {
	name, _ := strings.CutPrefix(d.key, strings.TrimSuffix(d.file, ".py")+".")
	if strings.HasPrefix(name, "\x00") || len(d.parts) > 0 && strings.HasPrefix(d.parts[0].lit, clientMark) {
		return "", true // a value of one function, or a client
	}
	if s.written[d.key] {
		return "", false
	}
	file := s.file(d.file)
	if file == nil {
		return "", false
	}
	class, scope := "", ""
	for part := range strings.SplitSeq(name, ".") {
		if scope = class; scope != "" && file.scopes[scope] == nil {
			scope = file.instances[scope]
		}
		b := file.scopes[scope]
		if b == nil {
			return "", false
		}
		if scope == "" && b.names.global[part] {
			return "", false
		}
		switch bound, unset := len(b.names.at[part]), b.unset[part]; {
		case bound == 1:
		case unset > 0 && bound == unset+1:
			mark = envDefaultMark
		default:
			return "", false
		}
		class = sqlMember(class, part)
	}
	return mark, true
}

func (s *settledNames) file(relFile string) *fileBindings {
	if b, ok := s.files[relFile]; ok {
		return b
	}
	s.files[relFile] = nil
	src, err := os.ReadFile(filepath.Join(s.repoPath, filepath.FromSlash(relFile)))
	if err != nil {
		return nil
	}
	parser := sitter.NewParser()
	defer parser.Close()
	if err := parser.SetLanguage(sitter.NewLanguage(python.Language())); err != nil {
		return nil
	}
	tree := parser.Parse(src, nil)
	defer tree.Close()
	b := &fileBindings{scopes: map[string]*scopeBindings{}, instances: map[string]string{}}
	b.scope(tree.RootNode(), src, "")
	s.files[relFile] = b
	return b
}

// scope reads a module or a class body, and the classes in it.
func (b *fileBindings) scope(body *sitter.Node, src []byte, class string) {
	in := &scopeBindings{names: pyModuleBindings(body, src), unset: map[string]int{}}
	b.scopes[class] = in
	var find func(n *sitter.Node)
	find = func(n *sitter.Node) {
		switch kindOf(n) {
		case "function_definition", "lambda":
			return
		case "class_definition":
			if inner := n.ChildByFieldName("body"); inner != nil {
				b.scope(inner, src, sqlMember(class, pyFuncName(n, src)))
			}
			return
		case "assignment":
			left, right := n.ChildByFieldName("left"), n.ChildByFieldName("right")
			if left == nil || right == nil || kindOf(left) != "identifier" {
				break
			}
			name := pyText(left, src)
			if pyEnvNoDefault.MatchString(pyText(right, src)) {
				in.unset[name]++
			}
			if fn := right.ChildByFieldName("function"); class == "" && kindOf(right) == "call" && fn != nil {
				b.instances[name] = pyText(fn, src)
			}
		}
		for i := range n.NamedChildCount() {
			find(n.NamedChild(i))
		}
	}
	find(body)
}

// assignedAttributes lists the keys of the constants a file assigns from outside their
// own body: `names.TOPIC = ...` on a module it imports, or `Topics.ORDERS = ...` on a class.
// It reads lines, not the tree, since every file of a repository is asked.
func assignedAttributes(src []byte, module string, imports map[string]string) []string {
	var out []string
	for line := range strings.Lines(string(src)) {
		line = strings.TrimLeft(line, " \t")
		end, dotted := 0, false
		for end < len(line) && (line[end] == '.' || line[end] == '_' || line[end]|0x20 >= 'a' && line[end]|0x20 <= 'z' || line[end] >= '0' && line[end] <= '9') {
			dotted = dotted || line[end] == '.'
			end++
		}
		if !dotted {
			continue
		}
		rest := strings.TrimLeft(line[end:], " \t")
		if !strings.HasPrefix(rest, "+=") && (!strings.HasPrefix(rest, "=") || strings.HasPrefix(rest, "==")) {
			continue
		}
		head, _, _ := strings.Cut(line[:end], ".")
		if _, imported := imports[head]; !imported && (head == "" || head[0] < 'A' || head[0] > 'Z') {
			continue
		}
		if key := constRefKey(line[:end], module, imports); key != "" {
			out = append(out, key)
		}
	}
	return out
}

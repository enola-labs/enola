package goextractor

import (
	"go/ast"
	"go/token"
	"slices"
	"strconv"
	"strings"

	"github.com/enola-labs/enola/internal/extractors/sqltext"
	"github.com/enola-labs/enola/internal/facts"
)

// extractStorage walks a Go file looking for SQL table references and S3 storage patterns.
//
// consts are the package's string constants (buildStringConsts): a query assembled
// with fmt.Sprintf or + from a constant naming its table is read as the text it builds.
//
// uses maps each function of the file, by its symbol name, to the tables the queries
// it holds name: a query written in its body, or held in a package-level constant or
// variable the body refers to. A query outside any function names no user.
func extractStorage(fset *token.FileSet, f *ast.File, relFile, pkgDir string, consts map[string]string) (result []facts.Fact, uses map[string][]string) {
	uses = map[string][]string{}
	// owner is the function, or the "\x00value\x00"-prefixed package-level constant or
	// variable, whose code is being read.
	owner := ""

	// One fact per table and operation in a file.
	seen := make(map[sqltext.Ref]bool)

	// Check for S3 imports
	hasS3Import := false
	for _, imp := range f.Imports {
		path := strings.Trim(imp.Path.Value, `"`)
		if strings.Contains(path, "aws-sdk-go") && strings.Contains(path, "/s3") {
			hasS3Import = true
			break
		}
	}

	// scan reads the tables one SQL text names, at line.
	scan := func(val string, line int) {
		for _, ref := range sqltext.Refs(val) {
			if owner != "" && !slices.Contains(uses[owner], ref.Table) {
				uses[owner] = append(uses[owner], ref.Table)
			}
			if seen[ref] {
				continue
			}
			seen[ref] = true
			kind := facts.StorageKindTableReference
			if ref.Defines() {
				kind = "table"
			}
			props := map[string]any{"storage_kind": kind, "operation": ref.Operation, "language": "go"}
			if ref.Schema != "" {
				props["schema"] = ref.Schema
			}
			result = append(result, facts.Fact{
				Kind:  facts.KindStorage,
				Name:  ref.Table,
				File:  relFile,
				Line:  line,
				Props: props,
				Relations: []facts.Relation{
					{Kind: facts.RelDeclares, Target: pkgDir},
				},
			})
		}
	}
	fmtName := importName(f, "fmt")

	visit := func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.CallExpr:
			if val, ok := sprintfQuery(node, fmtName, consts); ok {
				scan(val, fset.Position(node.Pos()).Line)
			}
		case *ast.BinaryExpr:
			// The outermost sum is read whole; the sums and literals inside it are
			// parts of the same text.
			if val, ok := concatQuery(node, consts); ok {
				scan(val, fset.Position(node.Pos()).Line)
				return false
			}
		case *ast.BasicLit:
			if node.Kind != token.STRING {
				return true
			}
			// Unquote the string literal
			val, err := strconv.Unquote(node.Value)
			if err != nil {
				// Try raw string (backtick) — already unquoted by removing backticks
				val = strings.Trim(node.Value, "`")
			}
			scan(val, fset.Position(node.Pos()).Line)

		case *ast.TypeSpec:
			// Detect S3 storage structs
			if !hasS3Import {
				return true
			}
			st, ok := node.Type.(*ast.StructType)
			if !ok || st.Fields == nil {
				return true
			}
			for _, field := range st.Fields.List {
				typeName := typeExprToString(field.Type)
				if strings.Contains(typeName, "s3.Client") || strings.Contains(typeName, "s3.S3") {
					result = append(result, facts.Fact{
						Kind: facts.KindStorage,
						Name: node.Name.Name,
						File: relFile,
						Line: fset.Position(node.Pos()).Line,
						Props: map[string]any{
							"storage_kind": "s3",
							"language":     "go",
						},
						Relations: []facts.Relation{
							{Kind: facts.RelDeclares, Target: pkgDir},
						},
					})
					break
				}
			}
		}
		return true
	}

	const valuePrefix = "\x00value\x00"
	var funcs []*ast.FuncDecl
	for _, decl := range f.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			funcs = append(funcs, d)
			owner = funcSymbolName(d, pkgDir)
			ast.Inspect(d, visit)
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok || len(vs.Values) != len(vs.Names) {
					owner = ""
					ast.Inspect(spec, visit)
					continue
				}
				for i, name := range vs.Names {
					owner = valuePrefix + name.Name
					ast.Inspect(vs.Values[i], visit)
				}
			}
		}
	}

	// A function referring to a package-level value that holds a query uses its
	// tables. Only values of this file are known here; a query held in another file of
	// the package is read there and has no user.
	for _, fn := range funcs {
		if fn.Body == nil {
			continue
		}
		name := funcSymbolName(fn, pkgDir)
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok {
				for _, table := range uses[valuePrefix+id.Name] {
					if !slices.Contains(uses[name], table) {
						uses[name] = append(uses[name], table)
					}
				}
			}
			return true
		})
	}
	for k := range uses {
		if strings.HasPrefix(k, valuePrefix) {
			delete(uses, k)
		}
	}
	return result, uses
}

// funcSymbolName is the name extractFunc gives a function's symbol.
func funcSymbolName(fn *ast.FuncDecl, pkgDir string) string {
	name := fn.Name.Name
	if fn.Recv != nil && len(fn.Recv.List) > 0 {
		name = typeExprToString(fn.Recv.List[0].Type) + "." + name
	}
	return pkgDir + "." + name
}

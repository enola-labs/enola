package docslint

import (
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
	"github.com/enola-labs/enola/internal/flows"
	"github.com/enola-labs/enola/internal/locate"
	"github.com/enola-labs/enola/internal/renderers/docsjsonl"
	"github.com/enola-labs/enola/internal/renderers/signatures"
	"github.com/enola-labs/enola/internal/touched"
)

// schemaTable binds one field table of a schema doc to the struct that writes it.
type schemaTable struct {
	Doc string
	// Section is the heading over the table. Empty means the table under the page
	// title, before any other heading.
	Section string
	Value   any
	// OwnOnly leaves out the fields of embedded structs, for a table whose prose says
	// it extends another object ("A Ref, plus:").
	OwnOnly bool
}

// schemaTables are the outputs docs/schema/README.md calls the published contract
// whose field tables no other test holds to the code. facts.md and receipt.md are
// held by internal/facts/wireformat_test.go.
var schemaTables = []schemaTable{
	{Doc: "flows.md", Section: "Document object", Value: flows.Document{}},
	{Doc: "flows.md", Section: "Flow object", Value: flows.Flow{}},
	{Doc: "flows.md", Section: "Ref object", Value: flows.Ref{}},
	{Doc: "flows.md", Section: "Metrics object", Value: flows.Metrics{}},
	{Doc: "flows.md", Section: "Stage object", Value: flows.Stage{}, OwnOnly: true},
	{Doc: "docs.md", Section: "Line object", Value: docsjsonl.Line{}},
	{Doc: "signatures.md", Section: "Line object", Value: signatures.Line{}},
	{Doc: "touched.md", Value: touched.Result{}},
	{Doc: "touched.md", Section: "Commit", Value: touched.Commit{}},
	{Doc: "touched.md", Section: "Ranked callable", Value: touched.Ranked{}},
	{Doc: "locate.md", Section: "Symbol", Value: locate.Symbol{}},
	{Doc: "unparsed.md", Section: "Line object", Value: facts.UnparsedFile{}},
}

// TestSchemaDocs_FieldTablesMatchTheStructs checks each documented field table against
// the JSON tags of the struct behind it, both ways: a field the code writes that the
// table leaves out, and a row the code no longer writes.
func TestSchemaDocs_FieldTablesMatchTheStructs(t *testing.T) {
	for _, st := range schemaTables {
		name := st.Doc + " " + st.Section
		if st.Section == "" {
			name = st.Doc + " (top)"
		}
		t.Run(name, func(t *testing.T) {
			doc := readSchemaDoc(t, st.Doc)
			documented := tableFields(t, doc, st.Section)
			written := jsonFields(reflect.TypeOf(st.Value), st.OwnOnly)
			for _, f := range written {
				if !slices.Contains(documented, f) {
					t.Errorf("docs/schema/%s: %T writes %q, and the %q table does not document it",
						st.Doc, st.Value, f, st.Section)
				}
			}
			for _, f := range documented {
				if !slices.Contains(written, f) {
					t.Errorf("docs/schema/%s: the %q table documents %q, and %T does not write it",
						st.Doc, st.Section, f, st.Value)
				}
			}
		})
	}
}

// TestSchemaDocs_FlowModulesInline checks the one nested object flows.md documents in
// the Type cell instead of a table of its own: modules[] as `{name, symbols}`.
func TestSchemaDocs_FlowModulesInline(t *testing.T) {
	doc := readSchemaDoc(t, "flows.md")
	want := "{" + strings.Join(jsonFields(reflect.TypeOf(flows.ModuleShare{}), false), ", ") + "}"
	for _, row := range sectionRows(t, doc, "Flow object") {
		if rowNames(row)[0] == "modules" {
			if !strings.Contains(row, want) {
				t.Errorf("docs/schema/flows.md: the `modules` row should give its type as `%s`:\n%s", want, row)
			}
			return
		}
	}
	t.Fatal("docs/schema/flows.md: the Flow object table has no `modules` row")
}

func readSchemaDoc(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "docs", "schema", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

var headingLine = regexp.MustCompile(`^#{1,6} `)

// sectionRows returns the table rows whose first cell names a field, between the
// heading named section and the next heading. An empty section means the rows under
// the page title. A section that is not there fails, so a renamed heading cannot turn
// the check into one over nothing.
func sectionRows(t *testing.T, doc, section string) []string {
	t.Helper()
	var rows []string
	in, found := false, false
	for _, line := range strings.Split(doc, "\n") {
		if headingLine.MatchString(line) {
			title := strings.TrimSpace(strings.TrimLeft(line, "#"))
			level := len(line) - len(strings.TrimLeft(line, "#"))
			switch {
			case section == "" && level == 1:
				in, found = true, true
			case section != "" && level == 2 && title == section:
				in, found = true, true
			default:
				in = false
			}
			continue
		}
		if in && strings.HasPrefix(line, "| `") {
			rows = append(rows, line)
		}
	}
	if !found {
		t.Fatalf("no heading %q", section)
	}
	if len(rows) == 0 {
		t.Fatalf("no field table under %q", section)
	}
	return rows
}

// rowNames returns the backticked names of a row's first cell: `name`, `symbol_kind`
// documents two fields of one type.
func rowNames(row string) []string {
	cell := strings.SplitN(strings.TrimPrefix(row, "|"), "|", 2)[0]
	var names []string
	for _, part := range strings.Split(cell, ",") {
		if n := strings.Trim(strings.TrimSpace(part), "`"); n != "" {
			names = append(names, n)
		}
	}
	return names
}

func tableFields(t *testing.T, doc, section string) []string {
	t.Helper()
	var names []string
	for _, row := range sectionRows(t, doc, section) {
		names = append(names, rowNames(row)...)
	}
	return names
}

// jsonFields returns the JSON names of typ's fields, in declaration order, with the
// fields of embedded structs inlined as encoding/json inlines them unless ownOnly.
func jsonFields(typ reflect.Type, ownOnly bool) []string {
	var names []string
	for i := range typ.NumField() {
		f := typ.Field(i)
		tag, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if f.Anonymous && tag == "" {
			if !ownOnly {
				names = append(names, jsonFields(f.Type, false)...)
			}
			continue
		}
		if !f.IsExported() || tag == "-" {
			continue
		}
		if tag == "" {
			tag = f.Name
		}
		names = append(names, tag)
	}
	return names
}

package tsextractor

import (
	"reflect"
	"sort"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

func TestPageScriptSrcResolvesToTheRepositoryFile(t *testing.T) {
	idx := newScriptFileIndex(map[string]bool{
		"pkg/dashboard/assets/dashboard.js": true,
		"web/static/js/app.js":              true,
		"web/templates/site.js":             true,
		"a/util.js":                         true,
		"b/util.js":                         true,
	})
	for _, tc := range []struct{ page, src, want string }{
		// Root-absolute: served from a tree above the page.
		{"pkg/dashboard/page.html.tmpl", "/assets/dashboard.js", "pkg/dashboard/assets/dashboard.js"},
		{"pkg/dashboard/page.html.tmpl", "/assets/dashboard.js?v=3", "pkg/dashboard/assets/dashboard.js"},
		{"web/templates/index.html", "/static/js/app.js", "web/static/js/app.js"},
		// Relative to the page.
		{"web/templates/index.html", "site.js", "web/templates/site.js"},
		{"web/templates/index.html", "../static/js/app.js", "web/static/js/app.js"},
		// One file anywhere ends in the src.
		{"other/page.html", "/js/app.js", "web/static/js/app.js"},
		// Two files end in it: nothing is guessed.
		{"other/page.html", "/util.js", ""},
		// Not a file of this repository.
		{"web/templates/index.html", "https://cdn.example.com/app.js", ""},
		{"web/templates/index.html", "//cdn.example.com/app.js", ""},
		{"web/templates/index.html", "/missing.js", ""},
		// Template code where the path should be.
		{"web/templates/index.html", "{{ url_for('static', filename='js/app.js') }}", ""},
		{"web/templates/index.html", "<%= asset_path('app.js') %>", ""},
	} {
		if got := idx.resolve(tc.page, tc.src); got != tc.want {
			t.Errorf("resolve(%q, %q) = %q, want %q", tc.page, tc.src, got, tc.want)
		}
	}
}

func TestPageLoadsOnlyClassicScripts(t *testing.T) {
	idx := newScriptFileIndex(map[string]bool{"web/a.js": true, "web/b.js": true, "web/m.js": true})
	src := []byte(`<html><head>
<script src="a.js"></script>
<script type="module" src="m.js"></script>
<script type="text/javascript" src="b.js"></script>
<script>function inline() {}</script>
</head></html>`)
	got := pageClassicScripts(src, "web/index.html", idx)
	want := []pageScript{{File: "web/a.js", Line: 2}, {File: "web/b.js", Line: 4}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("pageClassicScripts = %+v, want %+v", got, want)
	}
}

// pageCalls returns the call targets of the file_ref a page carries.
func pageCalls(ff []facts.Fact, page string) []string {
	var out []string
	for _, f := range ff {
		if f.Kind == facts.KindFileRef && f.Name == page {
			for _, r := range f.Relations {
				if r.Kind == facts.RelCalls {
					out = append(out, r.Target)
				}
			}
		}
	}
	sort.Strings(out)
	return out
}

func TestEventHandlerInATemplateCallsTheGlobalOfTheScriptItLoads(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"pkg/dashboard/assets/dashboard.js": `function openModal(id) {}
function focusModule(id) {}
function filterModules(q) {}
const toggle = () => {}
class Panel { show() {} }
function helper() { openModal('x') }`,
		"pkg/dashboard/page.html.tmpl": `<html><body>
{{if .Insights}}<button onclick="openModal('insights-modal')">Review</button>{{end}}
<tbody>{{range .Nodes}}<tr><td><button onclick="focusModule('{{.ID}}')">{{.Name}}</button></td></tr>{{end}}</tbody>
<input onchange='window.toggle(this.value)'>
<button onclick="new Panel().show()">p</button>
<button onclick="obj.filterModules()">member of something else</button>
<button onclick="alert('filterModules()')">a string</button>
<script src="/assets/dashboard.js"></script>
</body></html>`,
	}, false)
	got := pageCalls(ff, "pkg/dashboard/page.html.tmpl")
	want := []string{
		"pkg/dashboard/assets.Panel",
		"pkg/dashboard/assets.focusModule",
		"pkg/dashboard/assets.openModal",
		"pkg/dashboard/assets.toggle",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("page calls = %v, want %v", got, want)
	}
}

func TestEventHandlerResolvesOnlyToAScriptThePageLoadsAsClassic(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"web/a.js":     `function save() {}`,
		"web/lib/b.js": `function save() {}` + "\n" + `function load() {}`,
		"web/mod.js":   `export function run() {}`,
		"web/other.js": `function stray() {}`,
		"web/local.js": `function mine() {}`,
		"web/index.erb": `<script src="a.js"></script><script src="lib/b.js"></script>
<script type="module" src="mod.js"></script>
<script src="local.js"></script>
<script>function mine() {}</script>
<a onclick="save(); load(); run(); stray(); mine()">x</a>
<script>
  // not an attribute: code
  el.onclick = 'save()'; var once = 'load'
</script>`,
		"web/plain.html": `<a onclick="save()">no script loaded</a>`,
	}, false)
	// The later script redeclares save; run is a module's, stray is in no loaded
	// script, and mine is the page's own.
	if got, want := pageCalls(ff, "web/index.erb"), []string{"web/lib.load", "web/lib.save"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("page calls = %v, want %v", got, want)
	}
	if got := pageCalls(ff, "web/plain.html"); len(got) != 0 {
		t.Fatalf("a page loading no script resolved %v", got)
	}
}

func TestHandlerGlobalsSkipMembersAndStrings(t *testing.T) {
	names := map[string]bool{}
	handlerGlobals(`return confirmDelete(event, "id") && self.go(a.b, 1.5e3) || this.form.submit(); x = `+"`${y}`", names)
	for _, n := range []string{"confirmDelete", "event", "go", "a", "x", "return", "this"} {
		if !names[n] {
			t.Errorf("missing %q in %v", n, names)
		}
	}
	for _, n := range []string{"b", "form", "submit", "id", "e3"} {
		if names[n] {
			t.Errorf("unexpected %q in %v", n, names)
		}
	}
}

func TestScriptSrcWrittenAsTemplateCodeNamesItsLiteralPath(t *testing.T) {
	for _, tc := range []struct{ tag, want string }{
		{`<script src="@helpers.assets("/common/js/gitbucket.js")" type="text/javascript">`, "/common/js/gitbucket.js"},
		{`<script src="{{ asset('bundles/app/js/app.js') }}">`, "bundles/app/js/app.js"},
		{`<script src="<%= digest_path("admin/main.js") %>">`, "admin/main.js"},
		{`<script src="/static/assets/utils.js?v={{ khoj_version }}">`, "/static/assets/utils.js?v={{ khoj_version }}"},
		{`<script src="plain.js">`, "plain.js"},
		// No literal, or two: nothing.
		{`<script src="{{ url }}">`, ""},
		{`<script src="{{ pick('a.js', 'b.js') }}">`, ""},
	} {
		if got := scriptSrc(tc.tag); got != tc.want {
			t.Errorf("scriptSrc(%q) = %q, want %q", tc.tag, got, tc.want)
		}
	}
}

func TestScriptSrcUnderAServerMountPrefixDropsLeadingDirectories(t *testing.T) {
	idx := newScriptFileIndex(map[string]bool{
		"src/app/web/assets/utils.js": true,
		"src/app/web/assets/chat.js":  true,
		"desktop/assets/chat.js":      true,
	})
	for _, tc := range []struct{ src, want string }{
		{"/static/assets/utils.js", "src/app/web/assets/utils.js"},
		// Two files end in assets/chat.js: nothing is guessed.
		{"/static/assets/chat.js", ""},
		// A bare file name is never matched by dropping its directory.
		{"/static/utils.js", ""},
	} {
		if got := idx.resolve("src/app/web/templates/page.html", tc.src); got != tc.want {
			t.Errorf("resolve(%q) = %q, want %q", tc.src, got, tc.want)
		}
	}
}

func TestEventHandlerInAPartialCallsTheOneLoadedScriptThatDeclaresIt(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"webapp/assets/common/js/site.js":  `function onLoadedImages(img) {}` + "\n" + `function init() {}`,
		"webapp/assets/common/js/other.js": `function init() {}`,
		"webapp/assets/unloaded.js":        `function stray() {}`,
		"twirl/main.scala.html": `<html><script src="@helpers.assets("/common/js/site.js")"></script>
<script src="@helpers.assets("/common/js/other.js")"></script>@content</html>`,
		"twirl/diff.scala.html": `<img onload="onLoadedImages(this)"><a onclick="init(); stray()">x</a>`,
	}, false)
	// init is declared by two loaded scripts, and stray by a script no page loads.
	if got, want := pageCalls(ff, "twirl/diff.scala.html"), []string{"webapp/assets/common/js.onLoadedImages"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("partial calls = %v, want %v", got, want)
	}
}

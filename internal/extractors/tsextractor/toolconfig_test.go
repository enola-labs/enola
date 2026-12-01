package tsextractor

import (
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// A tool loads its config file by the file's name and takes its default export, so
// that export is where the tool enters; nothing else of the file is.
func TestToolConfigDefaultExport(t *testing.T) {
	call := "import { defineConfig } from 'x'\nexport default defineConfig({})\n"
	files := map[string]string{
		"a/vite.config.ts":        call,
		"a/vitest.config.ts":      call,
		"a/eslint.config.mjs":     call,
		"a/tsup.config.js":        call,
		"a/.eslintrc.js":          "function rules() {}\nmodule.exports = rules\n",
		"a/next.config.js":        "const config = async () => ({})\nexport default config\n",
		"a/webpack.config.js":     "function make(env) { return shared() }\nfunction shared() {}\nmodule.exports = make\n",
		"a/rollup.config.js":      "export default (args) => ({})\nexport function helper() {}\n",
		"a/mikro-orm.config.ts":   "const c = () => ({})\nexport { c as default }\n",
		"a/settings.config.ts":    call,
		"a/config.ts":             call,
		"a/vite.config.helper.ts": call,
		"a/vite.config.json.ts":   call,
	}
	tool := map[string]string{}
	for _, f := range extractTSFiles(t, files) {
		if f.Kind == facts.KindSymbol {
			tool[f.File+" "+lastDot(f.Name)] = f.PropString(facts.PropToolConfig)
		}
	}
	for key, want := range map[string]string{
		"a/vite.config.ts ViteConfig":              "vite",
		"a/vitest.config.ts VitestConfig":          "vitest",
		"a/eslint.config.mjs EslintConfig":         "eslint",
		"a/tsup.config.js TsupConfig":              "tsup",
		"a/.eslintrc.js rules":                     "eslint",
		"a/next.config.js config":                  "next",
		"a/webpack.config.js make":                 "webpack",
		"a/webpack.config.js shared":               "",
		"a/rollup.config.js RollupConfig":          "rollup",
		"a/rollup.config.js helper":                "",
		"a/mikro-orm.config.ts c":                  "mikro-orm",
		"a/settings.config.ts SettingsConfig":      "",
		"a/config.ts Config":                       "",
		"a/vite.config.helper.ts ViteConfigHelper": "",
	} {
		if got, ok := tool[key]; !ok || got != want {
			t.Errorf("%s tool_config = %q (found %v), want %q", key, got, ok, want)
		}
	}
}

func TestToolConfigNames(t *testing.T) {
	for file, want := range map[string]string{
		"vite.config.ts": "vite", "a/b/vite.config.mts": "vite", "vite.config.cts": "vite", "vite.config.js": "vite",
		"vite.config.mjs": "vite", "vite.config.cjs": "vite", "drizzle.config.ts": "drizzle", "uno.config.ts": "uno",
		"electron.vite.config.ts": "electron.vite", "knip.ts": "knip", ".prettierrc.cjs": "prettier", "codegen.ts": "graphql-codegen",
		"docs/.vitepress/config.ts": "vitepress", ".storybook/main.ts": "storybook", "src/main.ts": "", "docs/config.ts": "",
		"vite.config.json": "", "vite.config.tsx": "", "vite.ts": "", "myvite.config.ts": "", "vite.config.dev.ts": "",
		"config.ts": "", "lib/codegen/index.ts": "", "eslint.ts": "", "app.config.ts": "app", "mikro-orm.config.dev.ts": "",
	} {
		if got := toolConfigOf(file); got != want {
			t.Errorf("toolConfigOf(%q) = %q, want %q", file, got, want)
		}
	}
}

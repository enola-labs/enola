package tsextractor

import (
	"path"
	"strings"

	sitter "github.com/enola-labs/enola/internal/treesitter"

	"github.com/enola-labs/enola/internal/extractors/tsutil"
	"github.com/enola-labs/enola/internal/facts"
)

// toolConfigExts are the extensions a config file is loaded with.
var toolConfigExts = map[string]bool{".js": true, ".cjs": true, ".mjs": true, ".ts": true, ".cts": true, ".mts": true}

// dotConfigTools load `<tool>.config.<ext>` from a project, each by the default name
// its documentation gives.
var dotConfigTools = map[string]bool{
	// Builds and dev servers.
	"vite": true, "electron.vite": true, "webpack": true, "rollup": true, "rolldown": true, "rspack": true, "rsbuild": true, "rslib": true,
	"tsup": true, "tsdown": true, "farm": true, "snowpack": true, "babel": true, "metro": true, "wxt": true,
	"nitro": true, "stencil": true, "svgo": true, "craco": true,
	// Frameworks.
	"next": true, "nuxt": true, "svelte": true, "astro": true, "vue": true, "quasar": true, "remix": true,
	"react-router": true, "docusaurus": true, "rspress": true, "vocs": true, "waku": true, "modern": true,
	"forge": true, "capacitor": true, "react-native": true, "trigger": true, "sst": true, "hardhat": true,
	"sanity": true, "payload": true, "app": true, "open-next": true, "pwa-assets": true,
	// Tests.
	"vitest": true, "jest": true, "playwright": true, "cypress": true, "ava": true, "web-test-runner": true,
	"web-dev-server": true, "histoire": true,
	// Linting, formatting, releases.
	"eslint": true, "prettier": true, "stylelint": true, "commitlint": true, "lint-staged": true, "knip": true, "release": true,
	"oxlint": true, "oxfmt": true,
	// Styles.
	"postcss": true, "tailwind": true, "uno": true, "unocss": true, "windi": true, "panda": true,
	// Data, schemas, translations.
	"drizzle": true, "mikro-orm": true, "prisma": true, "orval": true, "openapi-ts": true, "graphql": true, "relay": true,
	"apollo": true, "contentlayer": true, "velite": true, "lingui": true, "i18next": true, "i18next-parser": true, "next-i18next": true,
	"next-sitemap": true,
}

// namedToolConfigs are the tools that load their config by another name.
var namedToolConfigs = map[string]string{
	"vitest.workspace": "vitest", "build.config": "unbuild", "karma.conf": "karma", "wdio.conf": "wdio",
	"knip": "knip", "codegen": "graphql-codegen", "knexfile": "knex", "ormconfig": "typeorm", "plopfile": "plop",
	"medusa-config": "medusa", "gatsby-config": "gatsby", "truffle-config": "truffle", "ember-cli-build": "ember",
	"config-overrides": "react-app-rewired", "Gruntfile": "grunt",
	".eslintrc": "eslint", ".prettierrc": "prettier", ".babelrc": "babel", ".stylelintrc": "stylelint",
	".commitlintrc": "commitlint", ".lintstagedrc": "lint-staged", ".mocharc": "mocha", ".releaserc": "release",
	".postcssrc": "postcss", ".umirc": "umi", ".dependency-cruiser": "dependency-cruiser", ".size-limit": "size-limit",
	".vscode-test": "vscode-test",
}

// toolConfigOf names the tool that loads a file by its name, "" when none does.
func toolConfigOf(relFile string) string {
	base := path.Base(relFile)
	ext := path.Ext(base)
	if !toolConfigExts[ext] {
		return ""
	}
	stem := strings.TrimSuffix(base, ext)
	if tool, ok := strings.CutSuffix(stem, ".config"); ok && dotConfigTools[tool] {
		return tool
	}
	if tool := namedToolConfigs[stem]; tool != "" {
		return tool
	}
	switch path.Base(path.Dir(relFile)) + "/" + stem {
	case ".vitepress/config":
		return "vitepress"
	case ".storybook/main", ".storybook/preview", ".storybook/manager":
		return "storybook"
	}
	return ""
}

// markToolConfig marks what a tool's config file exports as its value: the tool takes
// it from the file, and no code of the repository names it. Any other export of the
// file, and a helper it declares, is used only where something uses it.
func markToolConfig(kinds *tsutil.KindTable, root *sitter.Node, ctx *extractCtx, decls []facts.Fact) {
	tool := toolConfigOf(ctx.relFile)
	if tool == "" {
		return
	}
	exported := map[string]bool{}
	for i := range root.NamedChildCount() {
		if name := exportedValueName(kinds, root.NamedChild(i), ctx.src); name != "" {
			exported[ctx.dir+"."+name] = true
		}
	}
	for i := range decls {
		f := &decls[i]
		if f.Kind == facts.KindSymbol && (f.PropBool(propDefaultExport) || exported[f.Name]) {
			f.SetProp(facts.PropToolConfig, tool)
		}
	}
}

// exportedValueName is the local name a statement exports as the module's value
// without declaring it: `module.exports = name`, `export = name`, `export { name as
// default }`.
func exportedValueName(kinds *tsutil.KindTable, stmt *sitter.Node, src []byte) string {
	switch kindOf(kinds, stmt) {
	case "expression_statement":
		assign := findChildByKind(kinds, stmt, "assignment_expression")
		if assign == nil || nodeText(assign.ChildByFieldName("left"), src) != "module.exports" {
			return ""
		}
		if right := assign.ChildByFieldName("right"); kindOf(kinds, right) == "identifier" {
			return nodeText(right, src)
		}
	case "export_statement":
		if stmt.ChildByFieldName("source") != nil {
			return ""
		}
		if clause := findChildByKind(kinds, stmt, "export_clause"); clause != nil {
			for _, spec := range childrenOfKind(kinds, clause, "export_specifier") {
				if alias := spec.ChildByFieldName("alias"); alias != nil && nodeText(alias, src) == "default" {
					return nodeText(spec.ChildByFieldName("name"), src)
				}
			}
			return ""
		}
		if hasChildKind(kinds, stmt, "=") {
			if id := findChildByKind(kinds, stmt, "identifier"); id != nil {
				return nodeText(id, src)
			}
		}
	}
	return ""
}

package tsextractor

import "testing"

// A webpack config declares resolve.alias as an object, often a const built from
// path.join over a root constant another module exports. The config the package's
// scripts name with --config applies to the whole package, wherever it sits.
func TestWebpackAliases(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"package.json": `{"scripts": {"webpack": "NODE_ENV=dev webpack --config config/webpack.config.js"},
  "dependencies": {"vue": "2", "lodash": "4"}}`,
		"config/webpack.constants.js": `const path = require('path');
const ROOT_PATH = path.resolve(__dirname, '..');
const IS_EE = require('./is_ee');
module.exports = { ROOT_PATH, IS_EE };
`,
		"config/webpack.config.js": `const path = require('path');
const { ROOT_PATH, IS_EE } = require('./webpack.constants');

const alias = {
  '~': path.join(ROOT_PATH, 'app/assets/javascripts'),
  helpers: path.join(ROOT_PATH, 'spec/frontend/__helpers__'),
  lodash$: 'lodash-es',
  ee_else_ce: path.join(ROOT_PATH, 'app/assets/javascripts'),
  graphql: path.join(ROOT_PATH, 'node_modules/graphql/index.mjs'),
};

if (IS_EE) {
  Object.assign(alias, {
    ee: path.join(ROOT_PATH, 'ee/app/assets/javascripts'),
    ee_else_ce: path.join(ROOT_PATH, 'ee/app/assets/javascripts'),
    vue: path.join(ROOT_PATH, 'app/assets/javascripts/lib/vue_compat.js'),
    helpers: path.join(ROOT_PATH, 'spec/frontend/__helpers__'),
  });
}

if (IS_JH) {
  Object.assign(alias, { jh: path.join(ROOT_PATH, 'jh/app/assets/javascripts') });
}

module.exports = { resolve: { extensions: ['.js'], alias } };
`,
		"config/is_ee.js":                          `module.exports = true;`,
		"app/assets/javascripts/lib/util.js":       `export function util() { return 1; }`,
		"app/assets/javascripts/lib/flag.js":       `export function flag() { return 1; }`,
		"ee/app/assets/javascripts/lib/flag.js":    `export function flag() { return 2; }`,
		"ee/app/assets/javascripts/lib/ee_only.js": `export function eeOnly() { return 3; }`,
		"spec/frontend/__helpers__/wait.js":        `export function wait() { return 0; }`,
		"app/assets/javascripts/lib/vue_compat.js": `export default {}`,
		"app/assets/javascripts/main.js": `import { util } from '~/lib/util';
import { flag } from 'ee_else_ce/lib/flag';
import { eeOnly } from 'ee/lib/ee_only';
import Vue from 'vue';
import { debounce } from 'lodash';
import { wait } from 'helpers/wait';
import { get } from 'lodash/get';
import { parse } from 'graphql';
import { j } from 'jh/lib/j';
`,
	}, false)
	cases := []struct {
		line           int
		target, source string
		via, reason    string
	}{
		{1, "app/assets/javascripts/lib/util", "internal", aliasViaWebpack, ""},
		// Two builds map it two ways: neither is the answer.
		{2, "ee_else_ce/lib/flag", "external", "", aliasUnresolvedDynamic},
		// Only one build has it, and without it nothing else would resolve it.
		{3, "ee/app/assets/javascripts/lib/ee_only", "internal", aliasViaWebpack, ""},
		// One build maps it, the other leaves the package it names.
		{4, "vue", "external", "", aliasUnresolvedDynamic},
		// `$` matches the specifier exactly, and no longer once a path follows.
		{5, "lodash-es", "external", aliasViaWebpack, ""},
		// The same target in every build is no conflict.
		{6, "spec/frontend/__helpers__/wait", "internal", aliasViaWebpack, ""},
		{7, "lodash/get", "external", "", ""},
		// A file inside node_modules is the package's.
		{8, "graphql/index.mjs", "external", aliasViaWebpack, ""},
		// A build of a tree this checkout does not have is not read.
		{9, "jh/lib/j", "external", "", ""},
	}
	for _, c := range cases {
		f := depAt(t, ff, "app/assets/javascripts/main.js", c.line)
		if got := depTarget(f); got != c.target {
			t.Errorf("line %d: target %q, want %q", c.line, got, c.target)
		}
		if f.Props["source"] != c.source {
			t.Errorf("line %d: source %v, want %s", c.line, f.Props["source"], c.source)
		}
		if got, _ := f.Props["resolved_via"].(string); got != c.via {
			t.Errorf("line %d: resolved_via %q, want %q", c.line, got, c.via)
		}
		if got, _ := f.Props["unresolved_reason"].(string); got != c.reason {
			t.Errorf("line %d: unresolved_reason %q, want %q", c.line, got, c.reason)
		}
	}
}

// webpack reads webpack.config.js from the directory it runs in when no --config
// is given, and an Object.assign outside any condition replaces what it names.
func TestWebpackDefaultConfigAndUnconditionalAssign(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"web/package.json": `{"scripts": {"build": "webpack"}}`,
		"web/webpack.config.js": `const path = require('path');
const alias = { '@': path.resolve(__dirname, 'old') };
Object.assign(alias, { '@': path.resolve(__dirname, 'src') });
module.exports = { resolve: { alias: alias } };
`,
		"web/src/a.js": `export const a = 1`,
		"web/src/b.js": `import { a } from '@/a'`,
	}, false)
	f := depAt(t, ff, "web/src/b.js", 1)
	if depTarget(f) != "web/src/a" || f.Props["resolved_via"] != aliasViaWebpack {
		t.Errorf("target %q via %v, want web/src/a via %s", depTarget(f), f.Props["resolved_via"], aliasViaWebpack)
	}
}

// A webpack.config.js in a directory with no package.json is a config a package's
// script names, not a package of its own: its aliases are the package's, read with
// the package's dependencies. Read as its own package, a name only one build maps
// (vue in a Vue 3 build) resolved there although the package depends on vue.
func TestWebpackDefaultConfigOnlyBesidePackageJSON(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"package.json": `{"scripts": {"webpack": "webpack --config config/webpack.config.js"},
  "dependencies": {"vue": "2"}}`,
		"config/webpack.config.js": `const path = require('path');
const ROOT_PATH = path.resolve(__dirname, '..');
const USE_VUE3 = process.env.VUE_VERSION === '3';
const VUE_VERSION = require('vue/package.json').version;
const alias = { '~': path.join(ROOT_PATH, 'app/assets/javascripts') };
if (USE_VUE3) {
  Object.assign(alias, { vue: path.join(ROOT_PATH, 'app/assets/javascripts/compat/vue.js') });
}
module.exports = { resolve: { alias } };
`,
		"app/assets/javascripts/compat/vue.js": `export default {}`,
	}, false)
	if got := depTarget(depAt(t, ff, "config/webpack.config.js", 4)); got != "vue/package.json" {
		t.Errorf("config's require of vue/package.json resolves to %q, want the vue package", got)
	}
}

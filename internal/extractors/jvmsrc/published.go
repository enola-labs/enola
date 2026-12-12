package jvmsrc

import (
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/enola-labs/enola/internal/factpath"
	"github.com/enola-labs/enola/internal/facts"
)

// A JVM build module is published when its build says it ships as an artifact
// other projects depend on. The build files are code (sbt, Gradle) or inherit
// (Maven), so each is read for the few forms that say so, and a build that says
// nothing publishes nothing:
//
//   - sbt: a build that sets up publishing at all (publishTo, a release plugin, or
//     publishing switched off for some of its projects) publishes every project it
//     does not switch off.
//   - Maven: a repository whose poms deploy (distributionManagement, a publishing
//     parent or plugin) publishes every jar module that does not skip deploy and is
//     not a Spring Boot executable.
//   - Gradle: a module whose build applies a publish plugin.
//
// An `internal` or `impl` package below a published module is not its API: the
// JVM has no package privacy, so libraries say it by name.

// buildProject is one build module: its directory, relative to the repository
// ("." for the root), and whether it ships.
type buildProject struct {
	dir       string
	published bool
}

// MarkPublished sets facts.PropPublished on each module fact, a package directory,
// whose build module ships as an artifact.
func MarkPublished(repoPath string, files []string, all []facts.Fact) {
	projects := buildProjects(repoPath, files)
	if len(projects) == 0 {
		return
	}
	for i := range all {
		if all[i].Kind != facts.KindModule {
			continue
		}
		if publishedPackageDir(projects, all[i].Name) {
			all[i].SetProp(facts.PropPublished, true)
		}
	}
}

// publishedPackageDir reports whether the package directory belongs to a published
// build module, in its main sources, outside an internal package.
func publishedPackageDir(projects []buildProject, dir string) bool {
	module := BuildModule(dir)
	if module == "" || isTestSource(dir+"/x") || facts.IsTestPath(dir+"/x") || internalPackage(dir) {
		return false
	}
	// The deepest build module that contains it decides.
	best, bestDepth := -1, -1
	for i, p := range projects {
		depth := len(p.dir)
		if p.dir == "." {
			depth = 0
		} else if module != p.dir && !strings.HasPrefix(module, p.dir+"/") {
			continue
		}
		if depth > bestDepth {
			best, bestDepth = i, depth
		}
	}
	return best >= 0 && projects[best].published
}

// internalPackage reports whether a package directory has an `internal` or `impl`
// segment below its source set.
func internalPackage(dir string) bool {
	segs := strings.Split(dir, "/")
	for i, seg := range segs {
		if seg != "src" {
			continue
		}
		for _, s := range segs[i+1:] {
			if s == "internal" || s == "impl" {
				return true
			}
		}
		return false
	}
	return false
}

// buildProjects reads every build file among files into build modules.
func buildProjects(repoPath string, files []string) []buildProject {
	var sbt, poms, gradle []string
	var sbtMeta []string // project/*.scala and project/*.sbt: plugins and shared settings
	for _, rel := range files {
		rel = factpath.Slash(rel)
		if facts.IsTestPath(rel) || strings.Contains(rel, "/target/") || strings.HasPrefix(rel, "target/") {
			continue
		}
		base := path.Base(rel)
		dir := path.Dir(rel)
		switch {
		case base == "build.sbt":
			sbt = append(sbt, rel)
		case path.Base(dir) == "project" && (strings.HasSuffix(base, ".sbt") || strings.HasSuffix(base, ".scala")):
			sbtMeta = append(sbtMeta, rel)
		case base == "pom.xml" && !strings.Contains(rel, "/src/"):
			poms = append(poms, rel)
		case base == "build.gradle" || base == "build.gradle.kts":
			gradle = append(gradle, rel)
		}
	}
	read := func(rel string) string {
		data, err := os.ReadFile(filepath.Join(repoPath, filepath.FromSlash(rel)))
		if err != nil {
			return ""
		}
		return string(data)
	}
	var out []buildProject
	out = append(out, sbtProjects(sbt, sbtMeta, read)...)
	out = append(out, mavenProjects(poms, read)...)
	out = append(out, gradleProjects(gradle, read)...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].dir < out[j].dir })
	// One directory, several builds: published if any says so.
	merged := out[:0]
	for _, p := range out {
		if n := len(merged); n > 0 && merged[n-1].dir == p.dir {
			merged[n-1].published = merged[n-1].published || p.published
			continue
		}
		merged = append(merged, p)
	}
	return merged
}

var (
	sbtPublishes = regexp.MustCompile(`publishTo|NoPublish|publish\s*/\s*skip|skip\s+in\s+publish|` +
		`"sbt-(ci-release|sonatype|pgp|typelevel[a-z-]*|release)"`)
	sbtNoPublish = regexp.MustCompile(`NoPublish|publish\s*/\s*skip\s*:=\s*true|skip\s+in\s+publish\s*:=\s*true`)
	sbtTopLevel  = regexp.MustCompile(`(?m)^(lazy\s+val|val|def|object|import)\b`)
	sbtLazyVal   = regexp.MustCompile(`^lazy\s+val\s+(\w+)\s*=\s*`)
	sbtDef       = regexp.MustCompile(`^def\s+(\w+)\s*\(\s*(\w+)\s*:\s*String[^)]*\)`)
	sbtFileLit   = regexp.MustCompile(`file\(\s*"([^"]*)"\s*\)`)
	sbtFileTmpl  = regexp.MustCompile(`file\(\s*s"([^"]*)"\s*\)`)
	sbtFileIdent = regexp.MustCompile(`file\(\s*(\w+)\s*\)`)
	sbtCall      = regexp.MustCompile(`^\(?\s*(\w+)\(\s*"([^"]+)"`)
	sbtBare      = regexp.MustCompile(`^\(?\s*(project|crossProject\b|Project\b)`)
)

// sbtHelper is a function a build defines to make projects from a name, such as
// `def project(moduleName: String) = Project(id = moduleName, base = file(moduleName))`:
// the directory it gives a project, with its parameter as the placeholder, and
// whether the projects it makes switch publishing off.
type sbtHelper struct {
	dir       string // a template: "$p" is the argument; "" when the body names none
	noPublish bool
}

// sbtChunks splits Scala source into its top-level definitions, each from its
// keyword at the start of a line to the next.
func sbtChunks(text string) []string {
	idx := sbtTopLevel.FindAllStringIndex(text, -1)
	out := make([]string, 0, len(idx))
	for i, m := range idx {
		end := len(text)
		if i+1 < len(idx) {
			end = idx[i+1][0]
		}
		out = append(out, text[m[0]:end])
	}
	return out
}

// sbtHelpers reads the project-making functions of the build and its project/
// sources. One defined inside an object (an sbt plugin) is indented, so the scan
// is not limited to the start of a line.
func sbtHelpers(texts ...string) map[string]sbtHelper {
	helpers := map[string]sbtHelper{}
	def := regexp.MustCompile(`(?m)^\s*def\s+\w+\s*\(\s*\w+\s*:\s*String[^)]*\)`)
	for _, text := range texts {
		idx := def.FindAllStringIndex(text, -1)
		for i, m := range idx {
			end := len(text)
			if i+1 < len(idx) {
				end = idx[i+1][0]
			}
			body := text[m[0]:end]
			h := sbtDef.FindStringSubmatch(strings.TrimSpace(body))
			if h == nil {
				continue
			}
			name, param := h[1], h[2]
			helper := sbtHelper{noPublish: sbtNoPublish.MatchString(body)}
			switch {
			case sbtFileTmpl.MatchString(body):
				tmpl := sbtFileTmpl.FindStringSubmatch(body)[1]
				tmpl = strings.ReplaceAll(tmpl, "${"+param+"}", "$p")
				helper.dir = strings.ReplaceAll(tmpl, "$"+param, "$p")
			case sbtFileIdent.MatchString(body) && sbtFileIdent.FindStringSubmatch(body)[1] == param:
				helper.dir = "$p"
			case sbtFileLit.MatchString(body):
				continue // a fixed directory: not a helper for named projects
			}
			if helper.dir == "" && !strings.Contains(body, "roject") {
				continue
			}
			if _, seen := helpers[name]; !seen {
				helpers[name] = helper
			}
		}
	}
	return helpers
}

// sbtProjects reads the projects a build.sbt defines. A project is a top-level
// `lazy val` whose right-hand side names its directory with file("..."), calls a
// project-making helper with its name (`project("http-core")`), or is a bare
// `project`/`crossProject`, whose directory is the val's name.
func sbtProjects(builds, meta []string, read func(string) string) []buildProject {
	var metaText strings.Builder
	for _, rel := range meta {
		metaText.WriteString(read(rel))
		metaText.WriteByte('\n')
	}
	var out []buildProject
	for _, rel := range builds {
		text := read(rel)
		root := path.Dir(rel)
		// project/ holds the root build's plugins and shared settings.
		publishes := sbtPublishes.MatchString(text) || root == "." && sbtPublishes.MatchString(metaText.String())
		if !publishes {
			continue
		}
		helpers := sbtHelpers(text, metaText.String())
		for _, chunk := range sbtChunks(text) {
			m := sbtLazyVal.FindStringSubmatchIndex(chunk)
			if m == nil {
				continue
			}
			name := chunk[m[2]:m[3]]
			rhs := chunk[m[1]:]
			dir, noPublish, ok := sbtProjectDir(name, rhs, helpers)
			if !ok {
				continue
			}
			out = append(out, buildProject{
				dir:       path.Join(root, dir),
				published: !noPublish && !sbtNoPublish.MatchString(chunk),
			})
		}
	}
	return out
}

func sbtProjectDir(name, rhs string, helpers map[string]sbtHelper) (string, bool, bool) {
	if m := sbtFileLit.FindStringSubmatch(rhs); m != nil {
		noPublish := false
		if c := sbtCall.FindStringSubmatch(rhs); c != nil {
			noPublish = helpers[c[1]].noPublish
		}
		return m[1], noPublish, true
	}
	if c := sbtCall.FindStringSubmatch(rhs); c != nil {
		h, ok := helpers[c[1]]
		switch {
		case ok && h.dir != "":
			return strings.ReplaceAll(h.dir, "$p", c[2]), h.noPublish, true
		case ok || strings.Contains(strings.ToLower(c[1]), "project") || strings.Contains(strings.ToLower(c[1]), "module"):
			return c[2], h.noPublish, true
		}
		return "", false, false
	}
	if sbtBare.MatchString(rhs) {
		return name, false, true
	}
	return "", false, false
}

var (
	pomDeploys       = regexp.MustCompile(`<distributionManagement>|nexus-staging-maven-plugin|central-publishing-maven-plugin|maven-gpg-plugin`)
	pomParent        = regexp.MustCompile(`(?s)<parent>.*?<groupId>\s*([^<\s]+)\s*</groupId>.*?<artifactId>\s*([^<\s]+)\s*</artifactId>.*?</parent>`)
	pomPackaging     = regexp.MustCompile(`<packaging>\s*(\w+)\s*</packaging>`)
	pomSkipProp      = regexp.MustCompile(`<skip>\s*\$\{([\w.-]+)\}\s*</skip>`)
	pomPluginBlock   = regexp.MustCompile(`(?s)<plugin>.*?</plugin>`)
	pomPluginMgmt    = regexp.MustCompile(`(?s)<pluginManagement>.*?</pluginManagement>`)
	pomSkipTrue      = regexp.MustCompile(`<skip>\s*true\s*</skip>`)
	publishingParent = map[string]bool{"org.apache:apache": true, "org.sonatype.oss:oss-parent": true}
)

// mavenProjects reads the modules a repository's poms define. Whether anything
// deploys is the repository's question: a pom may inherit it from a parent that is
// not in the repository.
func mavenProjects(poms []string, read func(string) string) []buildProject {
	if len(poms) == 0 {
		return nil
	}
	texts := map[string]string{}
	deploys := false
	for _, rel := range poms {
		t := read(rel)
		texts[path.Dir(rel)] = t
		if pomDeploys.MatchString(t) {
			deploys = true
		}
		if m := pomParent.FindStringSubmatch(t); m != nil && publishingParent[m[1]+":"+m[2]] {
			deploys = true
		}
	}
	// The properties that skip deploy: maven.deploy.skip, and any a deploy plugin's
	// <skip>${...}</skip> reads, which a build sets per module.
	skipProps := []string{"maven.deploy.skip"}
	for _, t := range texts {
		for _, block := range pomPluginBlock.FindAllString(t, -1) {
			if !strings.Contains(block, "<artifactId>maven-deploy-plugin</artifactId>") {
				continue
			}
			if m := pomSkipProp.FindStringSubmatch(block); m != nil && !slices.Contains(skipProps, m[1]) {
				skipProps = append(skipProps, m[1])
			}
		}
	}
	sort.Strings(skipProps)
	var out []buildProject
	for _, rel := range poms {
		dir := path.Dir(rel)
		t := texts[dir]
		out = append(out, buildProject{dir: dir, published: deploys && mavenModuleShips(dir, t, texts, skipProps)})
	}
	return out
}

func mavenModuleShips(dir, text string, texts map[string]string, skipProps []string) bool {
	if m := pomPackaging.FindStringSubmatch(text); m != nil && m[1] != "jar" && m[1] != "bundle" {
		return false
	}
	own := pomPluginMgmt.ReplaceAllString(text, "")
	for _, block := range pomPluginBlock.FindAllString(own, -1) {
		if strings.Contains(block, "<artifactId>spring-boot-maven-plugin</artifactId>") {
			return false // an executable application
		}
		if strings.Contains(block, "<artifactId>maven-deploy-plugin</artifactId>") && pomSkipTrue.MatchString(block) {
			return false
		}
	}
	// A deploy-skip property is inherited: the nearest pom that sets one, walking up.
	for d := dir; ; d = path.Dir(d) {
		if t, ok := texts[d]; ok {
			for _, prop := range skipProps {
				if v, ok := pomProperty(t, prop); ok {
					return v != "true"
				}
			}
		}
		if d == "." || d == "/" || d == "" {
			return true
		}
	}
}

// pomProperty returns the value a pom gives a property, as an element.
func pomProperty(text, name string) (string, bool) {
	open := "<" + name + ">"
	i := strings.Index(text, open)
	if i < 0 {
		return "", false
	}
	rest := text[i+len(open):]
	j := strings.Index(rest, "</"+name+">")
	if j < 0 {
		return "", false
	}
	return strings.TrimSpace(rest[:j]), true
}

var (
	gradleApplyFalse = regexp.MustCompile(`(?m)^.*\bapply\s+false\s*$`)
	gradlePublish    = regexp.MustCompile(`id\s*\(?\s*["'][^"']*publish[^"']*["']|` +
		"`maven-publish`" + `|apply\s+plugin:\s*["']maven-publish["']|alias\(\s*libs\.plugins\.[\w.]*publish[\w.]*\s*\)`)
	gradleApp = regexp.MustCompile(`com\.android\.application|["']application["']|\bapplication\s*\{`)
)

// gradleProjects reads each Gradle module's build file: a module ships when it
// applies a publish plugin (maven-publish, a vanniktech plugin, or a convention
// plugin named for publishing) and is not an application.
func gradleProjects(builds []string, read func(string) string) []buildProject {
	var out []buildProject
	for _, rel := range builds {
		// A plugin declared `apply false` is only put on the classpath for subprojects.
		t := gradleApplyFalse.ReplaceAllString(read(rel), "")
		out = append(out, buildProject{dir: path.Dir(rel), published: gradlePublish.MatchString(t) && !gradleApp.MatchString(t)})
	}
	return out
}

package jvmsrc

import (
	"os"
	"path/filepath"
	"sort"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

func writeBuild(t *testing.T, files map[string]string) (string, []string) {
	t.Helper()
	dir := t.TempDir()
	var rels []string
	for rel, content := range files {
		full := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		rels = append(rels, rel)
	}
	sort.Strings(rels)
	return dir, rels
}

func publishedOf(t *testing.T, files map[string]string, modules ...string) map[string]bool {
	t.Helper()
	dir, rels := writeBuild(t, files)
	all := make([]facts.Fact, 0, len(modules))
	for _, m := range modules {
		all = append(all, facts.Fact{Kind: facts.KindModule, Name: m, File: m})
	}
	MarkPublished(dir, rels, all)
	got := map[string]bool{}
	for _, f := range all {
		got[f.Name] = f.PropBool(facts.PropPublished)
	}
	return got
}

func checkPublished(t *testing.T, got, want map[string]bool) {
	t.Helper()
	for m, w := range want {
		if got[m] != w {
			t.Errorf("%s published = %v, want %v", m, got[m], w)
		}
	}
}

// An sbt build that sets up publishing publishes each project it does not switch
// off, wherever the project's directory is written: file("..."), a helper's argument
// (resolved through the helper's own file(s"...")), or the val's name.
func TestSbtProjectsThatPublish(t *testing.T) {
	build := `lazy val root = Project(id = "lib", base = file("."))
  .aggregate(core, http)
  .enablePlugins(NoPublish)

lazy val core = project("core")

lazy val http = project
  .dependsOn(core)

lazy val xml =
  marshallers("xml")

lazy val bench = project("bench")
  .enablePlugins(NoPublish)

lazy val examples = (project in file("examples"))
  .settings(publish / skip := true)

def project(moduleName: String) =
  Project(id = moduleName, base = file(moduleName))

def marshallers(name: String) =
  Project(id = s"http-$name", base = file(s"marshallers/http-$name"))
`
	got := publishedOf(t, map[string]string{"build.sbt": build},
		"core/src/main/scala/acme",
		"core/src/main/scala/acme/impl",
		"core/src/test/scala/acme",
		"http/src/main/scala/acme/http",
		"marshallers/http-xml/src/main/scala/acme/xml",
		"bench/src/main/scala/acme",
		"examples/src/main/scala/acme",
	)
	checkPublished(t, got, map[string]bool{
		"core/src/main/scala/acme":                     true,
		"core/src/main/scala/acme/impl":                false, // a library's implementation package
		"core/src/test/scala/acme":                     false,
		"http/src/main/scala/acme/http":                true,
		"marshallers/http-xml/src/main/scala/acme/xml": true,
		"bench/src/main/scala/acme":                    false,
		"examples/src/main/scala/acme":                 false,
	})

	// A build with no publishing set up at all is an application.
	app := publishedOf(t, map[string]string{"build.sbt": "lazy val core = (project in file(\"modules/core\"))\n"},
		"modules/core/src/main/scala/app")
	checkPublished(t, app, map[string]bool{"modules/core/src/main/scala/app": false})
}

// Maven: a repository whose poms deploy publishes its jar modules, except a Spring Boot
// executable and a module that skips deploy, by maven.deploy.skip or by the property a
// deploy plugin's <skip> reads, inherited from the pom above it.
func TestMavenModulesThatPublish(t *testing.T) {
	root := `<project><parent><groupId>org.apache</groupId><artifactId>apache</artifactId></parent>
<properties><skip_maven_deploy>false</skip_maven_deploy></properties>
<build><plugins><plugin><artifactId>maven-deploy-plugin</artifactId>
<configuration><skip>${skip_maven_deploy}</skip></configuration></plugin></plugins></build></project>`
	got := publishedOf(t, map[string]string{
		"pom.xml":               root,
		"common/pom.xml":        `<project><artifactId>common</artifactId></project>`,
		"demo/pom.xml":          `<project><packaging>pom</packaging><properties><skip_maven_deploy>true</skip_maven_deploy></properties></project>`,
		"demo/provider/pom.xml": `<project><artifactId>provider</artifactId></project>`,
		"server/pom.xml": `<project><build><plugins><plugin><groupId>org.springframework.boot</groupId>
<artifactId>spring-boot-maven-plugin</artifactId></plugin></plugins></build></project>`,
	},
		"common/src/main/java/org/acme/common",
		"demo/provider/src/main/java/org/acme/demo",
		"server/src/main/java/org/acme/server",
	)
	checkPublished(t, got, map[string]bool{
		"common/src/main/java/org/acme/common":      true,
		"demo/provider/src/main/java/org/acme/demo": false,
		"server/src/main/java/org/acme/server":      false,
	})

	app := publishedOf(t, map[string]string{
		"pom.xml":       `<project><parent><groupId>org.springframework.boot</groupId><artifactId>spring-boot-starter-parent</artifactId></parent></project>`,
		"admin/pom.xml": `<project><artifactId>admin</artifactId></project>`,
	}, "admin/src/main/java/com/shop/admin")
	checkPublished(t, app, map[string]bool{"admin/src/main/java/com/shop/admin": false})
}

// Gradle: a module publishes when its build applies a publish plugin; a plugin the root
// only declares (`apply false`) and an application module do not.
func TestGradleModulesThatPublish(t *testing.T) {
	got := publishedOf(t, map[string]string{
		"build.gradle.kts":        "plugins {\n  alias(libs.plugins.maven.publish) apply false\n}\n",
		"lib/build.gradle.kts":    "plugins {\n  kotlin(\"jvm\")\n  id(\"acme.publish-conventions\")\n}\n",
		"app/build.gradle.kts":    "plugins {\n  id(\"com.android.application\")\n  `maven-publish`\n}\n",
		"sample/build.gradle.kts": "plugins {\n  kotlin(\"jvm\")\n}\n",
	},
		"lib/src/main/kotlin/acme/lib",
		"lib/src/main/kotlin/lib/internal",
		"app/src/main/kotlin/acme/app",
		"sample/src/main/kotlin/acme/sample",
		"src/main/kotlin/acme/root",
	)
	checkPublished(t, got, map[string]bool{
		"lib/src/main/kotlin/acme/lib":       true,
		"lib/src/main/kotlin/lib/internal":   false,
		"app/src/main/kotlin/acme/app":       false,
		"sample/src/main/kotlin/acme/sample": false,
		"src/main/kotlin/acme/root":          false,
	})
}

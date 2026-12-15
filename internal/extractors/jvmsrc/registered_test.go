package jvmsrc

import (
	"slices"
	"testing"
)

func TestRegisteredClasses(t *testing.T) {
	cases := []struct {
		file, src string
		want      []string
	}{
		{"a/META-INF/spring.factories", `# auto configuration
! another comment
org.springframework.boot.EnableAutoConfiguration=\
com.acme.A,\
  com.acme.B , com.acme.Outer$Inner

com.acme.Listener = com.acme.C
com.acme.Colon: com.acme.D,\
# not a comment inside a value
com.acme.Crlf=com.acme.E` + "\r\n" + `com.acme.Open=com.acme.F,\`,
			[]string{"com.acme.A", "com.acme.B", "com.acme.Outer.Inner", "com.acme.C", "com.acme.D", "# not a comment inside a value", "com.acme.E", "com.acme.F"}},
		{"a/META-INF/spring/org.boot.AutoConfiguration.imports", "# c\ncom.acme.A # t\n\r\ncom.acme.B\r\n", []string{"com.acme.A", "com.acme.B"}},
		{"a/META-INF/services/com.acme.Spi", "com.acme.A # t\ncom.acme.Outer$Inner\n", []string{"com.acme.A", "com.acme.Outer.Inner"}},
		{"a/META-INF/dubbo/internal/com.acme.Spi", "k=com.acme.A\n#x=com.acme.B\n", []string{"com.acme.A"}},
		{"src/main/resources/application.yml", "spring:\n  jpa:\n    properties:\n      hibernate.dialect: com.acme.YamlDialect # t\n" +
			"logging:\n  level:\n    com.acme.Service: DEBUG\n# x: com.acme.Commented\nlist:\n  - com.acme.Item\n" +
			"inline: [com.acme.A, 'com.acme.B']\nplain: some text\nurl: http://a.b/C\n",
			[]string{"com.acme.YamlDialect", "com.acme.Item", "com.acme.A", "com.acme.B"}},
		{"config/application-prod.properties", "spring.jpa.properties.hibernate.dialect=com.acme.PropsDialect\n" +
			"logging.level.com.acme.Service=DEBUG\n# c=com.acme.Commented\nhandlers=com.acme.X, com.acme.Y\n",
			[]string{"com.acme.PropsDialect", "com.acme.X", "com.acme.Y"}},
		{"src/main/resources/bootstrap.yaml", "a: com.acme.Boot\n", []string{"com.acme.Boot"}},
	}
	for _, tc := range cases {
		if !RegistrationFile(tc.file) {
			t.Errorf("%s is not read as a registration file", tc.file)
		}
		if got := RegisteredClasses(tc.file, []byte(tc.src)); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q, want %q", tc.file, got, tc.want)
		}
	}
	for _, f := range []string{
		"src/test/resources/META-INF/spring.factories", "a/META-INF/spring/context.xml",
		"a/META-INF/spring.components", "a/spring.factories",
		"src/test/resources/application.yml", "a/applications.yml", "a/my-application.yml", "a/application.json",
	} {
		if RegistrationFile(f) {
			t.Errorf("%s is read as a registration file", f)
		}
	}
}

func TestQualifiedClassName(t *testing.T) {
	for text, want := range map[string]string{
		"com.acme.Type": "com.acme.Type", "com.acme.Outer$Inner": "com.acme.Outer.Inner",
		"com.acme.Outer.Inner": "com.acme.Outer.Inner", "a.b2.C_1": "a.b2.C_1",
		"Type": "", "com.acme": "", "Outer.Inner": "", "com.acme.Type.member": "", "com..acme.Type": "",
		"com.acme.Type ": "", "a com.acme.Type": "", "com.acme.Type.": "", ".com.Type": "", "com.1a.Type": "", "": "",
	} {
		if got, ok := QualifiedClassName(text); got != want || ok != (want != "") {
			t.Errorf("%q: %q, %v", text, got, ok)
		}
	}
}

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

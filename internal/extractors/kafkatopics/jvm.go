package kafkatopics

import (
	"bytes"
	"regexp"
	"slices"
	"strings"
)

// JVM is what Java and Kotlin share: the types that send and receive, and how a file names
// a constant of another one.
type JVM struct {
	pkg       string
	imports   map[string]string // simple name -> full name
	wildcards []string
}

var (
	jvmPackage = regexp.MustCompile(`(?m)^\s*package\s+([\w.]+)`)
	jvmImport  = regexp.MustCompile(`(?m)^\s*import\s+(?:static\s+)?([\w.]+?)(\.\*)?(?:\s+as\s+(\w+))?\s*;?\s*$`)
)

// jvmPackages open the names of the clients read: Spring's and Kafka's own.
var jvmPackages = [][]byte{[]byte("org.springframework.kafka"), []byte("org.apache.kafka.clients"), []byte("org.apache.kafka.streams")}

// UsesJVMClient says whether a file imports a client.
func UsesJVMClient(src []byte) bool {
	return slices.ContainsFunc(jvmPackages, func(pkg []byte) bool { return bytes.Contains(src, pkg) })
}

// MayHoldTopics is a cheap look at a file that may declare a constant for a topic.
func MayHoldTopics(src []byte) bool {
	return bytes.Contains(src, []byte("opic")) || bytes.Contains(src, []byte("OPIC"))
}

// NewJVM reads a file's package and imports.
func NewJVM(src []byte) *JVM {
	j := &JVM{imports: map[string]string{}}
	if m := jvmPackage.FindSubmatch(src); m != nil {
		j.pkg = string(m[1])
	}
	for _, m := range jvmImport.FindAllSubmatch(src, -1) {
		name := strings.Replace(string(m[1]), ".Companion.", ".", 1)
		switch {
		case len(m[2]) > 0:
			j.wildcards = append(j.wildcards, name)
		case len(m[3]) > 0:
			j.imports[string(m[3])] = name
		default:
			j.imports[name[strings.LastIndexByte(name, '.')+1:]] = name
		}
	}
	return j
}

// Imports says whether the file imports a simple name from a client's packages.
func (j *JVM) Imports(simple string) bool {
	full, ok := j.imports[simple]
	for _, pkg := range jvmPackages {
		if ok && strings.HasPrefix(full, string(pkg)) {
			return true
		}
		for _, w := range j.wildcards {
			if !ok && strings.HasPrefix(w, string(pkg)) {
				return true
			}
		}
	}
	return false
}

// Imported is the full name the file imports a simple name from, itself or by a wildcard.
func (j *JVM) Imported(simple string) (string, bool) {
	full, ok := j.imports[simple]
	return full, ok || len(j.wildcards) > 0
}

// Full is the full name of a constant the file declares.
func (j *JVM) Full(name string) string {
	if j.pkg == "" {
		return name
	}
	return j.pkg + "." + name
}

// Refs are the full names a constant the file does not declare may have.
func (j *JVM) Refs(name string) []string {
	name = strings.ReplaceAll(name, ".Companion.", ".")
	first, rest, qualified := strings.Cut(name, ".")
	if full, ok := j.imports[first]; ok {
		if qualified {
			return []string{full + "." + rest}
		}
		return []string{full}
	}
	out := []string{j.Full(name)}
	for _, w := range j.wildcards {
		out = append(out, w+"."+name)
	}
	if qualified {
		out = append(out, name)
	}
	return out
}

// AddType notes a declared type of a name. A name declared with several in one file keeps
// them all, and is a client only when each of them is.
func AddType(types map[string]string, name, typ string) {
	old, again := types[name]
	if again && old != typ {
		typ = old + "|" + typ
	}
	types[name] = typ
}

func (j *JVM) all(types string, client func(simple string) bool) bool {
	for _, simple := range strings.Split(types, "|") {
		if !client(simple) || !j.Imports(simple) {
			return false
		}
	}
	return true
}

// Sends reports a type whose send takes the topic first.
func (j *JVM) Sends(types string) bool {
	return j.all(types, func(simple string) bool {
		switch simple {
		case "KafkaTemplate", "KafkaOperations", "RoutingKafkaTemplate", "ReplyingKafkaTemplate", "ReactiveKafkaProducerTemplate":
			return true
		}
		return false
	})
}

// Receives reports a type whose subscribe takes the topics.
func (j *JVM) Receives(types string) bool {
	return j.all(types, func(simple string) bool { return simple == "KafkaConsumer" || simple == "Consumer" })
}

// StreamBuilt is the type given to what a chain of calls on a stream builder returns.
const StreamBuilt = "KStream"

var streamTypes = map[string]bool{
	"StreamsBuilder": true, "KStream": true, "KTable": true, "GlobalKTable": true,
	"KGroupedStream": true, "KGroupedTable": true, "CogroupedKStream": true,
	"TimeWindowedKStream": true, "SessionWindowedKStream": true, "BranchedKStream": true,
}

// Streams reports a type of the Kafka Streams DSL: a `to` or `through` at the end of a
// chain of calls on one publishes. A file need not import the type of a `var`.
func (j *JVM) Streams(types string) bool {
	for _, simple := range strings.Split(types, "|") {
		if _, imported := j.imports[simple]; !streamTypes[simple] || imported && !j.Imports(simple) {
			return false
		}
	}
	return true
}

// StreamSource reports a call that reads topics into a topology.
func (j *JVM) StreamSource(types, method string) bool {
	return types == "StreamsBuilder" && j.Imports(types) && (method == "stream" || method == "table" || method == "globalTable")
}

// StreamSink reports a method that writes a stream to a topic.
func StreamSink(method string) bool { return method == "to" || method == "through" }

// SpringValue reports whether the file's @Value is Spring's, not Lombok's.
func (j *JVM) SpringValue() bool {
	const pkg = "org.springframework.beans.factory.annotation"
	full, ok := j.imports["Value"]
	return full == pkg+".Value" || !ok && slices.Contains(j.wildcards, pkg)
}

// CollectionCalls build a collection of topics from their arguments.
var CollectionCalls = map[string]bool{
	"of": true, "asList": true, "singletonList": true, "singleton": true,
	"listOf": true, "setOf": true, "mutableListOf": true, "arrayOf": true, "arrayListOf": true, "hashSetOf": true,
}

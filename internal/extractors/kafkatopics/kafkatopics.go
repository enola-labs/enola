// Package kafkatopics turns the Kafka topics that client calls name into facts, by the
// same rules for every language whose extractor finds the calls: a topic fact per call
// site, with its direction and the symbol around it. The topic-calls binder links the two.
//
// A topic is only recorded when the repository states its name: a literal, a constant, or
// a property its Spring configuration sets. One passed in names nothing.
package kafkatopics

import (
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/enola-labs/enola/internal/facts"
)

// Until Link has every file, a call that names a constant of another one keeps the names
// it may have (propRefs), and a file's first fact holds the constants it declares.
const (
	propRefs   = "topic_refs"
	propConsts = "topic_constants"
	// propAssigned holds, on a file's first fact, the constants the file assigns.
	propAssigned = "topic_assigned"
	// propSpring marks a topic whose name is still a Spring placeholder.
	propSpring = "topic_placeholder"
)

// Call is a client call that names a topic.
type Call struct {
	Topic string
	// EnvDefault says the name is what the code falls back to when an environment variable
	// is not set.
	EnvDefault bool
	// Refs are the full names the constant holding the topic may have, best first, when
	// the file does not declare it.
	Refs []string
	// Spring says that Spring reads Topic, so a placeholder in it is a property.
	Spring  bool
	Publish bool
	Name    string // the method or annotation
	Line    int
}

// legal is what Kafka accepts as a topic name. A placeholder (`${orders.topic}`) and a text
// with a part known only at run time are not.
var legal = regexp.MustCompile(`^[A-Za-z0-9._-]{1,249}$`)

// envPrefix marks a recorded constant that is an environment variable's default. No topic
// name holds a colon.
const envPrefix = "env:"

// propTopicFrom says where a topic's name came from when that is a weaker claim than a
// constant: the default of an environment variable, or a Spring property (spring.go).
const (
	propTopicFrom = "topic_from"
	topicFromEnv  = "env_default"
)

var envRead = regexp.MustCompile(`^(System\.getenv\b|System\.getProperty\(|(System\.)?Environment\.GetEnvironmentVariable\()`)

// ReadsEnv says whether an expression reads an environment variable or a system property,
// so that the name beside it is a default.
func ReadsEnv(expr string) bool { return envRead.MatchString(expr) }

// Constant is the recorded form of a constant's value.
func Constant(value string, envDefault bool) string {
	if envDefault {
		return envPrefix + value
	}
	return value
}

// Legal says whether a name can be a topic's.
func Legal(name string) bool { return legal.MatchString(name) && strings.Trim(name, ".") != "" }

// AboutTopics says whether a constant may hold a topic: something in its full name says so.
// Every other string constant of the repository is left out.
func AboutTopics(name string) bool { return strings.Contains(strings.ToLower(name), "topic") }

// Facts returns the topic facts of a file's calls. symbols are the file's facts.
func Facts(symbols []facts.Fact, calls []Call, path, dir, language string) []facts.Fact {
	type site struct {
		topic   string
		publish bool
		line    int
	}
	seen := map[site]bool{}
	var out []facts.Fact
	for _, c := range calls {
		name := c.Topic
		placeholder := c.Spring && HasPlaceholder(name)
		if !placeholder && !Legal(name) {
			if name != "" || len(c.Refs) == 0 {
				continue
			}
			name = c.Refs[0]
		}
		if at := (site{name, c.Publish, c.Line}); seen[at] {
			continue
		} else {
			seen[at] = true
		}
		operation, role := facts.MessagingOperationSubscribe, facts.MessagingRoleConsumer
		if c.Publish {
			operation, role = facts.MessagingOperationPublish, facts.MessagingRoleProducer
		}
		props := map[string]any{
			"storage_kind": facts.StorageKindTopic, facts.PropMessaging: "kafka",
			facts.PropMessagingRole: role, facts.PropMessagingOperation: operation,
			facts.PropSource: facts.MessagingSourceKafkaCall(language),
			"language":       language, "call": c.Name,
		}
		if symbol := symbolAt(symbols, c.Line); symbol != "" {
			props["code_symbol"] = symbol
		}
		switch {
		case placeholder:
			props[propSpring] = true
		case c.Topic == "":
			props[propRefs] = c.Refs
		case c.EnvDefault:
			props[propTopicFrom] = topicFromEnv
		}
		out = append(out, facts.Fact{
			Kind: facts.KindStorage, Name: name, File: path, Line: c.Line, Props: props,
			Relations: []facts.Relation{{Kind: facts.RelDeclares, Target: dir}},
		})
	}
	return out
}

// symbolAt is the name of the innermost symbol around a line.
func symbolAt(symbols []facts.Fact, line int) string {
	name, span := "", 0
	for i := range symbols {
		s := &symbols[i]
		if s.Kind != facts.KindSymbol || line < s.Line || line > s.EndLine {
			continue
		}
		if size := s.EndLine - s.Line; name == "" || size <= span {
			name, span = s.Name, size
		}
	}
	return name
}

// SetConstants records the constants a file declares, by full name.
func SetConstants(symbols []facts.Fact, consts map[string]string) {
	kept := map[string]string{}
	for name, value := range consts {
		if AboutTopics(name) && (Legal(strings.TrimPrefix(value, envPrefix)) || HasPlaceholder(value)) {
			kept[name] = value
		}
	}
	if len(symbols) > 0 && len(kept) > 0 {
		symbols[0].SetProp(propConsts, kept)
	}
}

// SetAssigned records the full names of the constants a file assigns. What such a one holds
// is then not what its declaration says.
func SetAssigned(symbols []facts.Fact, names []string) {
	names = slices.DeleteFunc(names, func(name string) bool { return !AboutTopics(name) })
	if len(symbols) > 0 && len(names) > 0 {
		symbols[0].SetProp(propAssigned, names)
	}
}

// Link names the topics written as a constant of another file, and drops the calls whose
// constant the repository does not declare. properties, if any, give the topics named by a
// Spring placeholder.
func Link(ff []facts.Fact, properties *Properties) []facts.Fact {
	consts, pending := map[string]string{}, false
	var assigned []string
	for i := range ff {
		if found, ok := ff[i].PropAny(propConsts).(map[string]string); ok {
			ff[i].DelProp(propConsts)
			maps.Copy(consts, found)
		}
		if names, ok := ff[i].PropAny(propAssigned).([]string); ok {
			ff[i].DelProp(propAssigned)
			assigned = append(assigned, names...)
		}
		pending = pending || ff[i].Kind == facts.KindStorage && (len(ff[i].PropStrings(propRefs)) > 0 || ff[i].PropBool(propSpring))
	}
	if !pending {
		return ff
	}
	for _, name := range assigned {
		delete(consts, name)
	}
	out := ff[:0]
	for i := range ff {
		refs := []string(nil)
		if ff[i].Kind == facts.KindStorage {
			refs = ff[i].PropStrings(propRefs)
		}
		if len(refs) > 0 {
			at := slices.IndexFunc(refs, func(ref string) bool { return consts[ref] != "" })
			if at < 0 {
				continue
			}
			name, env := strings.CutPrefix(consts[refs[at]], envPrefix)
			ff[i].Name = name
			ff[i].DelProp(propRefs)
			if env {
				ff[i].SetProp(propTopicFrom, topicFromEnv)
			}
		}
		if ff[i].Kind == facts.KindStorage && (ff[i].PropBool(propSpring) || len(refs) > 0 && HasPlaceholder(ff[i].Name)) {
			name, from, ok := properties.Resolve(ff[i].Name, ff[i].File)
			if !ok || !Legal(name) {
				continue
			}
			ff[i].Name = name
			ff[i].DelProp(propSpring)
			ff[i].SetProp(propTopicFrom, from)
		}
		out = append(out, ff[i])
	}
	clear(ff[len(out):])
	return out
}

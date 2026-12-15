package kotlinextractor

import (
	"slices"
	"strings"

	"github.com/enola-labs/enola/internal/extractors/jvmsrc"
	"github.com/enola-labs/enola/internal/facts"
	sitter "github.com/enola-labs/enola/internal/treesitter"
)

// Container-managed stereotypes. A class the container finds by scanning for its
// annotation is instantiated by the container, and the methods it dispatches to
// (an exception handler, an event listener, a request mapping) are called by it: no
// code of the repository names the class. The props match the Java extractor's
// (javaextractor/spring.go), which the dead-code check reads as an entry point.
//
// Annotations are matched by simple name, and the simple names are common ones: a
// Dagger component is a @Component too, and a project can declare its own @Service.
// So the annotation must be imported from the container's packages, by name or with
// a wildcard; an unimported one is someone else's.

const springPackage = "org.springframework."

// springStereotypes maps a stereotype annotation to its component role, most
// specific first: a @RestController is also a @Controller, and both are components.
var springStereotypes = []struct{ annotation, role string }{
	{"RestController", "controller"},
	{"Controller", "controller"},
	{"Service", "service"},
	{"Repository", "repository"},
	{"Configuration", "configuration"},
	{"SpringBootApplication", "configuration"},
	{"SpringBootConfiguration", "configuration"},
	{"AutoConfiguration", "configuration"},
	{"RestControllerAdvice", "controller_advice"},
	{"ControllerAdvice", "controller_advice"},
	{"Component", "component"},
}

// springDataRepositories are the repository interfaces the container implements
// for an interface extending one.
var springDataRepositories = map[string]bool{
	"JpaRepository": true, "CrudRepository": true, "PagingAndSortingRepository": true,
	"ReactiveCrudRepository": true, "CoroutineCrudRepository": true, "MongoRepository": true,
	"ListCrudRepository": true, "Repository": true,
}

// addSpringProps tags a class or interface with the stereotype it carries, when
// the annotation is the container's.
func (w *astWalker) addSpringProps(f *facts.Fact, symbolKind string, annotations, supertypes []string) {
	if symbolKind == facts.SymbolClass {
		for _, s := range springStereotypes {
			if containsAnnotation(annotations, s.annotation) && w.fromSpring(s.annotation) {
				f.SetProp("framework", "spring")
				f.SetProp("component", s.role)
				// A container's @Component is not a Dagger component.
				f.DelProp("di_component")
				return
			}
		}
		for _, s := range jvmsrc.AxonStereotypes {
			if containsAnnotation(annotations, s.Annotation) && w.fromPackage(s.Annotation, jvmsrc.AxonPackage) {
				f.SetProp("framework", "spring")
				f.SetProp("component", s.Role)
				return
			}
		}
	}
	if symbolKind == facts.SymbolInterface {
		for _, st := range supertypes {
			if springDataRepositories[st] && w.fromSpring(st) {
				f.SetProp("framework", "spring")
				f.SetProp("component", "repository")
				return
			}
		}
	}
}

// fromSpring reports whether the file imports simple from the container's
// packages, by its name or through a wildcard.
func (w *astWalker) fromSpring(simple string) bool {
	return w.fromPackage(simple, springPackage) // jmh.go
}

// --- request mappings and the methods the container calls ---

// springScope is what a class tells its methods: whether the container routes
// requests to them, under which base path, and which of their annotations it
// reads. Every type pushes one (pushType), so a nested class or object starts
// from nothing.
type springScope struct {
	controller  bool   // @Controller/@RestController: mappings are routes
	handlerHost bool   // a controller or an advice: @ExceptionHandler is read
	beanHost    bool   // any stereotype: @Bean, @EventListener, @Scheduled are read
	listener    bool   // a class-level @KafkaListener/@RabbitListener: its handlers are called
	aspect      bool   // an @Aspect: Spring AOP runs its advice
	basePath    string // the class-level @RequestMapping path
	baseUnknown bool   // the base path names a constant this file does not declare
}

// springMappingVerbs maps a method-level mapping annotation to its HTTP verb.
var springMappingVerbs = map[string]string{
	"GetMapping": "GET", "PostMapping": "POST", "PutMapping": "PUT",
	"DeleteMapping": "DELETE", "PatchMapping": "PATCH",
}

// springBeanHostCalls are the method annotations the container reads on any bean:
// it calls the method when an event is published, a schedule fires or a message
// arrives on the queue or topic the listener names.
var springBeanHostCalls = []string{
	"EventListener", "TransactionalEventListener", "Scheduled",
	"KafkaListener", "RabbitListener", "JmsListener", "SqsListener",
}

// springListenerClasses are the listener annotations that may stand on a class
// instead, which then delivers each message to the method springListenerHandlers
// marks for its payload type.
var springListenerClasses = []string{"KafkaListener", "RabbitListener"}

var springListenerHandlers = []string{"KafkaHandler", "RabbitHandler"}

// springAdviceAnnotations are the AspectJ advice and pointcut annotations Spring
// AOP reads off an @Aspect class.
var springAdviceAnnotations = []string{"Pointcut", "Before", "After", "AfterReturning", "AfterThrowing", "Around"}

// containerCalled reports whether a method carries an annotation the container
// calls it through that this file imports from the container's own package: an
// Axon message handler, or an injection method (@Autowired, @Inject).
func (w *astWalker) containerCalled(annotations []string) bool {
	for _, a := range jvmsrc.AxonHandlers {
		if containsAnnotation(annotations, a) && w.fromPackage(a, jvmsrc.AxonPackage) {
			return true
		}
	}
	for _, m := range jvmsrc.InjectionMethods {
		if containsAnnotation(annotations, m.Annotation) && w.fromPackage(m.Annotation, m.Package) {
			return true
		}
	}
	return false
}

func containsAnyAnnotation(annotations []string, names []string) bool {
	return slices.ContainsFunc(names, func(a string) bool { return containsAnnotation(annotations, a) })
}

// markSpringEntryMeta marks an annotation class whose own annotations include an
// entry annotation: Spring reads it as that annotation (jvmsrc.ResolveSpringEntryMeta).
func markSpringEntryMeta(f *facts.Fact, annotations []string) {
	if containsAnyAnnotation(annotations, springBeanHostCalls) {
		f.SetProp(jvmsrc.PropSpringEntryMeta, true)
	}
}

// ktAnnotation is one annotation with its arguments' value nodes: positional in
// order, named by name.
type ktAnnotation struct {
	name       string
	positional []*sitter.Node
	named      map[string]*sitter.Node
}

// parseKtAnnotations reads the annotations of a modifiers node with their arguments.
func parseKtAnnotations(modifiers *sitter.Node, src []byte) []ktAnnotation {
	if modifiers == nil {
		return nil
	}
	var nodes []*sitter.Node
	for i := uint(0); i < modifiers.ChildCount(); i++ {
		nodes = append(nodes, modifiers.Child(i))
	}
	return parseKtAnnotationNodes(nodes, src)
}

// parseKtAnnotationNodes reads annotation nodes with their arguments; other nodes
// are skipped.
func parseKtAnnotationNodes(nodes []*sitter.Node, src []byte) []ktAnnotation {
	var out []ktAnnotation
	for _, c := range nodes {
		if kindOf(c) != "annotation" {
			continue
		}
		a := ktAnnotation{named: map[string]*sitter.Node{}}
		if ut := findChildByKind(c, "user_type"); ut != nil {
			a.name = lastTypeIdentifier(ut, src)
		} else if ci := findChildByKind(c, "constructor_invocation"); ci != nil {
			a.name = lastTypeIdentifier(firstTypeChild(ci), src)
			if args := findChildByKind(ci, "value_arguments"); args != nil {
				for j := uint(0); j < args.NamedChildCount(); j++ {
					arg := args.NamedChild(j)
					if kindOf(arg) != "value_argument" || arg.NamedChildCount() == 0 {
						continue
					}
					if arg.NamedChildCount() >= 2 && kotlinIsIdentifier(arg.NamedChild(0)) {
						a.named[nodeText(arg.NamedChild(0), src)] = arg.NamedChild(arg.NamedChildCount() - 1)
					} else {
						a.positional = append(a.positional, arg.NamedChild(0))
					}
				}
			}
		}
		if a.name != "" {
			out = append(out, a)
		}
	}
	return out
}

// mappingPaths returns the paths a mapping annotation names, and false when one of
// them is written in a way this file cannot resolve (a constant of another file).
// No path at all is the empty path: the class's base path itself.
func (w *astWalker) mappingPaths(a ktAnnotation) ([]string, bool) {
	var v *sitter.Node
	switch {
	case len(a.positional) > 0:
		v = a.positional[0]
	case a.named["value"] != nil:
		v = a.named["value"]
	case a.named["path"] != nil:
		v = a.named["path"]
	default:
		return []string{""}, true
	}
	var out []string
	elems := []*sitter.Node{v}
	if kindOf(v) == "collection_literal" {
		elems = nil
		for i := uint(0); i < v.NamedChildCount(); i++ {
			elems = append(elems, v.NamedChild(i))
		}
	}
	for _, e := range elems {
		p, ok := w.constantString(e)
		if !ok {
			return nil, false
		}
		out = append(out, p)
	}
	if len(out) == 0 {
		return []string{""}, true
	}
	return out, true
}

// constantString evaluates a string expression from literals, `+` and the string
// constants the file declares.
func (w *astWalker) constantString(n *sitter.Node) (string, bool) {
	switch kindOf(n) {
	case "string_literal":
		text := strings.Trim(nodeText(n, w.src), `"`)
		if strings.Contains(text, "$") {
			text = substituteConsts(text, w.fileConsts())
		}
		return text, !strings.Contains(text, "$")
	case "identifier", "simple_identifier":
		v, ok := w.fileConsts()[nodeText(n, w.src)]
		return v, ok
	case "binary_expression":
		l, r := n.ChildByFieldName("left"), n.ChildByFieldName("right")
		if l == nil || r == nil {
			return "", false
		}
		if op := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(nodeText(n, w.src), nodeText(l, w.src)), nodeText(r, w.src))); op != "+" {
			return "", false
		}
		ls, ok := w.constantString(l)
		if !ok {
			return "", false
		}
		rs, ok := w.constantString(r)
		return ls + rs, ok
	case "parenthesized_expression":
		if n.NamedChildCount() == 1 {
			return w.constantString(n.NamedChild(0))
		}
	}
	return "", false
}

func (w *astWalker) fileConsts() map[string]string {
	if !w.constsRead {
		w.consts, w.constsRead = fileStringConsts(w.src), true
	}
	return w.consts
}

// requestMappingVerbs returns the verbs a @RequestMapping's method argument names,
// or ALL when it names none.
func (w *astWalker) requestMappingVerbs(a ktAnnotation) []string {
	v := a.named["method"]
	if v == nil {
		return []string{"ALL"}
	}
	elems := []*sitter.Node{v}
	if kindOf(v) == "collection_literal" {
		elems = nil
		for i := uint(0); i < v.NamedChildCount(); i++ {
			elems = append(elems, v.NamedChild(i))
		}
	}
	var out []string
	for _, e := range elems {
		text := nodeText(e, w.src)
		if i := strings.LastIndexByte(text, '.'); i >= 0 {
			text = text[i+1:]
		}
		if text = strings.TrimSpace(text); text != "" {
			out = append(out, text)
		}
	}
	if len(out) == 0 {
		return []string{"ALL"}
	}
	return out
}

// setSpringScope fills the scope pushType gave a class, from the stereotype
// addSpringProps tagged it with and its own annotations.
func (w *astWalker) setSpringScope(f *facts.Fact, modifiers *sitter.Node, split *pendingAnnotations) {
	w.setSpringScopeFrom(f, append(parseKtAnnotations(modifiers, w.src), splitKtAnnotations(split, w.src)...))
}

// splitKtAnnotations reads annotations the grammar split off the declaration. The
// arguments of the last one come out as an expression after it:
// `@RequestMapping("api/files")` as an annotation and `("api/files")`.
func splitKtAnnotations(split *pendingAnnotations, src []byte) []ktAnnotation {
	if split == nil {
		return nil
	}
	out := parseKtAnnotationNodes(split.nodes, src)
	if n := len(split.nodes); n > 0 && len(out) > 0 {
		last := &out[len(out)-1]
		if arg := split.nodes[n-1]; kindOf(arg) == "parenthesized_expression" && arg.NamedChildCount() == 1 &&
			len(last.positional) == 0 && len(last.named) == 0 {
			last.positional = []*sitter.Node{arg.NamedChild(0)}
		}
	}
	return out
}

func (w *astWalker) setSpringScopeFrom(f *facts.Fact, annotations []ktAnnotation) {
	if len(w.springStack) == 0 {
		return
	}
	// A class-level listener delivers to its handlers on a bean that inherits them
	// too, so it is read on any class.
	listener := slices.ContainsFunc(annotations, func(a ktAnnotation) bool { return slices.Contains(springListenerClasses, a.name) })
	// AspectJ's annotation, read whether or not a stereotype makes the class a bean
	// (an aspect may be registered with @Bean), as the Java extractor reads it.
	aspect := slices.ContainsFunc(annotations, func(a ktAnnotation) bool { return a.name == "Aspect" })
	role := f.PropString("component")
	if role == "" || f.PropString("framework") != "spring" {
		w.springStack[len(w.springStack)-1] = springScope{listener: listener, aspect: aspect}
		return
	}
	s := springScope{
		controller:  role == "controller",
		handlerHost: role == "controller" || role == "controller_advice",
		beanHost:    true,
		listener:    listener,
		aspect:      aspect,
	}
	for _, a := range annotations {
		if a.name == "RequestMapping" {
			paths, ok := w.mappingPaths(a)
			if !ok {
				s.baseUnknown = true
			} else if len(paths) > 0 {
				s.basePath = paths[0]
			}
		}
	}
	w.springStack[len(w.springStack)-1] = s
}

// springMethod marks a method the container calls and emits the routes a
// controller method's mappings declare, each handled by the method.
func (w *astWalker) springMethod(f *facts.Fact, modifiers *sitter.Node, annotations []string, line int) {
	if len(w.springStack) == 0 {
		return
	}
	s := w.springStack[len(w.springStack)-1]
	switch {
	case s.beanHost && containsAnnotation(annotations, "Bean"):
		f.SetProp("di_provider", true)
	case s.handlerHost && containsAnnotation(annotations, "ExceptionHandler"),
		s.aspect && containsAnyAnnotation(annotations, springAdviceAnnotations):
		// Runs inside a request or a call another entry began.
		f.SetProp("framework_registered", true)
		f.SetProp(facts.PropFrameworkCallback, true)
	case containsAnyAnnotation(annotations, springBeanHostCalls) ||
		(s.listener && containsAnyAnnotation(annotations, springListenerHandlers)) ||
		w.containerCalled(annotations):
		if s.beanHost {
			f.SetProp("framework_registered", true)
		} else {
			// A bean may inherit it: decided once the subclasses are known.
			f.SetProp(jvmsrc.PropSpringEntryUnscoped, true)
		}
	}
	if !s.controller {
		return
	}
	mapped := false
	for _, a := range parseKtAnnotations(modifiers, w.src) {
		var verbs []string
		if v, ok := springMappingVerbs[a.name]; ok {
			verbs = []string{v}
		} else if a.name == "RequestMapping" {
			verbs = w.requestMappingVerbs(a)
		} else {
			continue
		}
		mapped = true
		paths, ok := w.mappingPaths(a)
		if !ok || s.baseUnknown {
			continue
		}
		for _, p := range paths {
			for _, verb := range verbs {
				w.out = append(w.out, facts.Fact{
					Kind: facts.KindRoute,
					Name: facts.JoinRoutePath(s.basePath, p),
					File: w.relFile,
					Line: line,
					Props: map[string]any{
						"method":    verb,
						"framework": "spring",
						"language":  "kotlin",
						"handler":   f.Name,
					},
					Relations: []facts.Relation{
						{Kind: facts.RelDeclares, Target: w.dir},
						{Kind: facts.RelHandledBy, Target: f.Name},
					},
				})
			}
		}
	}
	// A mapping whose path names another file's constant is still one the
	// dispatcher routes to; only its path is unknown here.
	if mapped && f.PropString("framework_registered") == "" {
		f.SetProp("framework_registered", true)
	}
}

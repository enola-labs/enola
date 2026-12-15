package javaextractor

import (
	"strings"

	"github.com/enola-labs/enola/internal/extractors/jvmsrc"
	"github.com/enola-labs/enola/internal/facts"
	sitter "github.com/enola-labs/enola/internal/treesitter"
)

// javaAnnotation is a parsed annotation with its simple name and (string-valued)
// arguments. Non-string argument values (e.g. RequestMethod.GET) are kept as their
// trailing identifier.
type javaAnnotation struct {
	name       string            // simple name, e.g. "RequestMapping"
	positional []string          // positional argument values, e.g. @GetMapping("/x")
	named      map[string]string // key=value arguments, e.g. value="/x", method="GET"
}

// parseAnnotations extracts the annotations from a `modifiers` node.
func parseAnnotations(modifiers *sitter.Node, src []byte) []javaAnnotation {
	if modifiers == nil {
		return nil
	}
	var out []javaAnnotation
	for i := uint(0); i < uint(modifiers.ChildCount()); i++ {
		c := modifiers.Child(i)
		switch kindOf(c) {
		case "marker_annotation":
			if n := annotationSimpleName(c, src); n != "" {
				out = append(out, javaAnnotation{name: n})
			}
		case "annotation":
			ann := javaAnnotation{name: annotationSimpleName(c, src), named: map[string]string{}}
			if args := findChildByKind(c, "annotation_argument_list"); args != nil {
				parseAnnotationArgs(args, src, &ann)
			}
			if ann.name != "" {
				out = append(out, ann)
			}
		}
	}
	return out
}

func annotationSimpleName(node *sitter.Node, src []byte) string {
	nameNode := node.ChildByFieldName("name")
	if nameNode == nil {
		return ""
	}
	return lastTypeComponent(nodeText(nameNode, src))
}

func parseAnnotationArgs(args *sitter.Node, src []byte, ann *javaAnnotation) {
	for i := uint(0); i < uint(args.ChildCount()); i++ {
		c := args.Child(i)
		switch kindOf(c) {
		case "element_value_pair":
			key := c.ChildByFieldName("key")
			val := c.ChildByFieldName("value")
			if key != nil && val != nil {
				ann.named[nodeText(key, src)] = annotationValue(val, src)
			}
		case "string_literal", "field_access", "identifier", "element_value_array_initializer", "scoped_identifier":
			ann.positional = append(ann.positional, annotationValue(c, src))
		}
	}
}

// annotationValue renders an annotation argument value as a string: string literals
// are unquoted; everything else keeps its trailing identifier (so RequestMethod.GET
// becomes "GET").
func annotationValue(node *sitter.Node, src []byte) string {
	switch kindOf(node) {
	case "string_literal":
		return strings.Trim(nodeText(node, src), `"`)
	case "field_access", "scoped_identifier":
		return lastTypeComponent(nodeText(node, src))
	case "element_value_array_initializer", "array_initializer":
		// Join the trailing identifiers of each element, e.g. {GET, POST}.
		var parts []string
		for i := uint(0); i < uint(node.ChildCount()); i++ {
			c := node.Child(i)
			if c.IsNamed() {
				parts = append(parts, annotationValue(c, src))
			}
		}
		return strings.Join(parts, ",")
	default:
		return strings.TrimSpace(nodeText(node, src))
	}
}

func hasAnnotation(anns []javaAnnotation, names ...string) bool {
	for _, a := range anns {
		for _, n := range names {
			if a.name == n {
				return true
			}
		}
	}
	return false
}

func findAnnotation(anns []javaAnnotation, name string) *javaAnnotation {
	for i := range anns {
		if anns[i].name == name {
			return &anns[i]
		}
	}
	return nil
}

// --- component classification ---

// classifyComponent tags a type symbol fact with framework/component props for
// Spring stereotypes and Dubbo SPI. It mutates f.Props in place.
func classifyComponent(f *facts.Fact, name string, annotations []javaAnnotation, supertypes []string) {
	// Dagger/Hilt DI infrastructure. Dagger @Component/@Subcomponent are declared
	// on INTERFACES, whereas Spring stereotypes are always concrete classes — so a
	// @Component on an interface is Dagger, not Spring. This disambiguates the
	// simple-name collision between dagger.Component and springframework…Component
	// (annotations are matched by simple name) and keeps DI wiring out of the
	// domain-architecture metrics. @Module classes are DI wiring regardless of kind.
	if hasAnnotation(annotations, "Module") {
		f.SetProp("di_module", true)
	}
	if f.PropAny("symbol_kind") == facts.SymbolInterface &&
		(hasAnnotation(annotations, "Component") || hasAnnotation(annotations, "Subcomponent")) {
		f.SetProp("di_component", true)
		return // do NOT fall through to the Spring stereotype switch (avoids mislabel)
	}

	switch {
	case hasAnnotation(annotations, "RestController"):
		f.SetProp("framework", "spring")
		f.SetProp("component", "controller")
	case hasAnnotation(annotations, "Controller"):
		f.SetProp("framework", "spring")
		f.SetProp("component", "controller")
	case hasAnnotation(annotations, "Service"):
		f.SetProp("framework", "spring")
		f.SetProp("component", "service")
	case hasAnnotation(annotations, "Repository"):
		f.SetProp("framework", "spring")
		f.SetProp("component", "repository")
	case hasAnnotation(annotations, "Configuration", "SpringBootApplication", "SpringBootConfiguration", "AutoConfiguration"):
		// @SpringBootApplication, @SpringBootConfiguration and @AutoConfiguration are meta-annotated
		// @Configuration: the class is the container's, not the application's.
		f.SetProp("framework", "spring")
		f.SetProp("component", "configuration")
	case hasAnnotation(annotations, "ControllerAdvice", "RestControllerAdvice"):
		// Meta-annotated @Component; the dispatcher calls its handlers.
		f.SetProp("framework", "spring")
		f.SetProp("component", "controller_advice")
	case hasAnnotation(annotations, "Component"):
		f.SetProp("framework", "spring")
		f.SetProp("component", "component")
	}

	// Dubbo SPI extension mechanism.
	if hasAnnotation(annotations, "SPI") {
		f.SetProp("framework", "dubbo")
		f.SetProp("dubbo_spi", true)
	}
	if hasAnnotation(annotations, "Activate") {
		f.SetProp("dubbo_activate", true)
		if f.PropAny("framework") == nil {
			f.SetProp("framework", "dubbo")
		}
	}
	if hasAnnotation(annotations, "DubboService") {
		f.SetProp("framework", "dubbo")
		f.SetProp("component", "service")
	}

	// Runtime classpath-scanned plugin annotations: the class is discovered and
	// instantiated by the framework scanning for the annotation, never referenced by
	// its own name in code — an entry point, not dead code. Currently ThingsBoard's
	// @RuleNode (rule-engine nodes); the `scanned_plugin` prop is generic so other
	// scanned-plugin annotations can join it.
	if hasAnnotation(annotations, "RuleNode") {
		f.SetProp("scanned_plugin", true)
	}

	// Spring Data repository interface (extends JpaRepository/CrudRepository/...).
	if isSpringDataRepository(supertypes) {
		f.SetProp("framework", "spring")
		f.SetProp("component", "repository")
	}
}

func isSpringDataRepository(supertypes []string) bool {
	for _, s := range supertypes {
		switch s {
		case "JpaRepository", "CrudRepository", "PagingAndSortingRepository",
			"ReactiveCrudRepository", "MongoRepository", "Repository":
			return true
		}
	}
	return false
}

// --- JPA / storage ---

// detectJpaStorage emits a KindStorage fact for JPA entities, Spring @Repository
// classes, and Spring Data repository interfaces.
func detectJpaStorage(name string, annotations []javaAnnotation, relFile string, line int, dir string) *facts.Fact {
	var storageKind, framework string
	switch {
	case hasAnnotation(annotations, "Entity"):
		storageKind, framework = "entity", "jpa"
	case hasAnnotation(annotations, "Repository"):
		storageKind, framework = "repository", "spring-data"
	default:
		return nil
	}

	f := &facts.Fact{
		Kind: facts.KindStorage,
		Name: dir + "." + name,
		File: relFile,
		Line: line,
		Props: map[string]any{
			"storage_kind": storageKind,
			"language":     "java",
			"framework":    framework,
		},
		Relations: []facts.Relation{
			{Kind: facts.RelDeclares, Target: dir},
		},
	}
	// @Table(name="...") or @Entity(name="...") → table name.
	if t := findAnnotation(annotations, "Table"); t != nil {
		if tn := t.named["name"]; tn != "" {
			f.SetProp("table", tn)
		} else if len(t.positional) > 0 {
			f.SetProp("table", t.positional[0])
		}
	}
	return f
}

// --- Spring MVC routes ---

func isSpringController(annotations []javaAnnotation) bool {
	return hasAnnotation(annotations, "RestController", "Controller")
}

// requestMappingPath returns the base path declared by a class-level @RequestMapping
// (its value/path argument), or "" when absent.
func requestMappingPath(annotations []javaAnnotation) string {
	rm := findAnnotation(annotations, "RequestMapping")
	if rm == nil {
		return ""
	}
	return mappingPath(rm)
}

// mappingMethods maps a method-level mapping annotation to its HTTP verb(s).
var mappingMethods = map[string]string{
	"GetMapping":    "GET",
	"PostMapping":   "POST",
	"PutMapping":    "PUT",
	"DeleteMapping": "DELETE",
	"PatchMapping":  "PATCH",
}

// springRouteFacts emits a KindRoute fact for each HTTP method a controller method
// handles, combining the class base path with the method-level mapping path.
//
// handler is the annotated method's own symbol name, which handleMethod emits
// unconditionally beside these routes, so each route names it with handled_by.
func springRouteFacts(basePath string, methodAnns []javaAnnotation, relFile string, line int, dir, handler string) []facts.Fact {
	var out []facts.Fact
	for _, a := range methodAnns {
		var methods []string
		var sub string
		if verb, ok := mappingMethods[a.name]; ok {
			methods = []string{verb}
			sub = mappingPath(&a)
		} else if a.name == "RequestMapping" {
			methods = requestMappingVerbs(&a)
			sub = mappingPath(&a)
		} else {
			continue
		}
		full := facts.JoinRoutePath(basePath, sub)
		for _, m := range methods {
			out = append(out, facts.Fact{
				Kind: facts.KindRoute,
				Name: full,
				File: relFile,
				Line: line,
				Props: map[string]any{
					"method":    m,
					"framework": "spring",
					"language":  "java",
					"handler":   handler,
				},
				Relations: []facts.Relation{
					{Kind: facts.RelDeclares, Target: dir},
					{Kind: facts.RelHandledBy, Target: handler},
				},
			})
		}
	}
	return out
}

// mappingPath extracts the path from a mapping annotation: a positional value,
// value=, or path= argument.
func mappingPath(a *javaAnnotation) string {
	if len(a.positional) > 0 {
		return firstPath(a.positional[0])
	}
	if v := a.named["value"]; v != "" {
		return firstPath(v)
	}
	if v := a.named["path"]; v != "" {
		return firstPath(v)
	}
	return ""
}

// firstPath returns the first entry of a possibly comma-joined path list.
func firstPath(s string) string {
	if i := strings.IndexByte(s, ','); i >= 0 {
		return s[:i]
	}
	return s
}

// requestMappingVerbs returns the HTTP methods named by a @RequestMapping's
// method= argument, defaulting to "ALL" when unspecified.
func requestMappingVerbs(a *javaAnnotation) []string {
	m := a.named["method"]
	if m == "" {
		return []string{"ALL"}
	}
	var out []string
	for _, part := range strings.Split(m, ",") {
		if v := strings.TrimSpace(part); v != "" {
			out = append(out, v)
		}
	}
	if len(out) == 0 {
		return []string{"ALL"}
	}
	return out
}

// springAdviceAnnotations are the AspectJ advice and pointcut annotations Spring
// AOP reads off an @Aspect class.
var springAdviceAnnotations = []string{"Pointcut", "Before", "After", "AfterReturning", "AfterThrowing", "Around"}

// springBeanHostCalls are the method annotations Spring reads on any bean it scans:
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

// classifyAxon tags a class carrying one of Axon's Spring stereotypes, imported from
// Axon, with the role it takes, unless a Spring stereotype already gave it one.
func (w *astWalker) classifyAxon(f *facts.Fact, annotations []javaAnnotation) {
	if f.PropString("component") != "" || f.PropAny("symbol_kind") != facts.SymbolClass {
		return
	}
	for _, s := range jvmsrc.AxonStereotypes {
		if hasAnnotation(annotations, s.Annotation) && w.importedFrom(s.Annotation, jvmsrc.AxonPackage) {
			f.SetProp("framework", "spring")
			f.SetProp("component", s.Role)
			return
		}
	}
}

// containerCalled reports whether a method carries an annotation the container calls
// it through, imported from the container's own package: an Axon message handler, or
// an injection method (@Autowired, @Inject). An injected constructor is not one: it
// is how the container instantiates the class, which the class's stereotype and its
// injects edges already account for. An Axon @CommandHandler constructor is a
// handler: it creates the aggregate from the command.
func (w *astWalker) containerCalled(annotations []javaAnnotation, constructor bool) bool {
	for _, a := range jvmsrc.AxonHandlers {
		if hasAnnotation(annotations, a) && w.importedFrom(a, jvmsrc.AxonPackage) {
			return true
		}
	}
	if constructor {
		return false
	}
	for _, m := range jvmsrc.InjectionMethods {
		if hasAnnotation(annotations, m.Annotation) && w.importedFrom(m.Annotation, m.Package) {
			return true
		}
	}
	return false
}

// importedFrom reports whether the file imports simple from a package under
// prefix, by its name or through a wildcard. A name imported from elsewhere is not.
func (w *astWalker) importedFrom(simple, prefix string) bool {
	if q, ok := w.importMap[simple]; ok {
		return strings.HasPrefix(q, prefix)
	}
	for _, wc := range w.wildcards {
		if strings.HasPrefix(wc+".", prefix) {
			return true
		}
	}
	return false
}

// springCalledMethod marks a method Spring calls and the application does not,
// given the scope of its class: a @Bean factory on a class Spring scans, an
// @ExceptionHandler on an advice or a controller, an advice or pointcut on an
// @Aspect, and an event listener, a scheduled method or a message listener on a
// class Spring scans. Each annotation counts only on the class whose own annotation
// makes Spring read it: a @Before on a plain class is JUnit's, not an advice.
//
// An entry method on a class Spring does not scan may still run on a bean that
// inherits it, which only the repository-wide pass can tell
// (jvmsrc.ResolveSpringEntryMeta).
//
// containerCalled says the method carries an annotation the container calls it
// through, imported from the container's package (astWalker.containerCalled): it
// counts as an entry annotation.
func springCalledMethod(f *facts.Fact, rs *routeScope, annotations []javaAnnotation, containerCalled bool) {
	if rs == nil {
		return
	}
	entry := hasAnnotation(annotations, springBeanHostCalls...) ||
		(rs.listenerHost && hasAnnotation(annotations, springListenerHandlers...)) ||
		containerCalled
	switch {
	case rs.springBeanHost && hasAnnotation(annotations, "Bean"):
		f.SetProp("di_provider", true)
	case rs.springHandlerHost && hasAnnotation(annotations, "ExceptionHandler"),
		rs.isAspect && hasAnnotation(annotations, springAdviceAnnotations...):
		// Runs inside a request or a call another entry began.
		f.SetProp("framework_registered", true)
		f.SetProp(facts.PropFrameworkCallback, true)
	case entry && rs.springBeanHost:
		f.SetProp("framework_registered", true)
	case entry:
		f.SetProp(jvmsrc.PropSpringEntryUnscoped, true)
	}
}

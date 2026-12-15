package jvmsrc

// Axon Framework dispatches commands, events and queries to the methods annotated
// for them, by message type: no code of the repository calls a handler, as none
// calls a Spring @EventListener. With axon-spring, @Aggregate and @Saga are Spring
// stereotypes (meta-annotated @Component): Spring registers the class and Axon
// calls its handlers. The simple names are common ones (Bukkit has an @EventHandler
// too), so an extractor counts them only when the file imports them from Axon.

// AxonPackage is the package prefix the Axon annotations are imported from.
const AxonPackage = "org.axonframework."

// AxonStereotypes maps Axon's Spring stereotype annotations to the component role
// the class takes, matched like Spring's own.
var AxonStereotypes = []struct{ Annotation, Role string }{
	{"Aggregate", "aggregate"},
	{"Saga", "saga"},
}

// AxonHandlers are the method annotations Axon dispatches messages through.
var AxonHandlers = []string{
	"CommandHandler", "EventHandler", "EventSourcingHandler", "QueryHandler",
	"SagaEventHandler", "DeadlineHandler", "ResetHandler",
}

// InjectionMethods are the method annotations the container calls a bean's method
// through while it injects the bean's dependencies.
var InjectionMethods = []struct{ Annotation, Package string }{
	{"Autowired", "org.springframework."},
	{"Inject", "javax.inject."},
	{"Inject", "jakarta.inject."},
}

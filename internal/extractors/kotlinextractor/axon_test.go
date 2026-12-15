package kotlinextractor

import "testing"

// Axon dispatches to its handlers by message type, @Aggregate and @Saga are Spring
// stereotypes, and Spring calls an @Autowired method while it injects the bean
// (#766). An annotation of the same simple name from elsewhere is not Axon's.
func TestAxonHandlersAndInjectionMethodsAreRegistered(t *testing.T) {
	ff := extractKotlinRepo(t, map[string]string{
		"src/main/kotlin/app/Order.kt": `package app

import org.axonframework.commandhandling.CommandHandler
import org.axonframework.eventsourcing.EventSourcingHandler
import org.axonframework.eventhandling.EventHandler
import org.axonframework.queryhandling.QueryHandler
import org.axonframework.modelling.saga.SagaEventHandler
import org.axonframework.modelling.saga.StartSaga
import org.axonframework.spring.stereotype.Aggregate
import org.axonframework.spring.stereotype.Saga
import org.springframework.stereotype.Component

@Aggregate
class OrderAggregate() {
    @CommandHandler fun handle(cmd: String) {}
    @EventSourcingHandler fun on(e: Int) {}
    fun plain() {}
}

@Component
class OrderProjection {
    @EventHandler fun on(e: Int) {}
    @QueryHandler fun find(q: String): String? = q
}

@Saga
class ShippingSaga {
    @StartSaga @SagaEventHandler(associationProperty = "id")
    fun onCreated(e: Int) {}
}
`,
		"src/main/kotlin/app/config/BusConfig.kt": `package app.config

import org.springframework.beans.factory.annotation.Autowired
import org.springframework.context.annotation.Configuration
import javax.inject.Inject

@Configuration
class BusConfig {
    @Autowired fun registerInterceptor(bus: Any) {}
    @Inject fun injected(bus: Any) {}
    fun plain() {}
}
`,
		"src/main/kotlin/app/plugin/Listener.kt": `package app.plugin

import org.bukkit.event.EventHandler
import org.springframework.stereotype.Component
import com.other.Aggregate

@Component
class Listener {
    @EventHandler fun notAxon(e: Int) {}
}

@Aggregate
class NotAxonAggregate
`,
	})
	for suffix, role := range map[string]string{".OrderAggregate": "aggregate", ".ShippingSaga": "saga", ".NotAxonAggregate": ""} {
		f := kotlinSymbol(ff, suffix)
		if f == nil {
			t.Fatalf("no %s", suffix)
		}
		if got := f.PropString("component"); got != role {
			t.Errorf("%s component = %q, want %q", suffix, got, role)
		}
	}
	for _, suffix := range []string{
		".OrderAggregate.handle", ".OrderAggregate.on", ".OrderProjection.on", ".OrderProjection.find",
		".ShippingSaga.onCreated", ".BusConfig.registerInterceptor", ".BusConfig.injected",
	} {
		if f := kotlinSymbol(ff, suffix); f == nil || !f.PropBool("framework_registered") {
			t.Errorf("%s: want framework_registered", suffix)
		}
	}
	for _, suffix := range []string{".OrderAggregate.plain", ".BusConfig.plain", ".Listener.notAxon"} {
		if f := kotlinSymbol(ff, suffix); f == nil || f.PropBool("framework_registered") {
			t.Errorf("%s: want no framework_registered (found %v)", suffix, f != nil)
		}
	}
}

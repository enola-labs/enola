package javaextractor

import "testing"

// The Java twin of the Kotlin extractor's Axon and injection-method test (#766).
func TestAxonHandlersAndInjectionMethodsAreRegistered(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"app/OrderAggregate.java": `package app;

import org.axonframework.commandhandling.CommandHandler;
import org.axonframework.eventsourcing.EventSourcingHandler;
import org.axonframework.spring.stereotype.Aggregate;

@Aggregate
public class OrderAggregate {
    @CommandHandler public void handle(String cmd) {}
    @EventSourcingHandler public void on(Integer e) {}
    public void plain() {}
}
`,
		"app/ShippingSaga.java": `package app;

import org.axonframework.modelling.saga.*;
import org.axonframework.spring.stereotype.Saga;

@Saga
public class ShippingSaga {
    @StartSaga @SagaEventHandler(associationProperty = "id")
    public void onCreated(Integer e) {}
}
`,
		"app/config/BusConfig.java": `package app.config;

import org.springframework.beans.factory.annotation.Autowired;
import org.springframework.context.annotation.Configuration;
import jakarta.inject.Inject;

@Configuration
public class BusConfig {
    @Autowired public BusConfig(Object bus) {}
    @Autowired public void registerInterceptor(Object bus) {}
    @Inject public void injected(Object bus) {}
    public void plain() {}
}
`,
		"app/plugin/Listener.java": `package app.plugin;

import org.bukkit.event.EventHandler;
import org.springframework.stereotype.Component;

@Component
public class Listener {
    @EventHandler public void notAxon(Integer e) {}
}
`,
	})
	for name, role := range map[string]string{"app.OrderAggregate": "aggregate", "app.ShippingSaga": "saga"} {
		if got := propOf(t, ff, name, "component"); got != role {
			t.Errorf("%s component = %v, want %q", name, got, role)
		}
	}
	for _, n := range []string{"app.OrderAggregate.handle", "app.OrderAggregate.on", "app.ShippingSaga.onCreated",
		"app/config.BusConfig.registerInterceptor", "app/config.BusConfig.injected"} {
		if got := propOf(t, ff, n, "framework_registered"); got != true {
			t.Errorf("%s framework_registered = %v, want true", n, got)
		}
	}
	for _, n := range []string{"app.OrderAggregate.plain", "app/config.BusConfig.plain", "app/plugin.Listener.notAxon",
		"app/config.BusConfig.BusConfig"} {
		if got := propOf(t, ff, n, "framework_registered"); got != nil {
			t.Errorf("%s framework_registered = %v, want none", n, got)
		}
	}
}

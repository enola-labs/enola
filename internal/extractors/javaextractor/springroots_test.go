package javaextractor

import (
	"testing"

	"github.com/enola-labs/enola/internal/extractors/jvmsrc"
	"github.com/enola-labs/enola/internal/facts"
)

// Spring calls these, never the application: the application class, an advice
// class and its handlers, a configuration's @Bean factories, an aspect's advice.
// Each counts only on the class whose annotation makes Spring call it.

func propOf(t *testing.T, ff []facts.Fact, name, prop string) any {
	t.Helper()
	f, ok := findFact(ff, name)
	if !ok {
		t.Fatalf("missing %q; got %v", name, names(ff))
	}
	return f.Props[prop]
}

func TestSpring_ApplicationAndAdviceClassesAreComponents(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"app/App.java": `package app;

import org.springframework.boot.autoconfigure.SpringBootApplication;

@SpringBootApplication
public class App {}
`,
		"app/web/Errors.java": `package app.web;

import org.springframework.web.bind.annotation.ControllerAdvice;

@ControllerAdvice
public class Errors {}
`,
		"app/web/RestErrors.java": `package app.web;

import org.springframework.web.bind.annotation.RestControllerAdvice;

@RestControllerAdvice
public class RestErrors {}
`,
	})
	if got := propOf(t, ff, "app.App", "component"); got != "configuration" {
		t.Errorf("App component = %v, want configuration", got)
	}
	for _, n := range []string{"app/web.Errors", "app/web.RestErrors"} {
		if got := propOf(t, ff, n, "component"); got != "controller_advice" {
			t.Errorf("%s component = %v, want controller_advice", n, got)
		}
	}
}

func TestSpring_BeanMethodOfConfigurationIsProvider(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"app/config/SecurityConfig.java": `package app.config;

import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Configuration;

@Configuration
public class SecurityConfig {
    @Bean
    public PasswordEncoder passwordEncoder() { return new BCryptPasswordEncoder(); }

    public int helper() { return 1; }
}
`,
		"app/util/Plain.java": `package app.util;

import org.springframework.context.annotation.Bean;

public class Plain {
    @Bean
    public Object notScanned() { return null; }
}
`,
	})
	if got := propOf(t, ff, "app/config.SecurityConfig.passwordEncoder", "di_provider"); got != true {
		t.Errorf("@Bean on @Configuration di_provider = %v, want true", got)
	}
	if got := propOf(t, ff, "app/config.SecurityConfig.helper", "di_provider"); got != nil {
		t.Errorf("plain method di_provider = %v, want none", got)
	}
	if got := propOf(t, ff, "app/util.Plain.notScanned", "di_provider"); got != nil {
		t.Errorf("@Bean on a class Spring does not scan di_provider = %v, want none", got)
	}
}

func TestSpring_ExceptionHandlerOfAdviceIsRegistered(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"app/web/Errors.java": `package app.web;

import org.springframework.web.bind.annotation.ControllerAdvice;
import org.springframework.web.bind.annotation.ExceptionHandler;

@ControllerAdvice
public class Errors {
    @ExceptionHandler(ApiException.class)
    public Result handle(ApiException e) { return null; }
}
`,
		"app/web/Orders.java": `package app.web;

import org.springframework.web.bind.annotation.RestController;
import org.springframework.web.bind.annotation.ExceptionHandler;

@RestController
public class Orders {
    @ExceptionHandler(IllegalStateException.class)
    public Result local(IllegalStateException e) { return null; }
}
`,
		"app/util/Loose.java": `package app.util;

import org.springframework.web.bind.annotation.ExceptionHandler;

public class Loose {
    @ExceptionHandler(Exception.class)
    public Result never(Exception e) { return null; }
}
`,
	})
	for _, n := range []string{"app/web.Errors.handle", "app/web.Orders.local"} {
		if got := propOf(t, ff, n, "framework_registered"); got != true {
			t.Errorf("%s framework_registered = %v, want true", n, got)
		}
		// It runs inside a request a route entered: a step of that flow.
		if got := propOf(t, ff, n, facts.PropFrameworkCallback); got != true {
			t.Errorf("%s %s = %v, want true", n, facts.PropFrameworkCallback, got)
		}
	}
	if got := propOf(t, ff, "app/util.Loose.never", "framework_registered"); got != nil {
		t.Errorf("@ExceptionHandler outside an advice or controller = %v, want none", got)
	}
}

func TestSpring_AspectAdviceIsRegistered(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"app/log/WebLogAspect.java": `package app.log;

import org.aspectj.lang.annotation.*;
import org.springframework.stereotype.Component;

@Aspect
@Component
public class WebLogAspect {
    @Pointcut("execution(public * app.web.*.*(..))")
    public void webLog() {}

    @Before("webLog()")
    public void doBefore(JoinPoint jp) {}

    @AfterReturning(value = "webLog()", returning = "ret")
    public void doAfterReturning(Object ret) {}

    @Around("webLog()")
    public Object doAround(ProceedingJoinPoint jp) throws Throwable { return jp.proceed(); }

    public void helper() {}
}
`,
		"app/util/NotAnAspect.java": `package app.util;

public class NotAnAspect {
    @Before
    public void setUp() {}
}
`,
	})
	for _, n := range []string{"webLog", "doBefore", "doAfterReturning", "doAround"} {
		if got := propOf(t, ff, "app/log.WebLogAspect."+n, "framework_registered"); got != true {
			t.Errorf("%s framework_registered = %v, want true", n, got)
		}
		if got := propOf(t, ff, "app/log.WebLogAspect."+n, facts.PropFrameworkCallback); got != true {
			t.Errorf("%s %s = %v, want true", n, facts.PropFrameworkCallback, got)
		}
	}
	if got := propOf(t, ff, "app/log.WebLogAspect.helper", "framework_registered"); got != nil {
		t.Errorf("helper framework_registered = %v, want none", got)
	}
	if got := propOf(t, ff, "app/util.NotAnAspect.setUp", "framework_registered"); got != nil {
		t.Errorf("@Before outside an @Aspect = %v, want none", got)
	}
}

func TestSpring_EventListenerAndScheduledOfBeanAreRegistered(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"app/jobs/Jobs.java": `package app.jobs;

import org.springframework.stereotype.Component;
import org.springframework.context.event.EventListener;
import org.springframework.transaction.event.TransactionalEventListener;
import org.springframework.scheduling.annotation.Scheduled;

@Component
public class Jobs {
    @EventListener
    public void onReady(ApplicationReadyEvent e) {}

    @TransactionalEventListener
    public void onCommit(OrderPlaced e) {}

    @Scheduled(fixedRate = 1000)
    public void tick() {}

    public void plain() {}
}
`,
		"app/util/Loose.java": `package app.util;

import org.springframework.context.event.EventListener;
import org.springframework.scheduling.annotation.Scheduled;

public class Loose {
    @EventListener
    public void notScanned(Object e) {}

    @Scheduled(fixedRate = 1000)
    public void neverFires() {}
}
`,
	})
	for _, n := range []string{"app/jobs.Jobs.onReady", "app/jobs.Jobs.onCommit", "app/jobs.Jobs.tick"} {
		if got := propOf(t, ff, n, "framework_registered"); got != true {
			t.Errorf("%s framework_registered = %v, want true", n, got)
		}
		// A way into the program, not a step of another entry's flow.
		if got := propOf(t, ff, n, facts.PropFrameworkCallback); got != nil {
			t.Errorf("%s %s = %v, want none", n, facts.PropFrameworkCallback, got)
		}
	}
	for _, n := range []string{"app/jobs.Jobs.plain", "app/util.Loose.notScanned", "app/util.Loose.neverFires"} {
		if got := propOf(t, ff, n, "framework_registered"); got != nil {
			t.Errorf("%s framework_registered = %v, want none", n, got)
		}
	}
}

// An annotation type annotated with an entry annotation stands for it, as Spring
// reads it, and so does one annotated with such a type. A same-named annotation
// of another package that carries nothing marks nothing.
func TestSpring_EntryMetaAnnotationIsRegistered(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"app/boot/AfterStart.java": `package app.boot;

import org.springframework.boot.context.event.ApplicationReadyEvent;
import org.springframework.context.event.EventListener;

@EventListener(ApplicationReadyEvent.class)
public @interface AfterStart {
    int order();
}
`,
		"app/boot/Late.java": `package app.boot;

@AfterStart(order = 9)
public @interface Late {}
`,
		"app/boot/Every.java": `package app.boot;

import org.springframework.scheduling.annotation.Scheduled;

@Scheduled(fixedRate = 1000)
public @interface Every {}
`,
		"app/other/AfterStart.java": `package app.other;

public @interface AfterStart {}
`,
		"app/queue/Consumer.java": `package app.queue;

import org.springframework.stereotype.Service;
import app.boot.AfterStart;
import app.boot.Late;
import app.boot.Every;

@Service
public class Consumer {
    @AfterStart(order = 1)
    public void start() {}

    @Late
    public void later() {}

    @Every
    public void poll() {}

    public void plain() {}
}
`,
		"app/queue/Unrelated.java": `package app.queue;

import org.springframework.stereotype.Service;
import app.other.AfterStart;

@Service
public class Unrelated {
    @AfterStart
    public void start() {}
}
`,
		"app/util/Loose.java": `package app.util;

import app.boot.AfterStart;

public class Loose {
    @AfterStart(order = 1)
    public void notScanned() {}
}
`,
	})
	for _, n := range []string{"app/queue.Consumer.start", "app/queue.Consumer.later", "app/queue.Consumer.poll"} {
		if got := propOf(t, ff, n, "framework_registered"); got != true {
			t.Errorf("%s framework_registered = %v, want true", n, got)
		}
	}
	for _, n := range []string{"app/queue.Consumer.plain", "app/queue.Unrelated.start", "app/util.Loose.notScanned"} {
		if got := propOf(t, ff, n, "framework_registered"); got != nil {
			t.Errorf("%s framework_registered = %v, want none", n, got)
		}
	}
	if got := propOf(t, ff, "app/boot.Late", propSpringEntryMeta); got != true {
		t.Errorf("Late %s = %v, want true", propSpringEntryMeta, got)
	}
	if got := propOf(t, ff, "app/other.AfterStart", propSpringEntryMeta); got != nil {
		t.Errorf("other AfterStart %s = %v, want none", propSpringEntryMeta, got)
	}
}

// Spring reads the entry annotations of the methods a bean inherits, so a listener
// on an abstract base runs on the bean that extends it, at any depth. A base no
// bean extends is not scanned, and the walker's interim mark never leaves the
// extractor.
func TestSpring_InheritedEntryMethodOfBeanIsRegistered(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"app/boot/AfterStart.java": `package app.boot;

import org.springframework.context.event.EventListener;

@EventListener
public @interface AfterStart {}
`,
		"app/queue/BaseConsumer.java": `package app.queue;

import org.springframework.context.event.EventListener;
import org.springframework.scheduling.annotation.Scheduled;
import app.boot.AfterStart;

public abstract class BaseConsumer<N> {
    @AfterStart
    public void start() {}

    @EventListener
    public void onChange(Object e) {}

    @Scheduled(fixedRate = 1000)
    public void poll() {}

    public void plain() {}
}
`,
		"app/queue/PartitionedConsumer.java": `package app.queue;

public abstract class PartitionedConsumer<N> extends BaseConsumer<N> {}
`,
		"app/queue/CoreConsumer.java": `package app.queue;

import org.springframework.stereotype.Service;

@Service
public class CoreConsumer extends PartitionedConsumer<String> {}
`,
		"app/util/Orphan.java": `package app.util;

import org.springframework.context.event.EventListener;
import app.boot.AfterStart;

public abstract class Orphan {
    @EventListener
    public void onChange(Object e) {}

    @AfterStart
    public void start() {}
}
`,
		"app/App.java": `package app;

import org.springframework.boot.SpringBootConfiguration;
import org.springframework.context.event.EventListener;

@SpringBootConfiguration
public class App {
    @EventListener
    public void ready(Object e) {}
}
`,
	})
	for _, n := range []string{"app/queue.BaseConsumer.start", "app/queue.BaseConsumer.onChange", "app/queue.BaseConsumer.poll", "app.App.ready"} {
		if got := propOf(t, ff, n, "framework_registered"); got != true {
			t.Errorf("%s framework_registered = %v, want true", n, got)
		}
	}
	for _, n := range []string{"app/queue.BaseConsumer.plain", "app/util.Orphan.onChange", "app/util.Orphan.start"} {
		if got := propOf(t, ff, n, "framework_registered"); got != nil {
			t.Errorf("%s framework_registered = %v, want none", n, got)
		}
	}
	for _, f := range ff {
		if _, ok := f.Props[jvmsrc.PropSpringEntryUnscoped]; ok {
			t.Errorf("%s still carries %s", f.Name, jvmsrc.PropSpringEntryUnscoped)
		}
	}
}

// A message listener on a bean is called when a message arrives, as an event
// listener is when an event is published: on the method, or on the class, which
// delivers to its handler methods. A handler without a class-level listener, and a
// listener on a class no bean is or extends, are called by nothing.
func TestSpring_MessageListenersOfBeanAreRegistered(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"app/mq/Receivers.java": `package app.mq;

import org.springframework.stereotype.Component;
import org.springframework.kafka.annotation.KafkaListener;
import org.springframework.amqp.rabbit.annotation.RabbitListener;
import org.springframework.jms.annotation.JmsListener;
import io.awspring.cloud.sqs.annotation.SqsListener;

@Component
public class Receivers {
    @KafkaListener(topics = "orders")
    public void onOrder(String msg) {}

    @RabbitListener(queues = "cancel")
    public void onCancel(Long id) {}

    @JmsListener(destination = "mail")
    public void onMail(String m) {}

    @SqsListener("events")
    public void onEvent(String e) {}

    public void plain() {}
}
`,
		"app/mq/CancelReceiver.java": `package app.mq;

import org.springframework.stereotype.Component;
import org.springframework.amqp.rabbit.annotation.RabbitHandler;
import org.springframework.amqp.rabbit.annotation.RabbitListener;

@Component
@RabbitListener(queues = "order.cancel")
public class CancelReceiver {
    @RabbitHandler
    public void handle(Long orderId) {}

    public void helper() {}
}
`,
		"app/mq/KafkaBase.java": `package app.mq;

import org.springframework.kafka.annotation.KafkaHandler;
import org.springframework.kafka.annotation.KafkaListener;

@KafkaListener(topics = "multi")
public abstract class KafkaBase {
    @KafkaHandler
    public void onString(String s) {}
}
`,
		"app/mq/KafkaImpl.java": `package app.mq;

import org.springframework.stereotype.Service;

@Service
public class KafkaImpl extends KafkaBase {}
`,
		"app/mq/Topics.java": `package app.mq;

import org.springframework.kafka.annotation.KafkaListener;

@KafkaListener(topics = "audit")
public @interface AuditTopic {}
`,
		"app/mq/Audit.java": `package app.mq;

import org.springframework.stereotype.Service;
import org.springframework.amqp.rabbit.annotation.RabbitHandler;

@Service
public class Audit {
    @AuditTopic
    public void onAudit(String s) {}

    @RabbitHandler
    public void noClassListener(Long id) {}
}
`,
		"app/util/Loose.java": `package app.util;

import org.springframework.kafka.annotation.KafkaListener;

public class Loose {
    @KafkaListener(topics = "x")
    public void notScanned(String s) {}
}
`,
	})
	for _, n := range []string{
		"app/mq.Receivers.onOrder", "app/mq.Receivers.onCancel", "app/mq.Receivers.onMail", "app/mq.Receivers.onEvent",
		"app/mq.CancelReceiver.handle", "app/mq.KafkaBase.onString", "app/mq.Audit.onAudit",
	} {
		if got := propOf(t, ff, n, "framework_registered"); got != true {
			t.Errorf("%s framework_registered = %v, want true", n, got)
		}
	}
	for _, n := range []string{"app/mq.Receivers.plain", "app/mq.CancelReceiver.helper", "app/mq.Audit.noClassListener", "app/util.Loose.notScanned"} {
		if got := propOf(t, ff, n, "framework_registered"); got != nil {
			t.Errorf("%s framework_registered = %v, want none", n, got)
		}
	}
}

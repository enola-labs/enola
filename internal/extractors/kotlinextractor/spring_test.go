package kotlinextractor

import (
	"slices"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/extractors/jvmsrc"
	"github.com/enola-labs/enola/internal/facts"
)

func kotlinSymbol(ff []facts.Fact, suffix string) *facts.Fact {
	for i := range ff {
		if ff[i].Kind == facts.KindSymbol && strings.HasSuffix(ff[i].Name, suffix) {
			return &ff[i]
		}
	}
	return nil
}

// A class the container scans for is tagged with its stereotype, as the Java
// extractor tags it; an annotation of the same simple name from anywhere else is not.
func TestSpringStereotypes_TagContainerManagedClasses(t *testing.T) {
	ff := extractKotlinRepo(t, map[string]string{
		"src/main/kotlin/app/web/Api.kt": `package app.web

import org.springframework.web.bind.annotation.RestController
import org.springframework.web.bind.annotation.RestControllerAdvice
import org.springframework.stereotype.Component
import org.springframework.context.annotation.Configuration
import org.springframework.data.jpa.repository.JpaRepository

@RestController
class HealthController

@RestControllerAdvice
class ApiErrors

@Component
class StartupListener

@Configuration
class AppConfig

interface OrderRepository : JpaRepository<Order, Long>

class Order
`,
		"src/main/kotlin/app/scan/Wild.kt": `package app.scan

import org.springframework.stereotype.*

@Service
class Billing
`,
		"src/main/kotlin/app/di/Graph.kt": `package app.di

import dagger.Component

@Component
interface AppGraph
`,
		"src/main/kotlin/app/own/Mine.kt": `package app.own

annotation class Service

@Service
class NotAContainerBean
`,
	})
	for suffix, role := range map[string]string{
		".HealthController": "controller",
		".ApiErrors":        "controller_advice",
		".StartupListener":  "component",
		".AppConfig":        "configuration",
		".OrderRepository":  "repository",
		".Billing":          "service",
	} {
		f := kotlinSymbol(ff, suffix)
		if f == nil {
			t.Fatalf("no symbol %s", suffix)
		}
		if got := f.PropString("component"); got != role {
			t.Errorf("%s component = %q, want %q", suffix, got, role)
		}
		if got := f.PropString("framework"); got != "spring" {
			t.Errorf("%s framework = %q, want spring", suffix, got)
		}
	}
	for _, suffix := range []string{".AppGraph", ".NotAContainerBean", ".Order"} {
		f := kotlinSymbol(ff, suffix)
		if f == nil {
			t.Fatalf("no symbol %s", suffix)
		}
		if got := f.PropString("component"); got != "" {
			t.Errorf("%s component = %q, want none", suffix, got)
		}
	}
}

type ktRoute struct{ method, path, handler string }

func kotlinRoutes(ff []facts.Fact) []ktRoute {
	var out []ktRoute
	for _, f := range ff {
		if f.Kind != facts.KindRoute || f.PropString("framework") != "spring" {
			continue
		}
		r := ktRoute{method: f.PropString("method"), path: f.Name}
		for _, rel := range f.Relations {
			if rel.Kind == facts.RelHandledBy {
				r.handler = rel.Target
			}
		}
		out = append(out, r)
	}
	return out
}

// A controller's request mappings are routes under its base path, each handled by
// the method that declares it. Paths are read from literals, lists, named arguments
// and the file's own constants; a path that names another file's constant is no
// route, but its method is still one the dispatcher calls.
func TestSpringRoutes_ControllerMappings(t *testing.T) {
	ff := extractKotlinRepo(t, map[string]string{
		"src/main/kotlin/app/web/Orders.kt": `package app.web

import org.springframework.web.bind.annotation.*

const val V1 = "/v1"

@RestController
@RequestMapping("$V1/orders")
class OrderController {
    @GetMapping fun list() = 1
    @GetMapping("/{id}") fun one(@PathVariable id: Long) = id
    @PostMapping(value = ["/a", "/b"]) fun create() {}
    @RequestMapping(path = ["/sync"], method = [RequestMethod.PUT, RequestMethod.PATCH]) fun sync() {}
    @DeleteMapping(V1 + "/x") fun remove() {}
    @GetMapping(Paths.ELSEWHERE) fun elsewhere() {}
    fun helper() {}

    @ExceptionHandler(IllegalStateException::class) fun onState() = "bad"
}
`,
		"src/main/kotlin/app/web/Plain.kt": `package app.web

import org.springframework.web.bind.annotation.GetMapping

class NotAController {
    @GetMapping("/nope") fun nope() = 1
}
`,
		"src/main/kotlin/app/jobs/Jobs.kt": `package app.jobs

import org.springframework.stereotype.Component
import org.springframework.context.event.EventListener
import org.springframework.scheduling.annotation.Scheduled
import org.springframework.context.annotation.Bean

@Component
class Jobs {
    @EventListener fun onReady() {}
    @Scheduled(fixedRate = 1000) fun tick() {}
    @Bean fun clock() = 1
    fun plain() {}
}
`,
	})
	h := func(m string) string { return "src/main/kotlin/app/web.OrderController." + m }
	want := []ktRoute{
		{"GET", "/v1/orders", h("list")},
		{"GET", "/v1/orders/{id}", h("one")},
		{"POST", "/v1/orders/a", h("create")},
		{"POST", "/v1/orders/b", h("create")},
		{"PUT", "/v1/orders/sync", h("sync")},
		{"PATCH", "/v1/orders/sync", h("sync")},
		{"DELETE", "/v1/orders/v1/x", h("remove")},
	}
	got := kotlinRoutes(ff)
	if len(got) != len(want) {
		t.Fatalf("routes = %+v, want %+v", got, want)
	}
	for _, w := range want {
		if !slices.Contains(got, w) {
			t.Errorf("missing route %+v in %+v", w, got)
		}
	}
	for suffix, prop := range map[string]string{
		".OrderController.elsewhere": "framework_registered",
		".OrderController.onState":   "framework_registered",
		".Jobs.onReady":              "framework_registered",
		".Jobs.tick":                 "framework_registered",
		".Jobs.clock":                "di_provider",
	} {
		if f := kotlinSymbol(ff, suffix); f == nil || !f.PropBool(prop) {
			t.Errorf("%s: want %s", suffix, prop)
		}
	}
	for _, suffix := range []string{".OrderController.helper", ".Jobs.plain", ".NotAController.nope"} {
		if f := kotlinSymbol(ff, suffix); f == nil || f.PropBool("framework_registered") {
			t.Errorf("%s: want a plain method", suffix)
		}
	}
}

// An annotation class annotated with an entry annotation stands for it, as Spring
// reads it, and so does one annotated with such a class. A same-named annotation
// of another package that carries nothing marks nothing.
func TestSpringEntryMetaAnnotationIsRegistered(t *testing.T) {
	ff := extractKotlinRepo(t, map[string]string{
		"src/main/kotlin/app/boot/AfterStart.kt": `package app.boot

import org.springframework.boot.context.event.ApplicationReadyEvent
import org.springframework.context.event.EventListener

@Target(AnnotationTarget.FUNCTION)
@EventListener(ApplicationReadyEvent::class)
annotation class AfterStart(val order: Int = 0)

@AfterStart(order = 9)
annotation class Late

@org.springframework.scheduling.annotation.Scheduled(fixedRate = 1000)
annotation class Every
`,
		"src/main/kotlin/app/other/AfterStart.kt": `package app.other

annotation class AfterStart
`,
		"src/main/kotlin/app/queue/Consumer.kt": `package app.queue

import org.springframework.stereotype.Service
import app.boot.AfterStart
import app.boot.Late
import app.boot.Every

@Service
class Consumer {
    @AfterStart(order = 1) fun start() {}
    @Late fun later() {}
    @Every fun poll() {}
    fun plain() {}
}
`,
		"src/main/kotlin/app/queue/Unrelated.kt": `package app.queue

import org.springframework.stereotype.Service
import app.other.AfterStart

@Service
class Unrelated {
    @AfterStart fun start() {}
}
`,
		"src/main/kotlin/app/util/Loose.kt": `package app.util

import app.boot.AfterStart

class Loose {
    @AfterStart fun notScanned() {}
}
`,
	})
	for _, suffix := range []string{".Consumer.start", ".Consumer.later", ".Consumer.poll"} {
		if f := kotlinSymbol(ff, suffix); f == nil || !f.PropBool("framework_registered") {
			t.Errorf("%s: want framework_registered", suffix)
		}
	}
	for _, suffix := range []string{".Consumer.plain", ".Unrelated.start", ".Loose.notScanned"} {
		if f := kotlinSymbol(ff, suffix); f == nil || f.PropBool("framework_registered") {
			t.Errorf("%s: want no framework_registered (found %v)", suffix, f != nil)
		}
	}
}

// Spring reads the entry annotations of the methods a bean inherits, so a listener
// on an abstract base runs on the bean that extends it, at any depth. A base no
// bean extends is not scanned, and the walker's interim mark never leaves the
// extractor.
func TestSpringInheritedEntryMethodOfBeanIsRegistered(t *testing.T) {
	ff := extractKotlinRepo(t, map[string]string{
		"src/main/kotlin/app/boot/AfterStart.kt": `package app.boot

import org.springframework.context.event.EventListener

@EventListener
annotation class AfterStart
`,
		"src/main/kotlin/app/queue/BaseConsumer.kt": `package app.queue

import org.springframework.context.event.EventListener
import org.springframework.scheduling.annotation.Scheduled
import app.boot.AfterStart

abstract class BaseConsumer<N> {
    @AfterStart fun start() {}
    @EventListener fun onChange(e: Any) {}
    @Scheduled(fixedRate = 1000) fun poll() {}
    fun plain() {}
}

abstract class PartitionedConsumer<N> : BaseConsumer<N>()
`,
		"src/main/kotlin/app/queue/CoreConsumer.kt": `package app.queue

import org.springframework.stereotype.Service

@Service
class CoreConsumer : PartitionedConsumer<String>()
`,
		"src/main/kotlin/app/util/Orphan.kt": `package app.util

import org.springframework.context.event.EventListener
import app.boot.AfterStart

abstract class Orphan {
    @EventListener fun onChange(e: Any) {}
    @AfterStart fun start() {}
}
`,
		"src/main/kotlin/app/App.kt": `package app

import org.springframework.boot.SpringBootConfiguration
import org.springframework.context.event.EventListener

@SpringBootConfiguration
class App {
    @EventListener fun ready(e: Any) {}
}
`,
	})
	for _, suffix := range []string{".BaseConsumer.start", ".BaseConsumer.onChange", ".BaseConsumer.poll", ".App.ready"} {
		if f := kotlinSymbol(ff, suffix); f == nil || !f.PropBool("framework_registered") {
			t.Errorf("%s: want framework_registered", suffix)
		}
	}
	for _, suffix := range []string{".BaseConsumer.plain", ".Orphan.onChange", ".Orphan.start"} {
		if f := kotlinSymbol(ff, suffix); f == nil || f.PropBool("framework_registered") {
			t.Errorf("%s: want no framework_registered (found %v)", suffix, f != nil)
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
func TestSpringMessageListenersOfBeanAreRegistered(t *testing.T) {
	ff := extractKotlinRepo(t, map[string]string{
		"src/main/kotlin/app/mq/Receivers.kt": `package app.mq

import org.springframework.stereotype.Component
import org.springframework.kafka.annotation.KafkaListener
import org.springframework.amqp.rabbit.annotation.RabbitListener
import org.springframework.jms.annotation.JmsListener
import io.awspring.cloud.sqs.annotation.SqsListener

@Component
class Receivers {
    @KafkaListener(topics = ["orders"]) fun onOrder(msg: String) {}
    @RabbitListener(queues = ["cancel"]) fun onCancel(id: Long) {}
    @JmsListener(destination = "mail") fun onMail(m: String) {}
    @SqsListener("events") fun onEvent(e: String) {}
    fun plain() {}
}
`,
		"src/main/kotlin/app/mq/CancelReceiver.kt": `package app.mq

import org.springframework.stereotype.Component
import org.springframework.amqp.rabbit.annotation.RabbitHandler
import org.springframework.amqp.rabbit.annotation.RabbitListener

@Component
@RabbitListener(queues = ["order.cancel"])
class CancelReceiver {
    @RabbitHandler fun handle(orderId: Long) {}
    fun helper() {}
}
`,
		"src/main/kotlin/app/mq/KafkaBase.kt": `package app.mq

import org.springframework.kafka.annotation.KafkaHandler
import org.springframework.kafka.annotation.KafkaListener

@KafkaListener(topics = ["multi"])
abstract class KafkaBase {
    @KafkaHandler fun onString(s: String) {}
}
`,
		"src/main/kotlin/app/mq/KafkaImpl.kt": `package app.mq

import org.springframework.stereotype.Service

@Service
class KafkaImpl : KafkaBase()
`,
		"src/main/kotlin/app/mq/AuditTopic.kt": `package app.mq

import org.springframework.kafka.annotation.KafkaListener

@KafkaListener(topics = ["audit"])
annotation class AuditTopic
`,
		"src/main/kotlin/app/mq/Audit.kt": `package app.mq

import org.springframework.stereotype.Service
import org.springframework.amqp.rabbit.annotation.RabbitHandler

@Service
class Audit {
    @AuditTopic fun onAudit(s: String) {}
    @RabbitHandler fun noClassListener(id: Long) {}
}
`,
		"src/main/kotlin/app/util/Loose.kt": `package app.util

import org.springframework.kafka.annotation.KafkaListener

class Loose {
    @KafkaListener(topics = ["x"]) fun notScanned(s: String) {}
}
`,
	})
	for _, suffix := range []string{
		".Receivers.onOrder", ".Receivers.onCancel", ".Receivers.onMail", ".Receivers.onEvent",
		".CancelReceiver.handle", ".KafkaBase.onString", ".Audit.onAudit",
	} {
		if f := kotlinSymbol(ff, suffix); f == nil || !f.PropBool("framework_registered") {
			t.Errorf("%s: want framework_registered", suffix)
		}
	}
	for _, suffix := range []string{".Receivers.plain", ".CancelReceiver.helper", ".Audit.noClassListener", ".Loose.notScanned"} {
		if f := kotlinSymbol(ff, suffix); f == nil || f.PropBool("framework_registered") {
			t.Errorf("%s: want no framework_registered (found %v)", suffix, f != nil)
		}
	}
}

// An exception handler and an advice run inside a request or call another entry
// began: registered, so no dead code, and callbacks, so no flow of their own. An
// event listener is a way in, and @Before outside an @Aspect is JUnit's.
func TestSpringCallbacksAreMarked(t *testing.T) {
	ff := extractKotlinRepo(t, map[string]string{
		"src/main/kotlin/app/web/Errors.kt": `package app.web

import org.springframework.web.bind.annotation.ExceptionHandler
import org.springframework.web.bind.annotation.RestControllerAdvice

@RestControllerAdvice
class Errors {
    @ExceptionHandler(IllegalStateException::class) fun handle() = "bad"
}
`,
		"src/main/kotlin/app/log/WebLogAspect.kt": `package app.log

import org.aspectj.lang.annotation.Around
import org.aspectj.lang.annotation.Aspect
import org.aspectj.lang.annotation.Pointcut
import org.springframework.stereotype.Component

@Aspect
@Component
class WebLogAspect {
    @Pointcut("execution(public * app.web.*.*(..))") fun webLog() {}
    @Around("webLog()") fun doAround(jp: ProceedingJoinPoint): Any? = jp.proceed()
    fun helper() {}
}
`,
		"src/main/kotlin/app/jobs/Jobs.kt": `package app.jobs

import org.springframework.stereotype.Component
import org.springframework.context.event.EventListener

@Component
class Jobs {
    @EventListener fun onReady() {}
}
`,
		"src/test/kotlin/app/util/NotAnAspect.kt": `package app.util

import org.junit.Before

class NotAnAspect {
    @Before fun setUp() {}
}
`,
	})
	for _, suffix := range []string{".Errors.handle", ".WebLogAspect.webLog", ".WebLogAspect.doAround"} {
		f := kotlinSymbol(ff, suffix)
		if f == nil || !f.PropBool("framework_registered") || !f.PropBool(facts.PropFrameworkCallback) {
			t.Errorf("%s: want framework_registered and %s", suffix, facts.PropFrameworkCallback)
		}
	}
	if f := kotlinSymbol(ff, ".Jobs.onReady"); f == nil || !f.PropBool("framework_registered") || f.PropBool(facts.PropFrameworkCallback) {
		t.Errorf(".Jobs.onReady: want framework_registered and no %s", facts.PropFrameworkCallback)
	}
	for _, suffix := range []string{".WebLogAspect.helper", ".NotAnAspect.setUp"} {
		if f := kotlinSymbol(ff, suffix); f != nil && f.PropBool("framework_registered") {
			t.Errorf("%s: want no framework_registered", suffix)
		}
	}
}

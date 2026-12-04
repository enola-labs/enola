package kotlinextractor

import (
	"slices"
	"strings"
	"testing"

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

package kotlinextractor

import (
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

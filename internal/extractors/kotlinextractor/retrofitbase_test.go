package kotlinextractor

import (
	"context"
	"sort"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// retrofitRouteNames extracts the repository and returns "METHOD name" for every
// Retrofit client route, sorted.
func retrofitRouteNames(t *testing.T, files map[string]string) []string {
	t.Helper()
	dir, rel := writeKotlinRepo(t, files)
	all, err := New().Extract(context.Background(), dir, rel)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, f := range all {
		if f.Kind == facts.KindRoute && f.Props[facts.PropSource] == facts.RouteSourceRetrofit {
			out = append(out, f.Props["method"].(string)+" "+f.Name)
		}
	}
	sort.Strings(out)
	return out
}

func assertRoutes(t *testing.T, got []string, want ...string) {
	t.Helper()
	sort.Strings(want)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("routes:\n got  %q\n want %q", got, want)
	}
}

const retrofitAPI = `package x

import retrofit2.http.GET
import retrofit2.http.POST

interface Api {
    @GET("products")
    suspend fun products(): List<String>

    @GET(value = "orders")
    suspend fun orders(): List<String>

    @POST("cart/items/{id}")
    suspend fun add(id: String)

    @GET("/health")
    suspend fun health(): String

    @GET("https://cdn.example/assets/list")
    suspend fun assets(): List<String>
}
`

func builderFile(baseExpr string) string {
	return `package x

import retrofit2.Retrofit

val api: Api = Retrofit.Builder()
    .baseUrl(` + baseExpr + `)
    // a comment inside the chain
    .callFactory { it }
    .build()
    .create(Api::class.java)
`
}

// A literal base URL's path is joined onto the interface's relative paths, as
// Retrofit resolves them; a path written with a leading slash replaces the base
// path, and a full URL keeps its host.
func TestRetrofitBaseURL_LiteralWithPath(t *testing.T) {
	got := retrofitRouteNames(t, map[string]string{
		"src/main/java/x/Api.kt":    retrofitAPI,
		"src/main/java/x/Client.kt": builderFile(`"https://api.example/api/v1/"`),
		"src/main/java/x/Other.kt":  "package x\n\ninterface Other {\n    @GET(\"profile\")\n    fun p(): String\n}\n",
	})
	assertRoutes(t, got,
		"GET /api/v1/products", "GET /api/v1/orders", "POST /api/v1/cart/items/{id}",
		"GET /health", "GET assets/list",
		"GET profile", // an interface no builder creates is left as written
	)
}

// A base URL that is a host alone adds nothing: the relative paths stay as written.
func TestRetrofitBaseURL_HostOnly(t *testing.T) {
	for _, base := range []string{`"https://api.example/"`, `"https://api.example"`} {
		got := retrofitRouteNames(t, map[string]string{
			"src/main/java/x/Api.kt":    retrofitAPI,
			"src/main/java/x/Client.kt": builderFile(base),
		})
		assertRoutes(t, got, "GET products", "GET orders", "POST cart/items/{id}", "GET /health", "GET assets/list")
	}
}

// Retrofit rejects a base URL whose path does not end in a slash, so the code as
// written never makes these requests: enola does not guess what was meant.
func TestRetrofitBaseURL_NoTrailingSlashLeftAlone(t *testing.T) {
	got := retrofitRouteNames(t, map[string]string{
		"src/main/java/x/Api.kt":    retrofitAPI,
		"src/main/java/x/Client.kt": builderFile(`"https://api.example/api/v1"`),
	})
	assertRoutes(t, got, "GET products", "GET orders", "POST cart/items/{id}", "GET /health", "GET assets/list")
}

func TestRetrofitBaseURL_ConstVal(t *testing.T) {
	// Declared in the same file.
	client := strings.Replace(builderFile(`BASE`), "import retrofit2.Retrofit\n",
		"import retrofit2.Retrofit\n\nprivate const val BASE = \"https://api.example/api/v2/\"\n", 1)
	got := retrofitRouteNames(t, map[string]string{
		"src/main/java/x/Api.kt":    retrofitAPI,
		"src/main/java/x/Client.kt": client,
	})
	assertRoutes(t, got, "GET /api/v2/products", "GET /api/v2/orders", "POST /api/v2/cart/items/{id}", "GET /health", "GET assets/list")

	// Declared in the interface's companion, read qualified from another file.
	api := strings.Replace(retrofitAPI, "interface Api {\n",
		"interface Api {\n    companion object {\n        const val BASE_URL = \"https://api.example/api/v3/\"\n    }\n", 1)
	got = retrofitRouteNames(t, map[string]string{
		"src/main/java/x/Api.kt":    api,
		"src/main/java/x/Client.kt": builderFile(`Api.BASE_URL`),
	})
	assertRoutes(t, got, "GET /api/v3/products", "GET /api/v3/orders", "POST /api/v3/cart/items/{id}", "GET /health", "GET assets/list")
}

func TestRetrofitBaseURL_BuildConfigField(t *testing.T) {
	kts := `plugins { id("com.android.application") }
android {
    defaultConfig {
        buildConfigField("String", "API_BASE_URL", "\"https://api.example/api/v1/\"")
    }
}
`
	groovy := `apply plugin: 'com.android.application'
android {
    defaultConfig {
        buildConfigField "String", "API_BASE_URL", '"https://api.example/api/v1/"'
    }
}
`
	for name, build := range map[string]map[string]string{
		"kts":    {"app/build.gradle.kts": kts},
		"groovy": {"app/build.gradle": groovy},
	} {
		files := map[string]string{
			"app/src/main/java/x/Api.kt":    retrofitAPI,
			"app/src/main/java/x/Client.kt": builderFile(`BuildConfig.API_BASE_URL`),
		}
		for k, v := range build {
			files[k] = v
		}
		got := retrofitRouteNames(t, files)
		t.Run(name, func(t *testing.T) {
			assertRoutes(t, got, "GET /api/v1/products", "GET /api/v1/orders", "POST /api/v1/cart/items/{id}", "GET /health", "GET assets/list")
		})
	}
}

func TestRetrofitBaseURL_BuildTypes(t *testing.T) {
	build := func(debug, release string) string {
		return `android {
    buildTypes {
        debug { buildConfigField("String", "API_BASE_URL", "\"` + debug + `\"") }
        release { buildConfigField("String", "API_BASE_URL", "\"` + release + `\"") }
    }
}
`
	}
	files := func(b string) map[string]string {
		return map[string]string{
			"app/build.gradle.kts":          b,
			"app/src/main/java/x/Api.kt":    retrofitAPI,
			"app/src/main/java/x/Client.kt": builderFile(`BuildConfig.API_BASE_URL`),
		}
	}
	// Different paths per build type: which one runs is not in the code.
	got := retrofitRouteNames(t, files(build("http://10.0.2.2:8080/", "https://api.example/api/v1/")))
	assertRoutes(t, got, "GET products", "GET orders", "POST cart/items/{id}", "GET /health", "GET assets/list")
	// Different hosts, one path: the path is the same whichever runs.
	got = retrofitRouteNames(t, files(build("http://10.0.2.2:8080/api/v1/", "https://api.example/api/v1/")))
	assertRoutes(t, got, "GET /api/v1/products", "GET /api/v1/orders", "POST /api/v1/cart/items/{id}", "GET /health", "GET assets/list")
}

// Two builders creating one interface with different base paths: not guessed.
func TestRetrofitBaseURL_TwoBuildersDisagree(t *testing.T) {
	second := strings.Replace(builderFile(`"https://api.example/api/v2/"`), "val api:", "val api2:", 1)
	got := retrofitRouteNames(t, map[string]string{
		"src/main/java/x/Api.kt":     retrofitAPI,
		"src/main/java/x/Client.kt":  builderFile(`"https://api.example/api/v1/"`),
		"src/main/java/x/Client2.kt": second,
	})
	assertRoutes(t, got, "GET products", "GET orders", "POST cart/items/{id}", "GET /health", "GET assets/list")

	// One that cannot be read makes the other no more certain.
	got = retrofitRouteNames(t, map[string]string{
		"src/main/java/x/Api.kt":     retrofitAPI,
		"src/main/java/x/Client.kt":  builderFile(`"https://api.example/api/v1/"`),
		"src/main/java/x/Client2.kt": strings.Replace(builderFile(`settings.url`), "val api:", "val api2:", 1),
	})
	assertRoutes(t, got, "GET products", "GET orders", "POST cart/items/{id}", "GET /health", "GET assets/list")
}

// The built Retrofit kept in a property and created from later, and the KTX
// create<T>() form.
func TestRetrofitBaseURL_PropertyAndKTX(t *testing.T) {
	client := `package x

class Client {
    private val retrofit =
        Retrofit
            .Builder()
            .baseUrl("https://api.example/api/v1/")
            .build()

    private val api = retrofit.create(Api::class.java)
}
`
	got := retrofitRouteNames(t, map[string]string{
		"src/main/java/x/Api.kt":    retrofitAPI,
		"src/main/java/x/Client.kt": client,
	})
	assertRoutes(t, got, "GET /api/v1/products", "GET /api/v1/orders", "POST /api/v1/cart/items/{id}", "GET /health", "GET assets/list")

	ktx := strings.Replace(builderFile(`"https://api.example/api/v1/"`), ".create(Api::class.java)", ".create<Api>()", 1)
	got = retrofitRouteNames(t, map[string]string{
		"src/main/java/x/Api.kt":    retrofitAPI,
		"src/main/java/x/Client.kt": ktx,
	})
	assertRoutes(t, got, "GET /api/v1/products", "GET /api/v1/orders", "POST /api/v1/cart/items/{id}", "GET /health", "GET assets/list")
}

// A factory taking the base URL as a parameter with a default: the default is the
// base URL only when every call of the factory leaves the argument out.
func TestRetrofitBaseURL_ParameterDefault(t *testing.T) {
	factory := `package x

object ApiFactory {
    fun create(tokens: Tokens, baseUrl: String = BuildConfig.API_BASE_URL): Api {
        return Retrofit.Builder()
            .baseUrl(baseUrl)
            .build()
            .create(Api::class.java)
    }
}
`
	build := "android { defaultConfig { buildConfigField(\"String\", \"API_BASE_URL\", \"\\\"https://api.example/api/v1/\\\"\") } }\n"
	run := func(app string) []string {
		files := map[string]string{
			"app/build.gradle.kts":              build,
			"app/src/main/java/x/Api.kt":        retrofitAPI,
			"app/src/main/java/x/ApiFactory.kt": factory,
			// A test passes its own server; tests are not what the app requests.
			"app/src/test/java/x/ApiTest.kt": "package x\n\nval t = ApiFactory.create(Tokens(), server.url(\"/\").toString())\n",
		}
		if app != "" {
			files["app/src/main/java/x/App.kt"] = app
		}
		return retrofitRouteNames(t, files)
	}
	joined := []string{"GET /api/v1/products", "GET /api/v1/orders", "POST /api/v1/cart/items/{id}", "GET /health", "GET assets/list"}
	asWritten := []string{"GET products", "GET orders", "POST cart/items/{id}", "GET /health", "GET assets/list"}

	assertRoutes(t, run("package x\n\nval api = ApiFactory.create(Tokens())\n"), joined...)
	// A caller passing the argument, by position or by name.
	assertRoutes(t, run("package x\n\nval a = ApiFactory.create(Tokens())\nval b = ApiFactory.create(Tokens(), \"https://staging.example/\")\n"), asWritten...)
	assertRoutes(t, run("package x\n\nval b = ApiFactory.create(tokens = Tokens(), baseUrl = url)\n"), asWritten...)
	// No visible caller: a DI framework or reflection supplies the arguments.
	assertRoutes(t, run(""), asWritten...)
}

// A builder in test sources does not decide the app's base URL.
func TestRetrofitBaseURL_TestBuilderIgnored(t *testing.T) {
	got := retrofitRouteNames(t, map[string]string{
		"src/main/java/x/Api.kt":        retrofitAPI,
		"src/main/java/x/Client.kt":     builderFile(`"https://api.example/api/v1/"`),
		"src/test/java/x/ClientTest.kt": strings.Replace(builderFile(`"http://localhost/mock/"`), "val api:", "val testApi:", 1),
	})
	assertRoutes(t, got, "GET /api/v1/products", "GET /api/v1/orders", "POST /api/v1/cart/items/{id}", "GET /health", "GET assets/list")
}

// A build file now feeds the extractor's output, so it is part of the cache key.
func TestRetrofitBaseURL_BuildFileAffectsKey(t *testing.T) {
	e := New()
	for _, f := range []string{"app/build.gradle.kts", "app/build.gradle", "build.gradle"} {
		if !e.AffectsKey(f) {
			t.Errorf("AffectsKey(%q) = false, want true", f)
		}
	}
}

// Whose callers count: a top-level function's are bare calls, a class instance's
// cannot be told from another type's method of that name, and a call on another
// receiver (Retrofit's own `create`) is not a call of the factory.
func TestRetrofitBaseURL_ParameterDefaultOwners(t *testing.T) {
	build := "android { defaultConfig { buildConfigField(\"String\", \"API_BASE_URL\", \"\\\"https://api.example/api/v1/\\\"\") } }\n"
	run := func(factory, app string) []string {
		return retrofitRouteNames(t, map[string]string{
			"app/build.gradle.kts":              build,
			"app/src/main/java/x/Api.kt":        retrofitAPI,
			"app/src/main/java/x/ApiFactory.kt": factory,
			"app/src/main/java/x/App.kt":        app,
		})
	}
	body := `(baseUrl: String = BuildConfig.API_BASE_URL): Api =
    Retrofit.Builder().baseUrl(baseUrl).build().create(Api::class.java)
`
	joined := []string{"GET /api/v1/products", "GET /api/v1/orders", "POST /api/v1/cart/items/{id}", "GET /health", "GET assets/list"}
	asWritten := []string{"GET products", "GET orders", "POST cart/items/{id}", "GET /health", "GET assets/list"}

	assertRoutes(t, run("package x\n\nfun makeApi"+body, "package x\n\nval api = makeApi()\n"), joined...)
	assertRoutes(t, run("package x\n\nfun makeApi"+body, "package x\n\nval api = makeApi(\"https://other.example/\")\n"), asWritten...)
	assertRoutes(t, run("package x\n\nclass Factory {\n    fun makeApi"+body+"}\n", "package x\n\nval api = Factory().makeApi()\n"), asWritten...)
	assertRoutes(t, run("package x\n\nclass Factory {\n    companion object {\n        fun makeApi"+body+"    }\n}\n", "package x\n\nval api = Factory.makeApi()\n"), joined...)
}

// A path that starts with a path parameter is relative too; one whose constant the
// extractor could not read is left alone, since it may hold a URL of its own.
func TestRetrofitBaseURL_LeadingParameterAndTemplate(t *testing.T) {
	api := "package x\n\ninterface Api {\n    @GET(\"{id}/details\")\n    fun d(id: String): String\n\n    @GET(\"${Other.PATH}/x\")\n    fun o(): String\n}\n"
	got := retrofitRouteNames(t, map[string]string{
		"src/main/java/x/Api.kt":    api,
		"src/main/java/x/Client.kt": builderFile(`"https://api.example/api/v1/"`),
	})
	assertRoutes(t, got, "GET /api/v1/{id}/details", "GET ${Other.PATH}/x")
}

// A Kotlin interface created by a Java builder: `new Retrofit.Builder()`, the class
// literal `Api.class`, and a `static final String` base URL.
func TestRetrofitBaseURL_JavaBuilder(t *testing.T) {
	java := `package x;

import retrofit2.Retrofit;

public final class ApiClient {
    static final String BASE_URL = "https://api.example/api/v1/";

    public static Api create() {
        return new Retrofit.Builder()
            .baseUrl(BASE_URL)
            .build()
            .create(Api.class);
    }
}
`
	got := retrofitRouteNames(t, map[string]string{
		"src/main/java/x/Api.kt":         retrofitAPI,
		"src/main/java/x/ApiClient.java": java,
	})
	assertRoutes(t, got, "GET /api/v1/products", "GET /api/v1/orders", "POST /api/v1/cart/items/{id}", "GET /health", "GET assets/list")
}

// retrofitRouteHosts extracts the repository and returns "METHOD name host" for
// every Retrofit client route tagged external, sorted.
func retrofitRouteHosts(t *testing.T, files map[string]string) []string {
	t.Helper()
	dir, rel := writeKotlinRepo(t, files)
	all, err := New().Extract(context.Background(), dir, rel)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, f := range all {
		if f.Kind == facts.KindRoute && f.Props[facts.PropSource] == facts.RouteSourceRetrofit && f.Props["external"] == true {
			out = append(out, f.Props["method"].(string)+" "+f.Name+" "+f.Props["host"].(string))
		}
	}
	sort.Strings(out)
	return out
}

// A base URL read with certainty names the host of every call that does not name
// its own: those routes are tagged external with that host, as a full URL in the
// annotation is, also when the base is a host alone. The name is unchanged.
func TestRetrofitBaseURL_LiteralHostTagsExternal(t *testing.T) {
	for _, base := range []string{`"https://api.example/"`, `"https://api.example"`} {
		got := retrofitRouteHosts(t, map[string]string{
			"src/main/java/x/Api.kt":    retrofitAPI,
			"src/main/java/x/Client.kt": builderFile(base),
		})
		assertRoutes(t, got, "GET products api.example", "GET orders api.example", "POST cart/items/{id} api.example",
			"GET /health api.example", "GET assets/list cdn.example")
	}
	got := retrofitRouteHosts(t, map[string]string{
		"src/main/java/x/Api.kt":    retrofitAPI,
		"src/main/java/x/Client.kt": builderFile(`"https://api.example/api/v1/"`),
	})
	assertRoutes(t, got, "GET /api/v1/products api.example", "GET /api/v1/orders api.example",
		"POST /api/v1/cart/items/{id} api.example", "GET /health api.example", "GET assets/list cdn.example")
}

// No host tag when the base URL is not read with certainty, when builders disagree
// on the host, or for a template that may hold a URL of its own.
func TestRetrofitBaseURL_HostUncertainStaysUntagged(t *testing.T) {
	only := []string{"GET assets/list cdn.example"}
	// Not resolvable.
	assertRoutes(t, retrofitRouteHosts(t, map[string]string{
		"src/main/java/x/Api.kt":    retrofitAPI,
		"src/main/java/x/Client.kt": builderFile(`settings.url`),
	}), only...)
	// Two builders, two hosts.
	assertRoutes(t, retrofitRouteHosts(t, map[string]string{
		"src/main/java/x/Api.kt":     retrofitAPI,
		"src/main/java/x/Client.kt":  builderFile(`"https://api.example/"`),
		"src/main/java/x/Client2.kt": strings.Replace(builderFile(`"https://other.example/"`), "val api:", "val api2:", 1),
	}), only...)
	// Build types on two hosts with one path: the path is joined, the host unknown.
	build := `android {
    buildTypes {
        debug { buildConfigField("String", "API_BASE_URL", "\"http://10.0.2.2:8080/api/v1/\"") }
        release { buildConfigField("String", "API_BASE_URL", "\"https://api.example/api/v1/\"") }
    }
}
`
	assertRoutes(t, retrofitRouteHosts(t, map[string]string{
		"app/build.gradle.kts":          build,
		"app/src/main/java/x/Api.kt":    retrofitAPI,
		"app/src/main/java/x/Client.kt": builderFile(`BuildConfig.API_BASE_URL`),
	}), only...)
	// A template the extractor could not read.
	api := "package x\n\ninterface Api {\n    @GET(\"${Other.PATH}/x\")\n    fun o(): String\n\n    @GET(\"{id}/details\")\n    fun d(id: String): String\n}\n"
	assertRoutes(t, retrofitRouteHosts(t, map[string]string{
		"src/main/java/x/Api.kt":    api,
		"src/main/java/x/Client.kt": builderFile(`"https://api.example/"`),
	}), "GET {id}/details api.example")
}

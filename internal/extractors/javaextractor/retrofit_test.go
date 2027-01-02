package javaextractor

import (
	"sort"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// retrofitRoutes returns "METHOD name" for every Retrofit client route, sorted, and
// the facts by that key.
func retrofitRoutes(ff []facts.Fact) ([]string, map[string]facts.Fact) {
	var keys []string
	byKey := map[string]facts.Fact{}
	for _, f := range ff {
		if f.Kind == facts.KindRoute && f.Props[facts.PropSource] == facts.RouteSourceRetrofit {
			k := f.Props["method"].(string) + " " + f.Name
			keys = append(keys, k)
			byKey[k] = f
		}
	}
	sort.Strings(keys)
	return keys, byKey
}

const javaRetrofitAPI = `package x;

import java.util.List;
import retrofit2.Call;
import retrofit2.http.*;

public interface Api {
    String PREFIX = "catalog";
    static final String ORDERS = "orders";

    @GET("products")
    Call<List<String>> products();

    @GET(value = "users/{id}")
    Call<String> user(@Path("id") String id);

    @POST(PREFIX + "/items")
    Call<Void> add();

    @DELETE(ORDERS)
    Call<Void> clear();

    @GET("https://cdn.example/assets/list?v=1")
    Call<List<String>> assets();

    @GET(Other.PATH + "/x")
    Call<String> other();
}
`

// A Retrofit interface written in Java declares client routes by the rules a Kotlin
// one does: positional and `value =` arguments, the file's String constants, a full
// URL tagged external with its host. The interface method is each route's caller.
func TestRetrofit_JavaInterfaceRoutes(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"src/main/java/x/Api.java": javaRetrofitAPI,
	})
	keys, byKey := retrofitRoutes(ff)
	want := []string{"DELETE orders", "GET ${Other.PATH}/x", "GET assets/list", "GET products", "GET users/{id}", "POST catalog/items"}
	if strings.Join(keys, "\n") != strings.Join(want, "\n") {
		t.Fatalf("routes:\n got  %q\n want %q", keys, want)
	}
	p := byKey["GET products"]
	if p.Props["language"] != "java" || p.Props[facts.PropRole] != facts.RoleClient || p.Props["framework"] != "retrofit" {
		t.Errorf("GET products props = %v", p.Props)
	}
	if p.Props[facts.PropCaller] != "src/main/java/x.Api.products" {
		t.Errorf("caller = %v, want src/main/java/x.Api.products", p.Props[facts.PropCaller])
	}
	if p.Line != 11 {
		t.Errorf("line = %d, want 11", p.Line)
	}
	a := byKey["GET assets/list"]
	if a.Props["external"] != true || a.Props["host"] != "cdn.example" {
		t.Errorf("full URL props = %v, want external host cdn.example", a.Props)
	}
	if _, ok := byKey["GET products"].Props["external"]; ok {
		t.Errorf("a relative path with no builder is not external: %v", byKey["GET products"].Props)
	}
}

// Without an import of Retrofit's annotations, an @GET("...") is another library's
// (and a test source declares fake endpoints): no route.
func TestRetrofit_JavaNeedsRetrofitImport(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"src/main/java/x/Api.java":     strings.Replace(javaRetrofitAPI, "import retrofit2.http.*;", "import other.http.*;", 1),
		"src/test/java/x/FakeApi.java": strings.Replace(javaRetrofitAPI, "interface Api", "interface FakeApi", 1),
	})
	if keys, _ := retrofitRoutes(ff); len(keys) != 0 {
		t.Errorf("routes = %q, want none", keys)
	}
}

// A Java builder's literal base URL path is joined onto the interface's relative
// paths, and its host tags them external, as for Kotlin.
func TestRetrofit_JavaBuilderBaseURL(t *testing.T) {
	client := `package x;

import retrofit2.Retrofit;

public final class ApiClient {
    private static final String BASE_URL = "https://api.example.com/api/v1/";

    public static Api create() {
        return new Retrofit.Builder()
            .baseUrl(BASE_URL)
            .build()
            .create(Api.class);
    }
}
`
	ff := extractAll(t, map[string]string{
		"src/main/java/x/Api.java":       javaRetrofitAPI,
		"src/main/java/x/ApiClient.java": client,
	})
	keys, byKey := retrofitRoutes(ff)
	want := []string{"DELETE /api/v1/orders", "GET ${Other.PATH}/x", "GET /api/v1/products", "GET /api/v1/users/{id}", "GET assets/list", "POST /api/v1/catalog/items"}
	if strings.Join(keys, "\n") != strings.Join(want, "\n") {
		t.Fatalf("routes:\n got  %q\n want %q", keys, want)
	}
	if p := byKey["GET /api/v1/products"]; p.Props["external"] != true || p.Props["host"] != "api.example.com" {
		t.Errorf("joined route props = %v, want external host api.example.com", p.Props)
	}
	if p := byKey["GET ${Other.PATH}/x"]; p.Props["external"] != nil {
		t.Errorf("an unread template may hold its own URL; got %v", p.Props)
	}
	if p := byKey["GET assets/list"]; p.Props["host"] != "cdn.example" {
		t.Errorf("a full URL keeps its own host; got %v", p.Props)
	}
}

// The base URL a builder kept in a variable sets, then creates the interface from.
func TestRetrofit_JavaBuilderThroughVariable(t *testing.T) {
	client := `package x;

import retrofit2.Retrofit;

public final class ApiClient {
    public static Api create() {
        Retrofit retrofit = new Retrofit.Builder()
            .baseUrl("https://api.example.com/v2/")
            .build();
        return retrofit.create(Api.class);
    }
}
`
	ff := extractAll(t, map[string]string{
		"src/main/java/x/Api.java":       javaRetrofitAPI,
		"src/main/java/x/ApiClient.java": client,
	})
	_, byKey := retrofitRoutes(ff)
	if _, ok := byKey["GET /v2/products"]; !ok {
		keys, _ := retrofitRoutes(ff)
		t.Errorf("routes = %q, want GET /v2/products", keys)
	}
}

// A build script now feeds the extractor's output through BuildConfig fields.
func TestRetrofit_JavaBuildFileAffectsKey(t *testing.T) {
	if !New().AffectsKey("app/build.gradle") || !New().AffectsKey("app/build.gradle.kts") {
		t.Error("a build script must be part of the Java extractor's cache key")
	}
}

// A base URL passed in as a parameter is the caller's to choose: a constant of the
// same name elsewhere does not decide it.
func TestRetrofit_JavaBuilderParameterNotResolved(t *testing.T) {
	client := `package x;

import retrofit2.Retrofit;

public final class ApiClient {
    public static Api create(String baseUrl) {
        return new Retrofit.Builder().baseUrl(baseUrl).build().create(Api.class);
    }
}
`
	ff := extractAll(t, map[string]string{
		"src/main/java/x/Api.java":       javaRetrofitAPI,
		"src/main/java/x/ApiClient.java": client,
		"src/main/java/x/Config.java":    "package x;\n\nclass Config {\n    static final String baseUrl = \"https://api.example.com/v9/\";\n}\n",
	})
	_, byKey := retrofitRoutes(ff)
	if _, ok := byKey["GET products"]; !ok {
		keys, _ := retrofitRoutes(ff)
		t.Errorf("routes = %q, want GET products as written", keys)
	}
}

// A Java and a Kotlin interface of one simple name are two interfaces, whichever
// language is extracted: the base URL of the one a builder creates joins neither,
// as with two Kotlin ones. A comment naming an interface is not a declaration.
func TestRetrofit_SameNameInBothLanguagesIsNotJoined(t *testing.T) {
	const builder = `package shop
import retrofit2.Retrofit
object Client {
    val api: Api = Retrofit.Builder()
        .baseUrl("https://shop.example.com/api/v1/")
        .build()
        .create(Api::class.java)
}
`
	const java = `package legacy;
import retrofit2.Call;
import retrofit2.http.GET;
public interface Api {
    @GET("reports")
    Call<String> reports();
}
`
	const kotlin = `package shop
import retrofit2.http.GET
interface Api {
    @GET("products")
    fun products(): Call<String>
}
`
	ff := extractAll(t, map[string]string{
		"src/main/java/legacy/Api.java":  java,
		"src/main/kotlin/shop/Api.kt":    kotlin,
		"src/main/kotlin/shop/Client.kt": builder,
	})
	keys, _ := retrofitRoutes(ff)
	if strings.Join(keys, ",") != "GET reports" {
		t.Errorf("with a Kotlin Api beside it, routes = %q, want the path as written", keys)
	}

	// The only Api is still joined, though a Kotlin builder creates it.
	ff = extractAll(t, map[string]string{
		"src/main/java/legacy/Api.java":  java,
		"src/main/kotlin/shop/Client.kt": builder,
		"src/main/kotlin/shop/Other.kt":  "package shop\n// interface Api { @GET(\"old\") }\ninterface Unrelated\n",
	})
	keys, _ = retrofitRoutes(ff)
	if strings.Join(keys, ",") != "GET /api/v1/reports" {
		t.Errorf("with one Api, routes = %q, want it joined", keys)
	}
}

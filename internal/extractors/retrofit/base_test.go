package retrofit

import (
	"strings"
	"testing"
)

// The interfaces the other language's sources are read for: those that declare an
// endpoint themselves, comments aside.
func TestRetrofit_DeclaredInterfaces(t *testing.T) {
	const kotlin = `
// interface Commented { @GET("x") }
/* interface Blocked {
   @GET("x") } */
interface Plain
interface Outer {
    interface Inner : Base<String> {
        @GET("items/{id}")
        fun item(): String
    }
}
interface Service { @POST("a//b") fun send(c: Char = '{') }
interface Marker
interface Following { @GET("y") fun y() }
`
	if got := strings.Join(declaredInterfaces(kotlin, false), ","); got != "Inner,Service,Following" {
		t.Errorf("Kotlin interfaces = %q, want Inner,Service,Following", got)
	}
	const java = `
import retrofit2.http.GET;
public interface Api<T> extends Base {
    @GET("products")
    Call<T> products();
}
`
	if got := strings.Join(declaredInterfaces(java, true), ","); got != "Api" {
		t.Errorf("Java interfaces = %q, want Api", got)
	}
	if got := declaredInterfaces(`interface Api { @GET("x") String x(); }`, true); got != nil {
		t.Errorf("without Retrofit's import, Java interfaces = %q, want none", got)
	}
}

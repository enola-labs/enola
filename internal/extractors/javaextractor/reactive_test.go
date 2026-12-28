package javaextractor

import (
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// #895: an RxJava operator on a chain that carries one value runs its lambda once,
// so it is not a loop. The same operator on a Stream, or on an Rx chain that starts
// from a collection, runs per element and stays one.

const reactiveClient = `package com.ex;
import io.reactivex.Single;
import org.springframework.cloud.openfeign.FeignClient;
@FeignClient("users")
public interface UserClient {
    Single<String> login();
    Single<String> profile(String login);
}
`

func scalingLoopCalls(t *testing.T, ff []facts.Fact, name string) []string {
	t.Helper()
	f, ok := findFact(ff, name)
	if !ok {
		t.Fatalf("missing symbol %q; got %v", name, names(ff))
	}
	return jStrSlice(f, "calls_in_scaling_loop")
}

func TestReactiveChainOfOneValueIsNotALoop(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"src/main/java/com/ex/UserClient.java": reactiveClient,
		"src/main/java/com/ex/JavaRepo.java": `package com.ex;
import io.reactivex.Observable;
import io.reactivex.Single;
import java.util.List;
public class JavaRepo {
    private final UserClient client;
    public JavaRepo(UserClient client) { this.client = client; }
    public Single<String> once() {
        return client.login().flatMap(login -> client.profile(login));
    }
    public Single<Object> mapped() {
        return client.login().map(login -> client.profile(login)).filter(p -> p != null).toSingle();
    }
    public Observable<String> perElementFlatMap(List<String> logins) {
        return Observable.fromIterable(logins).flatMap(login -> client.profile(login).toObservable());
    }
    public Observable<String> perElementAfterFilter(List<String> logins) {
        return Observable.fromIterable(logins).filter(l -> !l.isEmpty()).flatMap(login -> client.profile(login).toObservable());
    }
    public Observable<String> flattened() {
        return client.login().flattenAsObservable(l -> List.of(l, l)).flatMap(login -> client.profile(login).toObservable());
    }
}
`,
	})
	for _, name := range []string{"src/main/java/com/ex.JavaRepo.once", "src/main/java/com/ex.JavaRepo.mapped"} {
		if got := scalingLoopCalls(t, ff, name); len(got) != 0 {
			t.Errorf("%s calls_in_scaling_loop = %v, want none: the chain carries one value", name, got)
		}
	}
	for _, name := range []string{"src/main/java/com/ex.JavaRepo.perElementFlatMap", "src/main/java/com/ex.JavaRepo.perElementAfterFilter", "src/main/java/com/ex.JavaRepo.flattened"} {
		if got := scalingLoopCalls(t, ff, name); len(got) == 0 {
			t.Errorf("%s calls_in_scaling_loop is empty, want the per-element call", name)
		}
	}
}

// GUARD: a Stream is a loop also in a file that uses RxJava.
func TestStreamInAReactiveFileIsStillALoop(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"src/main/java/com/ex/UserClient.java": reactiveClient,
		"src/main/java/com/ex/StreamRepo.java": `package com.ex;
import io.reactivex.Single;
import java.util.Arrays;
import java.util.List;
import java.util.stream.Stream;
public class StreamRepo {
    private final UserClient client;
    public StreamRepo(UserClient client) { this.client = client; }
    public Single<String> once() {
        return client.login().flatMap(login -> client.profile(login));
    }
    public List<Object> mapped(List<String> logins) {
        return logins.stream().map(l -> client.profile(l)).collect(java.util.stream.Collectors.toList());
    }
    public List<Object> flatMapped(List<String> logins) {
        return logins.stream().flatMap(l -> Stream.of(client.profile(l))).collect(java.util.stream.Collectors.toList());
    }
    public long ofArray(String[] logins) {
        return Arrays.stream(logins).map(l -> client.profile(l)).count();
    }
    public long fromVariable(Stream<String> logins) {
        return logins.map(l -> client.profile(l)).count();
    }
}
`,
	})
	if got := scalingLoopCalls(t, ff, "src/main/java/com/ex.StreamRepo.once"); len(got) != 0 {
		t.Errorf("StreamRepo.once calls_in_scaling_loop = %v, want none", got)
	}
	for _, m := range []string{"mapped", "flatMapped", "ofArray", "fromVariable"} {
		if got := scalingLoopCalls(t, ff, "src/main/java/com/ex.StreamRepo."+m); len(got) == 0 {
			t.Errorf("StreamRepo.%s calls_in_scaling_loop is empty, want the per-element call", m)
		}
	}
}

// GUARD: without an RxJava or Reactor import, flatMap is a Stream's and stays a loop.
func TestFlatMapWithoutAReactiveImportIsALoop(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"src/main/java/com/ex/PlainRepo.java": `package com.ex;
public class PlainRepo {
    private final Client client;
    public PlainRepo(Client client) { this.client = client; }
    public long run() {
        return client.names().flatMap(n -> client.lookup(n)).count();
    }
}
`,
	})
	if got := scalingLoopCalls(t, ff, "src/main/java/com/ex.PlainRepo.run"); len(got) == 0 {
		t.Errorf("PlainRepo.run calls_in_scaling_loop is empty, want client.lookup")
	}
}

package javaextractor

import (
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// #895: a reactive operator on a chain of one value runs its lambda once, so it is
// not a loop. The same operator on a Stream, a Flux, a Flowable, an Observable from a
// collection, or a chain whose type is not known, runs per element and stays one.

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

func assertNoLoop(t *testing.T, ff []facts.Fact, class string, methods ...string) {
	t.Helper()
	for _, m := range methods {
		if got := scalingLoopCalls(t, ff, class+"."+m); len(got) != 0 {
			t.Errorf("%s.%s calls_in_scaling_loop = %v, want none: the chain carries one value", class, m, got)
		}
	}
}

func assertLoop(t *testing.T, ff []facts.Fact, class string, methods ...string) {
	t.Helper()
	for _, m := range methods {
		if got := scalingLoopCalls(t, ff, class+"."+m); len(got) == 0 {
			t.Errorf("%s.%s calls_in_scaling_loop is empty, want the per-element call", class, m)
		}
	}
}

func TestReactiveChainOfOneValueIsNotALoop(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"src/main/java/com/ex/UserClient.java": reactiveClient,
		"src/main/java/com/ex/JavaRepo.java": `package com.ex;
import io.reactivex.Observable;
import io.reactivex.Single;
import io.reactivex.schedulers.Schedulers;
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
    public String blocking() {
        return client.login().flatMap(login -> client.profile(login)).subscribeOn(Schedulers.io()).blockingGet();
    }
    public Single<String> fromLocal() {
        Single<String> login = client.login();
        return login.flatMap(l -> client.profile(l));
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
	assertNoLoop(t, ff, "src/main/java/com/ex.JavaRepo", "once", "mapped", "blocking", "fromLocal")
	assertLoop(t, ff, "src/main/java/com/ex.JavaRepo", "perElementFlatMap", "perElementAfterFilter", "flattened")
}

// The cases from the review of #896: real loops that judging by a visible source
// alone lost.
func TestReactiveChainOfManyValuesStaysALoop(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"src/main/java/com/ex/UserClient.java": reactiveClient,
		"src/main/java/com/ex/ManyRepo.java": `package com.ex;
import io.reactivex.Flowable;
import io.reactivex.Observable;
import java.util.List;
public class ManyRepo {
    private final UserClient client;
    private final Flowable<String> logins;
    public ManyRepo(UserClient client, Flowable<String> logins) { this.client = client; this.logins = logins; }
    public Flowable<String> fromParameter(Flowable<String> users) {
        return users.flatMap(u -> client.profile(u).toFlowable());
    }
    public Flowable<String> fromField() {
        return logins.flatMap(u -> client.profile(u).toFlowable());
    }
    public Flowable<String> fromLocal(List<String> names) {
        Flowable<String> users = Flowable.fromIterable(names);
        return users.flatMap(u -> client.profile(u).toFlowable());
    }
    public Flowable<String> fromMethod() {
        return all().flatMap(u -> client.profile(u).toFlowable());
    }
    private Flowable<String> all() { return logins; }
    public Observable<String> fromAnEarlierLambda(Observable<List<String>> pages) {
        return client.login().toObservable()
            .flatMap(login -> Observable.fromIterable(List.of(login, login)))
            .flatMap(item -> client.profile(item).toObservable());
    }
    public Observable<String> fromAHelpersArgument(List<String> data) {
        return RxHelper.getObservable(Observable.fromIterable(data)).flatMap(d -> client.profile(d).toObservable());
    }
    public void unknownType() {
        client.login().flatMap(login -> client.profile(login));
    }
}
`,
	})
	assertLoop(t, ff, "src/main/java/com/ex.ManyRepo",
		"fromParameter", "fromField", "fromLocal", "fromMethod", "fromAnEarlierLambda", "fromAHelpersArgument", "unknownType")
}

// Reactor: a Flux, and a chain whose type is not known, stay loops. Only a known Mono
// is one value.
func TestReactorFluxStaysALoopAndMonoIsNot(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"src/main/java/com/ex/Template.java": `package com.ex;
import reactor.core.publisher.Flux;
import reactor.core.publisher.Mono;
public interface Template {
    Flux<String> scan(String pattern);
    Mono<String> findOne(String key);
    Mono<Object> fetch(String key);
}
`,
		"src/main/java/com/ex/RouteRepo.java": `package com.ex;
import reactor.core.publisher.Flux;
import reactor.core.publisher.Mono;
public class RouteRepo {
    private final Template template;
    private final Flux<String> keys;
    public RouteRepo(Template template, Flux<String> keys) { this.template = template; this.keys = keys; }
    public Flux<Object> fromParameter(Flux<String> users) {
        return users.flatMap(u -> template.fetch(u));
    }
    public Flux<Object> fromField() {
        return keys.flatMap(k -> template.fetch(k));
    }
    public Flux<Object> unknownType() {
        return template.scan("routes").flatMap(key -> template.fetch(key));
    }
    public Object unknownAndUnused() {
        template.scan("routes").flatMap(key -> template.fetch(key));
        return null;
    }
    public Mono<Object> mono(Mono<String> id) {
        return id.flatMap(i -> template.fetch(i));
    }
    public Mono<Object> returnedAsMono() {
        return template.findOne("route").flatMap(r -> template.fetch(r));
    }
}
`,
	})
	assertLoop(t, ff, "src/main/java/com/ex.RouteRepo", "fromParameter", "fromField", "unknownAndUnused")
	assertNoLoop(t, ff, "src/main/java/com/ex.RouteRepo", "mono", "returnedAsMono")
	// unknownType returns a Flux, so it stays a loop for that reason too.
	assertLoop(t, ff, "src/main/java/com/ex.RouteRepo", "unknownType")
}

// GUARD: a Stream is a loop also in a file that uses RxJava, including one from a
// method of another file or held in a var.
func TestStreamInAReactiveFileIsStillALoop(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"src/main/java/com/ex/UserClient.java": reactiveClient,
		"src/main/java/com/ex/StreamRepo.java": `package com.ex;
import io.reactivex.Single;
import java.util.Arrays;
import java.util.List;
import java.util.stream.Collectors;
import java.util.stream.Stream;
public class StreamRepo {
    private final UserClient client;
    private final Names helper;
    public StreamRepo(UserClient client, Names helper) { this.client = client; this.helper = helper; }
    public Single<String> once() {
        return client.login().flatMap(login -> client.profile(login));
    }
    public List<Object> mapped(List<String> logins) {
        return logins.stream().map(l -> client.profile(l)).collect(Collectors.toList());
    }
    public List<Object> flatMapped(List<String> logins) {
        return logins.stream().flatMap(l -> Stream.of(client.profile(l))).collect(Collectors.toList());
    }
    public long ofArray(String[] logins) {
        return Arrays.stream(logins).map(l -> client.profile(l)).count();
    }
    public long fromVariable(Stream<String> logins) {
        return logins.map(l -> client.profile(l)).count();
    }
    public List<Object> fromAnotherFile() {
        return helper.names().map(n -> client.profile(n)).collect(Collectors.toList());
    }
    public Object[] fromAVar() {
        var names = helper.names();
        return names.map(n -> client.profile(n)).toArray();
    }
    public Stream<Object> returnedAsStream() {
        return helper.names().map(n -> client.profile(n));
    }
}
`,
	})
	assertNoLoop(t, ff, "src/main/java/com/ex.StreamRepo", "once")
	assertLoop(t, ff, "src/main/java/com/ex.StreamRepo",
		"mapped", "flatMapped", "ofArray", "fromVariable", "fromAnotherFile", "fromAVar", "returnedAsStream")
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
	assertLoop(t, ff, "src/main/java/com/ex.PlainRepo", "run")
}

// A chain whose type is not known in the file is one value when it says so itself:
// a call earlier in it that makes one value of many, or, with RxJava, a flatMap lambda
// that returns an Observable, Single or Maybe, which a Flowable's flatMap cannot take.
func TestReactiveChainThatSaysItCarriesOneValue(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"src/main/java/com/ex/UserClient.java": reactiveClient,
		"src/main/java/com/ex/Presenter.java": `package com.ex;
import io.reactivex.Flowable;
import io.reactivex.Observable;
public class Presenter {
    private final UserClient client;
    private final Api api;
    public Presenter(UserClient client, Api api) { this.client = client; this.api = api; }
    public void afterSingle() {
        use(api.delete("x").single().flatMap(n -> client.profile("x")));
    }
    public void lambdaReturnsObservable() {
        use(api.commit("x").flatMap(c -> {
            client.profile(c);
            return Observable.just(c);
        }));
    }
    public void lambdaReturnsFlowable() {
        use(api.items().flatMap(i -> {
            client.profile(i);
            return Flowable.just(i);
        }));
    }
    private void use(Object o) {}
}
`,
	})
	assertNoLoop(t, ff, "src/main/java/com/ex.Presenter", "afterSingle", "lambdaReturnsObservable")
	assertLoop(t, ff, "src/main/java/com/ex.Presenter", "lambdaReturnsFlowable")
}

// Review of #896: a call on a chain of one value runs once each time the chain does,
// so inside a real loop (a for, or a Flux's flatMap) it is still made per element.
func TestOneValueChainInsideALoopIsStillInTheLoop(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"src/main/java/com/ex/Client.java": `package com.ex;
import reactor.core.publisher.Mono;
public interface Client {
    Mono<String> login();
    Mono<String> profile(String login);
}
`,
		"src/main/java/com/ex/Users.java": `package com.ex;
import java.util.List;
import reactor.core.publisher.Flux;
import reactor.core.publisher.Mono;
public class Users {
    private final Client client;
    public Users(Client client) { this.client = client; }
    public void inAFor(List<String> users) {
        for (String u : users) {
            Mono<String> m = client.login();
            m.flatMap(x -> client.profile(x)).subscribe();
        }
    }
    public Flux<String> inAFluxFlatMap(Flux<String> users) {
        return users.flatMap(u -> {
            Mono<String> m = client.login();
            return m.flatMap(x -> client.profile(x));
        });
    }
    public Mono<String> once() {
        Mono<String> m = client.login();
        return m.flatMap(x -> client.profile(x));
    }
}
`,
	})
	const class = "src/main/java/com/ex.Users"
	for _, m := range []string{"inAFor", "inAFluxFlatMap"} {
		got := scalingLoopCalls(t, ff, class+"."+m)
		found := false
		for _, c := range got {
			if c == "src/main/java/com/ex.Client.profile" {
				found = true
			}
		}
		if !found {
			t.Errorf("%s.%s calls_in_scaling_loop = %v, want Client.profile: it runs per user", class, m, got)
		}
	}
	assertNoLoop(t, ff, class, "once")
}

// Review of #896: an operator that makes one value of many, after the call, means a
// one-value type at the end of the chain says nothing about the chain before it.
func TestOneValueReturnAfterACollapsingOperatorIsALoop(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"src/main/java/com/ex/Routes.java": `package com.ex;
import reactor.core.publisher.Flux;
import reactor.core.publisher.Mono;
public interface Routes {
    Flux<String> all();
    Mono<Boolean> verify(String route);
}
`,
		"src/main/java/com/ex/Gateway.java": `package com.ex;
import java.util.List;
import reactor.core.publisher.Mono;
public class Gateway {
    private final Routes routes;
    public Gateway(Routes routes) { this.routes = routes; }
    public Mono<String> singleOrEmpty() {
        return routes.all().filter(r -> routes.verify(r) != null).singleOrEmpty();
    }
    public Mono<String> thenReturn() {
        return routes.all().flatMap(r -> routes.verify(r)).thenReturn("ok");
    }
    public Mono<Boolean> hasElements() {
        return routes.all().filter(r -> routes.verify(r) != null).hasElements();
    }
    public Mono<List<String>> collectSortedList() {
        return routes.all().filter(r -> routes.verify(r) != null).collectSortedList();
    }
    public Mono<Void> thenEmpty() {
        return routes.all().flatMap(r -> routes.verify(r)).thenEmpty(Mono.empty());
    }
}
`,
		"src/main/java/com/ex/Lookup.java": `package com.ex;
import io.reactivex.Maybe;
import io.reactivex.Observable;
public interface Lookup {
    Observable<String> names();
    Maybe<String> verify(String name);
}
`,
		"src/main/java/com/ex/RxGateway.java": `package com.ex;
import io.reactivex.Maybe;
public class RxGateway {
    private final Lookup lookup;
    public RxGateway(Lookup lookup) { this.lookup = lookup; }
    public Maybe<String> firstElement() {
        return lookup.names().filter(n -> lookup.verify(n) != null).firstElement();
    }
    public Maybe<String> lastElement() {
        return lookup.names().filter(n -> lookup.verify(n) != null).lastElement();
    }
}
`,
	})
	assertLoop(t, ff, "src/main/java/com/ex.Gateway",
		"singleOrEmpty", "thenReturn", "hasElements", "collectSortedList", "thenEmpty")
	assertLoop(t, ff, "src/main/java/com/ex.RxGateway", "firstElement", "lastElement")
}

// #897: a per-element source stored in a local first is judged as the same chain
// written inline. A local of one value, and the same name in a sibling block, are not.
func TestPerElementSourceInALocalStaysALoop(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"src/main/java/com/ex/UserClient.java": reactiveClient,
		"src/main/java/com/ex/LocalRepo.java": `package com.ex;
import io.reactivex.Observable;
import io.reactivex.Single;
import java.util.List;
public class LocalRepo {
    private final UserClient client;
    public LocalRepo(UserClient client) { this.client = client; }
    public Observable<String> fromLocal(List<String> logins) {
        Observable<String> each = Observable.fromIterable(logins);
        return each.flatMap(login -> client.profile(login).toObservable());
    }
    public Observable<String> filteredLocal(List<String> logins) {
        Observable<String> each = Observable.fromIterable(logins);
        return each.filter(l -> !l.isEmpty()).flatMap(login -> client.profile(login).toObservable());
    }
    public Observable<String> varLocal(List<String> logins) {
        var each = Observable.fromIterable(logins);
        return each.flatMap(login -> client.profile(login).toObservable());
    }
    public Single<String> oneValueLocal() {
        Single<String> login = client.login();
        return login.flatMap(l -> client.profile(l));
    }
    public void siblingBlocks(List<String> logins) {
        {
            Observable<String> each = Observable.fromIterable(logins);
            each.toList().subscribe();
        }
        {
            Single<String> each = client.login();
            each.flatMap(l -> client.profile(l)).subscribe();
        }
    }
}
`,
	})
	const class = "src/main/java/com/ex.LocalRepo"
	assertLoop(t, ff, class, "fromLocal", "filteredLocal", "varLocal")
	assertNoLoop(t, ff, class, "oneValueLocal", "siblingBlocks")
}

// #897: a flatMap whose lambda returns a Flowable is a Flowable's, also when the chain
// starts from a method of another file and ends in subscribe(), which a Flowable has too.
func TestFlatMapReturningAFlowableIsALoop(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"src/main/java/com/ex/UserClient.java": reactiveClient,
		"src/main/java/com/ex/Feed.java": `package com.ex;
import io.reactivex.Flowable;
import io.reactivex.Observable;
public interface Feed {
    Flowable<String> logins();
    Observable<String> latest();
}
`,
		"src/main/java/com/ex/FeedRepo.java": `package com.ex;
import io.reactivex.Flowable;
public class FeedRepo {
    private final UserClient client;
    private final Feed feed;
    public FeedRepo(UserClient client, Feed feed) { this.client = client; this.feed = feed; }
    public void toFlowable() {
        feed.logins().flatMap(login -> client.profile(login).toFlowable()).subscribe();
    }
    public void staticFlowable() {
        feed.logins().flatMap(login -> {
            client.profile(login);
            return Flowable.just(login);
        }).subscribe();
    }
    public void convertedToObservable() {
        feed.latest().flatMap(login -> {
            client.profile(login);
            return Flowable.just(login).toObservable();
        }).subscribe();
    }
}
`,
	})
	const class = "src/main/java/com/ex.FeedRepo"
	assertLoop(t, ff, class, "toFlowable", "staticFlowable")
	assertNoLoop(t, ff, class, "convertedToObservable")
}

// Review of #898: a local declared as one value holds one, also when its initializer
// is made from a per-element source (collapsed by toList, or a Stream passed as an
// argument).
func TestLocalDeclaredAsOneValueIsNotALoop(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"src/main/java/com/ex/FindClient.java": `package com.ex;
import io.reactivex.Single;
import java.util.List;
import org.springframework.cloud.openfeign.FeignClient;
@FeignClient("users")
public interface FindClient {
    Single<String> find(List<String> ids);
    Single<String> profile(String user);
}
`,
		"src/main/java/com/ex/FindRepo.java": `package com.ex;
import io.reactivex.Observable;
import io.reactivex.Single;
import java.util.List;
import java.util.stream.Collectors;
public class FindRepo {
    private final FindClient client;
    public FindRepo(FindClient client) { this.client = client; }
    public Single<String> collapsed(List<String> ids) {
        Single<List<String>> all = Observable.fromIterable(ids).toList();
        return all.flatMap(list -> client.find(list));
    }
    public Single<String> streamArgument(List<String> ids) {
        Single<String> user = client.find(ids.stream().filter(i -> i != null).collect(Collectors.toList()));
        return user.flatMap(u -> client.profile(u));
    }
}
`,
	})
	assertNoLoop(t, ff, "src/main/java/com/ex.FindRepo", "collapsed", "streamArgument")
}

# Java — what enola extracts

Parsed with tree-sitter. Detected by a `pom.xml` (Maven) or any `.java` source. A Gradle
build file alone does **not** trigger it — Kotlin and Android use Gradle too, and guessing
wrong there means running the wrong extractor over an entire repository.

Fixture: [`java_sample`](../../internal/engine/testdata/repos/java_sample/)

## At a glance

| You write | enola stores | Kind |
|---|---|---|
| a package directory | one module | `module` |
| `class` / `interface` / `enum` | a symbol with `fqn` and `abstract` | `symbol` |
| a method | a symbol with `receiver`, `cyclomatic` | `symbol` |
| what an `enum` declares after its constants | fields, constructors and methods, as in a class; the constants call the constructor | `symbol` |
| `@JsonCreator`, `@JsonValue` and the other Jackson method annotations | `framework_registered=true`: Jackson is the caller | props |
| `@Override` on a method | `override=true` — kept out of the dead-code report, since an override is reached through its supertype | props |
| `final` on a class or method | `final=true` — the inheritance ban javac enforces; `enola check --fail-on final-inheritance` verdicts any type that derives from it | props |
| a method that calls itself | `recursive_self=true` | props |
| `import …` | a dependency tagged `internal` / `external` | `dependency` |
| `@Repository`, `@Service`, `@Controller` | `framework=spring`, `component=repository` | props |
| a JPA repository method | `performs_io=true`, `io_direct=true` | props |
| `@Component` / `@Module` (Dagger, Hilt) | `di_component=true` / `di_module=true` | props |
| a class a `META-INF` file registers (ServiceLoader, Dubbo SPI, Spring) | a `file_ref` with a call edge to the class | `file_ref` |
| `"com.example.Type"`, the whole literal | a `names` edge to the class | `symbol` |
| a read of a field: `size`, `this.size`, `box.size`, `Limits.MAX` | a `names` edge to the field | `symbol` |
| a type in a cast, `instanceof`, a pattern, `throws`, `catch`, `new T[n]` or explicit type arguments | a `names` edge to the type | `symbol` |
| a SQL statement in a string, a constant or a native `@Query` | each table it names, with `depends_on` from the method, which lists it in `reads_tables` or `writes_tables` | `storage` |
| `restTemplate.exchange(url, GET, …)` | a client route | `route` |
| `@FeignClient` + `@GetMapping` | a client route with a `target_hint` | `route` |
| `@GET("…")` on a Retrofit interface | a client route | `route` |

`override` is recorded **only** from `@Override`, including the qualified
`@java.lang.Override`. The annotation is a compiler-checked claim — javac rejects it on a
method that overrides nothing — so the prop is never a guess. It is also partial: the
annotation is optional in Java, so an override written without it stays invisible, and
enola does not infer one from a matching supertype method, because that would decide
dead-code output on a bare name match.

## Symbols

```
symbol …compute.Calculator       props: symbol_kind=class, abstract=true, fqn=com.example.compute.Calculator
symbol …compute.Calculator.fib   props: symbol_kind=method, receiver=Calculator,
                                        cyclomatic=2, recursive_self=true
symbol …repo.WidgetRepository    props: symbol_kind=interface, framework=spring, component=repository
symbol …repo.WidgetRepository.findByOwner
                                 props: performs_io=true, io_direct=true, receiver=WidgetRepository
```

`fqn` is kept alongside the module-scoped name because Java identity is the fully
qualified name — that is what an annotation, a config file or another repository refers
to. `performs_io` is what makes an N+1 finding actionable: a call in a loop matters much
more when the callee touches the database.

## Dependency injection, which is where callers disappear

A Dagger or Hilt graph wires implementations to interfaces with no direct call anywhere:

```
symbol …di.AppComponent   props: di_component=true, symbol_kind=interface
symbol …di.NetworkModule  props: di_module=true,    symbol_kind=class
```

Marking these means a provider method is understood as a wiring point rather than an
unreferenced function. Lombok-generated members are recognised for the same reason —
otherwise every `@Builder` and `@RequiredArgsConstructor` class looks like it has no
constructor.

## Calls on a typed receiver

A call is an edge to the method where the receiver's type is written down: a field, a
parameter, a local, a for-each or try-with-resources variable, a type name
(`Svc.parse(x)`), and the declared return type of a call before it
(`factory.make().run()`). So are a construction (`new Svc().run()`), a cast
(`((Svc) x).run()`), a field of another type (`Holder.SVC.run()`, `h.inner.run()`) and
an enum constant (`Registry.INSTANCE.run()`), step by step along a chain and through
the supertypes that declare the field or method. A field of a library's type is not
read, and a call on it is no edge.

A `var` has the type of what it is set from: any of the above, a conditional whose
branches have one type (or are `null`), and, in a for-each, the element of an array or of
a `List<Svc>`, `Set<Svc>` or other JDK collection of one type argument. What a JDK map
gives has the type of its values: `m.get(id)` and `m.computeIfAbsent(…)`, an element of
`m.values()`, and `e.getValue()` on an entry of `m.entrySet()` or a written
`Map.Entry<K, Svc>`. A variable is known in the block that declares it, where it hides a
field of its name. A lambda parameter without a type is not resolved from the method it is
passed to; it is read as the variable the method last declared by that name, else as the
field.

A type's simple name is looked up as javac does: among the member types of each enclosing
type, inherited ones included, then the imports, the file's package and the packages
imported on demand. `new Parser()` inside `Outer` is `Outer.Parser` when `Outer` declares
one, and a class `Parser` of the package only when it does not.

A call in a field initializer, an initializer block or an enum constant's body belongs to
the type that declares it. It is an edge to a method of the repository, and never makes
the type itself an I/O caller.

## Field reads

A method that reads a field names it, and so does an annotation argument. A read in a
field initializer or an initializer block belongs to the type. A bare name is looked up as
javac does: a variable in scope hides a field, then come the fields of each enclosing type,
innermost first and inherited ones included, then the static imports. The target of a plain
assignment is no read; `count++` and `count += n` are. Enum constants and the constants an
interface declares are no symbols of their own, so reading one names only the type.

The edge is a reference and not a call: coupling metrics leave it out, and a read of a field
`size` is no use of a method `size()`.

## Tables named by SQL

```java
private static final String INSERT = "INSERT INTO audit_log (id) VALUES (?)";
void audit(long id) { jdbc.update(INSERT, id); }                       // writes_tables=[audit_log]
@Query(value = "SELECT * FROM shipments", nativeQuery = true) …        // reads_tables=[shipments]
@Query("SELECT s FROM Shipment s") …                                   // JPQL: no table
```

The rules are Python's: the string is a statement from its first word on, one `storage` fact
per table and operation in the file, `CREATE` and `ALTER` are neither a read nor a write. A
query is read across `+`, text blocks and the constants of its file, and a method uses the
tables of every constant it names, in whichever file that is declared.

JPQL names entities. An `@Query` of Spring Data JPA is read when it says `nativeQuery =
true`, and one of Spring Data JDBC, R2DBC or Room always. In a file that imports JPA or
Hibernate, what `createQuery` is given is left out, and so is a table written like a class
(`Shipment`) unless the query is a native one.

Not read, rather than guessed: a table name that is a parameter, a local variable or an
argument of `String.format`, and one put together from a constant of another file. A name
that a `WITH` clause in another file of the directory gives a query is no table, unless
something writes it, creates it or reads it elsewhere.

## Kafka topics

```java
@KafkaListener(topics = {"orders", Topics.REFUNDS})          // onOrder subscribes to both
void onOrder(String order) { … }

template.send("orders", key, order);                         // publishes
producer.send(new ProducerRecord<>(Topics.REFUNDS, order));  // publishes, at the record
consumer.subscribe(List.of("orders"));                       // subscribes
```

Each call site is a `storage` fact of `storage_kind` `topic` (`source` `java-kafka-call`),
and the method around it `publishes` or `subscribes` to the topic. That is what takes
`find_path` and a forward `traverse` from the sender to the receiver, also when the two are
in different languages.

Read in a file that imports Spring for Apache Kafka or Kafka's own client:

- `@KafkaListener`, by `topics` or by the `topic` of a `@TopicPartition`, also inside
  `@KafkaListeners`. On a class, the topics are its `@KafkaHandler` methods'.
- `send(topic, …)` on a field, parameter or local declared as a `KafkaTemplate` or one of
  its kinds, and `new ProducerRecord<>(topic, …)`.
- `subscribe(…)` on a `Consumer` or `KafkaConsumer`.
- Kafka Streams: `stream`, `table` and `globalTable` of a `StreamsBuilder` subscribe, `to`
  and `through` on the stream they give publish. The line is that of the method in the chain.

The name is a literal, a constant (of another file too), a local given one value, or a list
of those. An environment variable's or system property's default counts and is marked
`topic_from` `env_default`.

A Spring placeholder, in the annotation or in the `@Value` of a field or parameter that is
sent to, is looked up in the `application` and `bootstrap` files of the module's
`src/main/resources` and marked `topic_from` `property`. One they do not set has the
placeholder's own default, marked `property_default`. One that files or profiles give
different values names nothing.

A topic that is passed in, a field that is assigned again and a constant the repository does
not declare name nothing either, so they are no fact. Test sources are not read.

## Method references, a call written as a value

`.msgPackProcessor(this::processMsgs)`, `devices.forEach(store::save)` and
`map(Device::new)` hand a method on instead of calling it. A stream runs it there and
then; a builder keeps it for later. Either way the declaration the reference is written
in uses the method, so the reference is a `calls` edge, resolved as the invocation on the
same receiver would be: `this::m` and `super::m` through the class hierarchy, `field::m`
and `local::m` through the declared type, `Type::m` on the type. `Type::new` is an
`instantiates` edge; `Type[]::new` makes an array and is none. A reference to a library's
member is not read for I/O: `log::info` passed on is not a call where it is written.

What the reference later runs through, a field of a functional interface called by a
consumer loop, is not followed: the walk from the loop stops at the interface method.

## Registration files, a caller that is not code

| File | Lists |
|---|---|
| `META-INF/services/<interface>` | a class per line (the JDK `ServiceLoader`) |
| `META-INF/dubbo[/internal]/<interface>` | `key=class` per line (Dubbo SPI) |
| `META-INF/spring.factories`, `META-INF/spring/aot.factories` | `key=class,class`, continued with a backslash (Spring) |
| `META-INF/spring/<annotation>.imports` | a class per line (Spring Boot auto-configuration) |

```
# src/main/resources/META-INF/dubbo/internal/com.example.spi.Strategy
random=com.example.spi.RandomStrategy
```

```
file_ref  src/main/resources/META-INF/dubbo/internal/com.example.spi.Strategy
          --calls--> src/main/java/com/example/spi.RandomStrategy
```

`RandomStrategy` is loaded by name through the `ExtensionLoader` and has no Java caller
at all. Reading the resource file gives it one. This is the same class of problem as
[WordPress hooks](php.md#routes--wordpress-hooks) and
[C macro callbacks](cpp.md#the-three-ways-a-c-callback-gets-its-only-caller): the
framework is the caller, and the framework's registry is a file.

Java and Kotlin classes bind, nested ones (`Outer$Inner`) included. The key of a Spring
entry and the interface a service file is named after are the extension point, not a
class the file registers. A Spring file in a test source set wires the tests' own context
and is not read.

## Classes named in a string

```java
static final String PROCESSOR = "com.example.aot.Processor";   // names com.example.aot.Processor
Class.forName("com.example.Outer$Inner")                        // names com.example.Outer.Inner
```

A literal that is exactly the qualified name of a class the repository declares in the
same language is a use of it. Left out: test code, a class naming itself, an annotation's
argument (`@ConditionalOnClass(name = …)` is a condition, not a use), a part of a longer
string, and a logger's name.

## Outbound HTTP

```java
restTemplate.exchange("/api/inventory/items/{id}", HttpMethod.GET, …);   // line 15
restTemplate.postForObject("/api/inventory/items", …);                   // line 19
```

```
route  /api/inventory/items/{id}   InventoryClient.java:15
       props: role=client, framework=resttemplate, api=InventoryClient, method=GET
route  /api/inventory/items        InventoryClient.java:19
       props: role=client, framework=resttemplate, api=InventoryClient, method=POST
```

Declarative Feign clients carry a service name, which becomes a matching hint:

```java
@FeignClient(name = "shipping")
interface ShippingClient {
    @GetMapping("/api/shipping/{id}") Shipment get(@PathVariable String id);
}
```

```
route  /api/shipping/{id}   ShippingClient.java:12
       props: role=client, framework=feign, source=feign, target_hint=shipping
```

`target_hint` is the service the annotation names. When that repository is loaded, the
hint disambiguates between two services that happen to serve the same path.

A Retrofit interface is read by the rules the [Kotlin](kotlin.md#retrofit--the-client-half-of-a-mobile-to-backend-edge)
extractor uses, in a file that imports Retrofit's annotations: the positional and the
`value =` argument, a `String` constant or a `+` of constants and literals
(`@POST(PREFIX + "/items")`), a full URL tagged `external` with its host. A constant
declared in another file is kept as the template `${Other.PATH}`, as Kotlin keeps one.
The interface method is the route's caller. Its relative paths are joined to the base
URL of the builder that creates the interface, in either language:

```java
public static Api create() {
    return new Retrofit.Builder()
        .baseUrl(BASE_URL)                 // static final String BASE_URL = "https://host/api/v1/";
        .build()
        .create(Api.class);
}
```

```
route  /api/v1/products   Api.java:11
       props: role=client, framework=retrofit, source=retrofit, method=GET, language=java,
              caller=src/main/java/x.Api.products, external=true, host=host
```

The base URL's host tags the interface's routes `external`, under the rules
[Kotlin](kotlin.md#retrofit--the-client-half-of-a-mobile-to-backend-edge) describes.

## Spring server routes

`@RestController` and `@RequestMapping` / `@GetMapping` produce server routes with the
class-level prefix composed onto each method, the same shape as
[NestJS](typescript.md#routes--nestjs-controller-prefixes).

## Methods Spring calls

Nothing in the code calls a listener or a scheduled method; Spring does, on the beans
it scans. Such a method is marked `framework_registered`, which keeps it out of the
dead-code report and makes it an entry of the [flows](../schema/flows.md#mechanisms):

| On the method | Called when |
|---|---|
| `@EventListener`, `@TransactionalEventListener` | an event is published |
| `@Scheduled` | the schedule fires |
| `@KafkaListener`, `@RabbitListener`, `@JmsListener`, `@SqsListener` | a message arrives |
| `@KafkaHandler`, `@RabbitHandler`, under a class-level `@KafkaListener` or `@RabbitListener` | a message of its payload type arrives |

The class must be one Spring scans: a class with a stereotype (`@Component`,
`@Service`, `@Configuration`, `@SpringBootApplication`, `@SpringBootConfiguration`
and the rest), or a supertype of one at any depth, since a bean has the listeners it
inherits. The same annotation on a class nothing scans marks nothing.

An annotation type that carries one of these stands for it, as Spring reads it:

```java
@EventListener(ApplicationReadyEvent.class)
public @interface AfterStartUp { int order(); }

@Service
public class Consumer {
    @AfterStartUp(order = 1)
    public void start() { … }      // framework_registered, as with @EventListener
}
```

So does an annotation type annotated with such a type. The annotation is resolved
through the imports to the type the repository declares, so a same-named annotation of
another package marks nothing.

An `@ExceptionHandler` on a controller or an advice, and an advice or pointcut on an
`@Aspect`, are `framework_registered` too, and also `framework_callback`: they run
inside a request or a call another entry began, so the flows read them as a step of
that flow rather than a way in.

## What is deliberately not extracted

- **Runtime proxies and AOP.** A call intercepted by a Spring proxy resolves to the
  declared method.
- **Reflection.** `Class.forName(name)` resolves to nothing. A registration file is read
  because it is a declared registry, and a literal because it spells the whole name.
- **Non-literal paths.** A `@RequestMapping` built from a constant expression is not
  evaluated.
- **Interface dispatch** resolves to the interface method, not to every implementation.
- **Imports of generated code** (`R`, `BuildConfig`) stay external dependencies rather than
  resolving to the package around them.

---

Measured on real Java repositories: [BENCHMARKS.md](../BENCHMARKS.md).

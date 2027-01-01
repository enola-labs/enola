package javaextractor

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// topicSites are the topics of the facts as "<operation> <topic> <symbol>".
func topicSites(ff []facts.Fact) []string {
	var out []string
	for _, f := range ff {
		if f.Kind == facts.KindStorage && f.PropString("storage_kind") == facts.StorageKindTopic {
			out = append(out, fmt.Sprint(f.PropString(facts.PropMessagingOperation), " ", f.Name, " ", f.PropString("code_symbol")))
		}
	}
	slices.Sort(out)
	return out
}

func TestJavaKafkaTopics(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"src/main/java/app/Topics.java": `package app;
public final class Topics {
  public static final String REFUNDS = "refunds";
  public static final String PREFIX = "acme.";
  public static final String AUDIT = PREFIX + "audit";
  public static final String ENV = System.getenv().getOrDefault("TOPIC", "from-env");
  public static final String BAD = "not a topic";
}
`,
		"src/main/java/app/Listeners.java": `package app;
import org.springframework.kafka.annotation.KafkaHandler;
import org.springframework.kafka.annotation.KafkaListener;
import org.springframework.kafka.annotation.KafkaListeners;
import org.springframework.kafka.annotation.TopicPartition;
import static app.Topics.AUDIT;
public class Listeners {
  private static final String LOCAL = "local";
  @KafkaListener(id = "x", topics = "orders", groupId = "g")
  void one(String m) {}
  @KafkaListener(topics = {"a", Topics.REFUNDS, AUDIT, LOCAL})
  void many(String m) {}
  @KafkaListener(topicPartitions = @TopicPartition(topic = "parts", partitions = {"0", "1"}))
  void partitions(String m) {}
  @KafkaListeners({@KafkaListener(topics = "l1"), @KafkaListener(topics = "l2")})
  void repeated(String m) {}
  @KafkaListener(topics = "${orders.topic}")
  void configured(String m) {}
  @KafkaListener(topics = Missing.TOPIC)
  void missing(String m) {}
  @KafkaListener(topics = Topics.BAD)
  void bad(String m) {}
  @KafkaListener(topics = "typed")
  static class Typed {
    @KafkaHandler void text(String m) {}
    @KafkaHandler void number(Integer m) {}
    void other() {}
  }
}
`,
		"src/main/java/app/Senders.java": `package app;
import java.util.List;
import org.apache.kafka.clients.consumer.*;
import org.apache.kafka.clients.producer.ProducerRecord;
import org.springframework.kafka.core.KafkaTemplate;
public class Senders {
  private final KafkaTemplate<String, String> template;
  private Mailer mailer;
  private String topic = "field";
  Senders(KafkaTemplate<String, String> t) { this.template = t; topic = "other"; }
  void literal() { template.send("orders", "k", "v"); }
  void constant() { this.template.send(Topics.REFUNDS, "v"); }
  void environment() { template.send(Topics.ENV, "v"); template.send(System.getProperty("t", "from-property"), "v"); template.send(System.getenv("T"), "v"); }
  void inLambda() { run(() -> template.send("deferred", "v")); }
  void record() { template.send(new ProducerRecord<>("records", "v")); }
  private static final List<String> SEVERAL = List.of("n1", Topics.REFUNDS);
  void locals(Consumer<String, String> consumer) {
    String name = "in-method";
    List<String> names = List.of("n2", name);
    template.send(new ProducerRecord<>(name, "v"));
    run(() -> template.send(name, "v"));
    consumer.subscribe(names);
    consumer.subscribe(SEVERAL);
    String changing = "a1";
    changing = "a2";
    template.send(changing, "v");
    String read = System.getenv().getOrDefault("X", "from-local");
    template.send(read, "v");
    names().forEach(orders -> template.send(orders, "v"));
  }
  void loop() { for (String name : names()) { template.send(name, "v"); } }
  void passed(String topic) { template.send(topic, "v"); }
  void changing() { template.send(topic, "v"); }
  void message(Object m) { template.send(m); }
  void mail() { mailer.send("mail", "v"); }
  void poll(Consumer<String, String> consumer) { consumer.subscribe(List.of("c1", "c2")); }
  void own() { var c = new KafkaConsumer<String, String>(p); c.subscribe(java.util.Arrays.asList("c3")); }
}
`,
		"src/main/java/app/Other.java": `package app;
class Other {
  @KafkaListener(topics = "ours") void ours() {}
  void send(KafkaTemplate t) { t.send("ours", "v"); }
}
`,
		"src/test/java/app/SendersTest.java": `package app;
import org.springframework.kafka.core.KafkaTemplate;
class SendersTest { void t(KafkaTemplate<String, String> t) { t.send("from-test", "v"); } }
`,
	})
	const at = "src/main/java/app."
	want := []string{
		"publish deferred " + at + "Senders.inLambda",
		"publish from-env " + at + "Senders.environment",
		"publish from-property " + at + "Senders.environment",
		"publish from-local " + at + "Senders.locals",
		"publish in-method " + at + "Senders.locals",
		"publish in-method " + at + "Senders.locals",
		"publish orders " + at + "Senders.literal",
		"publish records " + at + "Senders.record",
		"publish refunds " + at + "Senders.constant",
		"subscribe a " + at + "Listeners.many",
		"subscribe acme.audit " + at + "Listeners.many",
		"subscribe c1 " + at + "Senders.poll",
		"subscribe c2 " + at + "Senders.poll",
		"subscribe c3 " + at + "Senders.own",
		"subscribe l1 " + at + "Listeners.repeated",
		"subscribe l2 " + at + "Listeners.repeated",
		"subscribe local " + at + "Listeners.many",
		"subscribe in-method " + at + "Senders.locals",
		"subscribe n1 " + at + "Senders.locals",
		"subscribe n2 " + at + "Senders.locals",
		"subscribe orders " + at + "Listeners.one",
		"subscribe parts " + at + "Listeners.partitions",
		"subscribe refunds " + at + "Listeners.many",
		"subscribe refunds " + at + "Senders.locals",
		"subscribe typed " + at + "Listeners.Typed.number",
		"subscribe typed " + at + "Listeners.Typed.text",
	}
	slices.Sort(want)
	if got := topicSites(ff); !slices.Equal(got, want) {
		t.Errorf("topics:\n got %q\nwant %q", got, want)
	}
	for _, f := range ff {
		if f.PropAny("topic_refs") != nil || f.PropAny("topic_constants") != nil {
			t.Errorf("%s keeps a working prop", f.Name)
		}
		if env := f.PropString("topic_from") == "env_default"; env != strings.HasPrefix(f.Name, "from-") {
			t.Errorf("%s: topic_from = %q", f.Name, f.PropString("topic_from"))
		}
	}
}

func TestJavaKafkaStreamsTopics(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"src/main/java/app/Topology.java": `package app;
import org.apache.kafka.streams.StreamsBuilder;
import org.apache.kafka.streams.kstream.KStream;
public class Topology {
  private static final String AUDIT = "audit";
  private Mapper mapper;
  KStream<Long, Order> join(StreamsBuilder builder) {
    KStream<Long, Order> stream = builder
        .stream("payments", Consumed.with(k, v));
    stream.join(
            builder.stream("stock"),
            this::confirm)
        .peek((k, o) -> log(o))
        .to(AUDIT);
    return stream;
  }
  void table(StreamsBuilder builder) {
    var counts = builder.table("orders").toStream();
    counts.mapValues(v -> v).through("middle").to("counted", Produced.with(k, v));
    counts.to((k, v, c) -> pick(k));
    builder.globalTable("rates");
  }
  void several() { new StreamsBuilder().stream(List.of("s1", "s2")).split()[0].to("s3"); }
  void other(Other maker) { mapper.to("nothing"); maker.stream("nothing"); java.util.List.of("x").stream().to("nothing"); }
}
`,
		"src/main/java/app/Files.java": `package app;
import org.apache.kafka.streams.kstream.KTable;
class Files { void copy(StreamsBuilder builder) { builder.stream("ours"); } }
`,
	})
	const at = "src/main/java/app.Topology."
	want := []string{
		"publish audit " + at + "join", "publish counted " + at + "table", "publish middle " + at + "table",
		"publish s3 " + at + "several",
		"subscribe orders " + at + "table", "subscribe payments " + at + "join", "subscribe rates " + at + "table",
		"subscribe s1 " + at + "several", "subscribe s2 " + at + "several", "subscribe stock " + at + "join",
	}
	if got := topicSites(ff); !slices.Equal(got, want) {
		t.Errorf("topics:\n got %q\nwant %q", got, want)
	}
	for _, f := range ff {
		if f.Kind == facts.KindStorage && f.Name == "audit" && f.Line != 14 {
			t.Errorf("audit is on line %d, want the line of its to", f.Line)
		}
	}
}

func TestJavaSpringPropertyTopics(t *testing.T) {
	ff := extractAll(t, map[string]string{
		"svc/src/main/resources/application.yaml": "topic:\n  in: orders\n  out: audit\n  bean: beans\n  ctor: made\n  setter: set\n",
		"svc/src/main/java/app/Names.java": `package app;
class Names { static final String TOPIC_OUT = "${topic.out}"; }
`,
		"svc/src/main/java/app/A.java": `package app;
import org.springframework.beans.factory.annotation.Value;
import org.springframework.kafka.annotation.KafkaListener;
import org.springframework.kafka.core.KafkaTemplate;
class A {
  private static final String IN = "${topic.in}";
  @Value("${topic.out}") private String out;
  @Value(value = "${topic.missing:fallback}") private String fallback;
  @Value("${topic.missing}") private String missing;
  @Value("${topic.out}") private String changed;
  private final String ctor;
  private final KafkaTemplate<String, String> template;
  A(KafkaTemplate<String, String> template, @Value("${topic.ctor}") String name) { this.template = template; this.ctor = name; }
  @KafkaListener(topics = {"${topic.in}", "plain"}) void literal(String m) {}
  @KafkaListener(topics = IN) void constant(String m) {}
  @KafkaListener(topics = Names.TOPIC_OUT) void foreign(String m) {}
  @KafkaListener(topics = "#{'${topic.in}'.split(',')}") void expression(String m) {}
  void field() { template.send(out, "v"); template.send(this.fallback, "v"); template.send(missing, "v"); }
  void made() { template.send(ctor, "v"); }
  void bean(@Value("${topic.bean}") String topic) { template.send(topic, "v"); }
  void passed(String out) { template.send(out, "v"); template.send("${topic.in}", "v"); }
  void change() { changed = "x"; template.send(changed, "v"); }
}
`,
		"svc/src/main/java/app/L.java": `package app;
import lombok.Value;
import org.springframework.kafka.core.KafkaTemplate;
class L { @Value("${topic.out}") String t; void send(KafkaTemplate<String, String> k) { k.send(t, "v"); } }
`,
	})
	const at = "svc/src/main/java/app.A."
	want := []string{
		"publish audit " + at + "field", "publish beans " + at + "bean", "publish fallback " + at + "field",
		"publish made " + at + "made",
		"subscribe audit " + at + "foreign", "subscribe orders " + at + "constant", "subscribe orders " + at + "literal",
		"subscribe plain " + at + "literal",
	}
	if got := topicSites(ff); !slices.Equal(got, want) {
		t.Errorf("topics:\n got %q\nwant %q", got, want)
	}
	from := map[string]string{"orders": "property", "audit": "property", "fallback": "property_default", "plain": ""}
	for _, f := range ff {
		if f.PropAny("topic_placeholder") != nil {
			t.Errorf("%s keeps a working prop", f.Name)
		}
		if want, ok := from[f.Name]; ok && f.Kind == facts.KindStorage && f.PropString("topic_from") != want {
			t.Errorf("%s: topic_from = %q, want %q", f.Name, f.PropString("topic_from"), want)
		}
	}
	if !New().AffectsKey("svc/src/main/resources/application.yaml") {
		t.Error("a changed application.yaml leaves the cached topics in place")
	}
}

func TestJavaKafkaTopicAssignedInAnotherFile(t *testing.T) {
	files := map[string]string{
		"src/main/java/app/Topics.java": `package app;
public class Topics {
  public static String ORDERS = "orders";
  public static String REFUNDS = "refunds";
}
`,
		"src/main/java/app/Setup.java": `package app;
class Setup {
  void init(String name) { Topics.ORDERS = name; }
}
`,
		"src/main/java/app/Sender.java": `package app;
import org.springframework.kafka.core.KafkaTemplate;
class Sender {
  private KafkaTemplate<String, String> template;
  void orders() { template.send(Topics.ORDERS, "x"); }
  void refunds() { template.send(Topics.REFUNDS, "x"); }
}
`,
	}
	want := []string{"publish refunds src/main/java/app.Sender.refunds"}
	if got := topicSites(extractAll(t, files)); !slices.Equal(got, want) {
		t.Errorf("topics = %q, want %q", got, want)
	}
}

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

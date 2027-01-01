package kotlinextractor

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

func TestKotlinKafkaTopics(t *testing.T) {
	ff := extractKotlinRepo(t, map[string]string{
		"src/main/kotlin/app/Topics.kt": `package app

const val AUDIT_TOPIC = "audit"

object Topics {
    const val REFUNDS = "refunds"
    private const val PREFIX = "acme."
    const val SHIPPED = PREFIX + "shipped"
    const val TEMPLATED = "${PREFIX}templated"
    val ENV: String = System.getenv("TOPIC") ?: "from-env"
    var changing = "changing"
}
`,
		"src/main/kotlin/app/Listeners.kt": `package app

import org.springframework.kafka.annotation.KafkaHandler
import org.springframework.kafka.annotation.KafkaListener
import org.springframework.kafka.annotation.TopicPartition

class Listeners {
    companion object {
        const val LOCAL = "local"
    }

    @KafkaListener(topics = ["orders", Topics.REFUNDS, LOCAL, AUDIT_TOPIC], groupId = "g")
    fun many(m: String) {
    }

    @KafkaListener(topicPartitions = [TopicPartition(topic = "parts", partitions = ["0"])])
    fun partitions(m: String) {
    }

    @KafkaListener(topics = ["\${orders.topic}", "#{'$'}{x}", Missing.TOPIC, Topics.changing])
    fun configured(m: String) {
    }
}

@KafkaListener(topics = ["typed"])
class Typed {
    @KafkaHandler
    fun text(m: String) {
    }

    fun other() {
    }
}
`,
		"src/main/kotlin/app/Senders.kt": `package app

import org.apache.kafka.clients.consumer.Consumer
import org.apache.kafka.clients.consumer.KafkaConsumer
import org.apache.kafka.clients.producer.ProducerRecord
import org.springframework.kafka.core.KafkaTemplate

class Senders(private val template: KafkaTemplate<String, String>, private val mailer: Mailer) {
    private val topic = "field"

    fun literal() {
        template.send("orders", "k", "v").get()
    }

    fun constants() {
        this.template.send(Topics.SHIPPED, "v")
        template.send(Topics.TEMPLATED, "v")
        template.send(Topics.ENV, "v")
        template.send("$topic.v1", "v")
    }

    fun local() {
        val name = "in-function"
        template.send(name, "v")
    }

    fun record() {
        template.send(ProducerRecord<String, String>("records", "v"))
    }

    fun passed(topic: String) {
        template.send(topic, "v")
        template.send("$topic.v1", "v")
    }

    fun looped() {
        for (topic in names()) {
            template.send(topic, "v")
        }
        names().forEach { topic -> template.send(topic, "v") }
    }

    fun mail() {
        mailer.send("mail", "v")
    }

    fun poll(consumer: Consumer<String, String>) {
        consumer.subscribe(listOf("c1", "c2"))
    }

    private val several = listOf("n1", Topics.REFUNDS)

    fun named(consumer: Consumer<String, String>) {
        val names = listOf("n2")
        consumer.subscribe(names)
        consumer.subscribe(several)
    }

    fun built() {
        val consumer = KafkaConsumer<String, String>(props()).apply {
            subscribe(listOf("c3"))
        }
        consumer.subscribe(listOf("c4"))
        KafkaConsumer<String, String>(props()).use {
            it.subscribe(listOf("c5"))
        }
    }
}
`,
		"src/main/kotlin/app/Other.kt": `package app

class Other {
    @KafkaListener(topics = ["ours"])
    fun ours(t: KafkaTemplate) {
        t.send("ours", "v")
    }
}
`,
	})
	const at = "src/main/kotlin/app."
	want := []string{
		"publish acme.shipped " + at + "Senders.constants",
		"publish acme.templated " + at + "Senders.constants",
		"publish field.v1 " + at + "Senders.constants",
		"publish from-env " + at + "Senders.constants env_default",
		"publish in-function " + at + "Senders.local",
		"publish orders " + at + "Senders.literal",
		"publish records " + at + "Senders.record",
		"subscribe audit " + at + "Listeners.many",
		"subscribe c1 " + at + "Senders.poll",
		"subscribe c2 " + at + "Senders.poll",
		"subscribe c3 " + at + "Senders.built",
		"subscribe c4 " + at + "Senders.built",
		"subscribe c5 " + at + "Senders.built",
		"subscribe local " + at + "Listeners.many",
		"subscribe n1 " + at + "Senders.named",
		"subscribe n2 " + at + "Senders.named",
		"subscribe orders " + at + "Listeners.many",
		"subscribe parts " + at + "Listeners.partitions",
		"subscribe refunds " + at + "Listeners.many",
		"subscribe refunds " + at + "Senders.named",
		"subscribe typed " + at + "Typed.text",
	}
	var got []string
	for _, f := range ff {
		if f.Kind == facts.KindStorage && f.PropString("storage_kind") == facts.StorageKindTopic {
			got = append(got, strings.TrimSpace(fmt.Sprint(f.PropString(facts.PropMessagingOperation), " ", f.Name, " ",
				f.PropString("code_symbol"), " ", f.PropString("topic_from"))))
		}
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("topics:\n got %q\nwant %q", got, want)
	}
}

func TestKotlinKafkaStreamsTopics(t *testing.T) {
	ff := extractKotlinRepo(t, map[string]string{
		"src/main/kotlin/app/Topology.kt": `package app

import org.apache.kafka.streams.StreamsBuilder
import org.apache.kafka.streams.kstream.KStream

const val AUDIT = "audit"

class Topology(private val mapper: Mapper) {
    fun join(builder: StreamsBuilder): KStream<Long, Order> {
        val stream: KStream<Long, Order> = builder.stream("payments", Consumed.with(k, v))
        stream
            .join(builder.stream("stock"), ::confirm)
            .peek { _, o -> log(o) } // only for the log
            .to(AUDIT)
        return stream
    }

    fun table(builder: StreamsBuilder) {
        val counts = builder.table<String, Long>("orders").toStream()
        counts.mapValues { v -> v }.to("counted", Produced.with(k, v))
        builder.globalTable<String, Long>("rates")
        StreamsBuilder().stream<String, String>(listOf("s1", "s2")).to("s3")
    }

    fun other(maker: Other) {
        mapper.to("nothing")
        maker.stream("nothing")
        val pair = "a" to "nothing"
    }
}
`,
	})
	const at = "src/main/kotlin/app.Topology."
	want := []string{
		"publish audit " + at + "join", "publish counted " + at + "table", "publish s3 " + at + "table",
		"subscribe orders " + at + "table", "subscribe payments " + at + "join", "subscribe rates " + at + "table",
		"subscribe s1 " + at + "table", "subscribe s2 " + at + "table", "subscribe stock " + at + "join",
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

func TestKotlinSpringPropertyTopics(t *testing.T) {
	ff := extractKotlinRepo(t, map[string]string{
		"svc/src/main/resources/application.properties": "topic.in=orders\ntopic.out=audit\ntopic.bean=beans\n",
		"svc/src/main/kotlin/app/A.kt": `package app

import org.springframework.beans.factory.annotation.Value
import org.springframework.kafka.annotation.KafkaListener
import org.springframework.kafka.core.KafkaTemplate

const val IN_TOPIC = "\${topic.in}"

class A(
    private val template: KafkaTemplate<String, String>,
    @Value("\${topic.out}")
    private val out: String,
) {
    @Value("\${topic.missing:fallback}")
    lateinit var fallback: String

    @Value("\${topic.missing}")
    lateinit var missing: String

    @KafkaListener(topics = ["\${topic.in}", "plain"])
    fun literal(m: String) {}

    @KafkaListener(topics = [IN_TOPIC])
    fun constant(m: String) {}

    fun field() {
        template.send(out, "v")
        template.send(this.fallback, "v")
        template.send(missing, "v")
    }

    fun bean(@Value("\${topic.bean}") topic: String, other: String) {
        template.send(topic, "v")
        template.send(other, "v")
    }

    fun passed(out: String) {
        template.send(out, "v")
        template.send("\${topic.in}", "v")
        template.send("\$out", "v")
    }
}
`,
	})
	const at = "svc/src/main/kotlin/app.A."
	want := []string{
		"publish audit " + at + "field", "publish beans " + at + "bean", "publish fallback " + at + "field",
		"subscribe orders " + at + "constant", "subscribe orders " + at + "literal", "subscribe plain " + at + "literal",
	}
	if got := topicSites(ff); !slices.Equal(got, want) {
		t.Errorf("topics:\n got %q\nwant %q", got, want)
	}
	from := map[string]string{"orders": "property", "audit": "property", "fallback": "property_default", "plain": ""}
	for _, f := range ff {
		if want, ok := from[f.Name]; ok && f.Kind == facts.KindStorage && f.PropString("topic_from") != want {
			t.Errorf("%s: topic_from = %q, want %q", f.Name, f.PropString("topic_from"), want)
		}
	}
	if !New().AffectsKey("svc/src/main/resources/application.properties") {
		t.Error("a changed application.properties leaves the cached topics in place")
	}
}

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

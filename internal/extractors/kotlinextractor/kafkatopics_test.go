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

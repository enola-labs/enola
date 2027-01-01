package pythonextractor

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// topicSites are the topics as "<operation> <topic> <symbol> <where the name came from>".
func topicSites(ff []facts.Fact) []string {
	var out []string
	for _, f := range ff {
		if f.Kind == facts.KindStorage && f.PropString("storage_kind") == facts.StorageKindTopic {
			out = append(out, strings.TrimSpace(fmt.Sprint(f.PropString(facts.PropMessagingOperation), " ", f.Name, " ",
				f.PropString("code_symbol"), " ", f.PropString("topic_from"))))
		}
	}
	slices.Sort(out)
	return out
}

func TestPythonKafkaTopics(t *testing.T) {
	ff := extractRepo(t, map[string]string{
		"app/__init__.py": "",
		"app/topics.py": `import os
PREFIX = "acme."
REFUNDS = "refunds"
SHIPPED = PREFIX + "shipped"
ENV_TOPIC = os.getenv("TOPIC", "from-env")
NO_DEFAULT_TOPIC = os.getenv("TOPIC")
`,
		"app/config.py": `import os
class Settings:
    orders_topic: str = "settings-orders"
    audit_topic: str = os.environ.get("AUDIT", "from-environ")
settings = Settings()
`,
		"app/clients.py": `from kafka import KafkaProducer
producer = KafkaProducer(bootstrap_servers="x")
mailer = Mailer()
`,
		"app/send.py": `from typing import Optional
from aiokafka import AIOKafkaProducer
from confluent_kafka import Producer as CP
from app import topics
from app.config import settings
from app.topics import SHIPPED, ENV_TOPIC, NO_DEFAULT_TOPIC

LOCAL = "local"

class Sender:
    CLASS_TOPIC = "class-topic"
    def __init__(self, producer: Optional[AIOKafkaProducer], topic: str):
        self._bus = producer
        self._producer = producer
        self.topic = topic
        self.own = "own"
        self.twice = "one"
        self.queue = Queue()

    async def literal(self):
        await self._producer.send_and_wait("orders", b"v")

    async def constants(self):
        await self._producer.send(topics.REFUNDS, b"v")
        await self._producer.send(SHIPPED, b"v")
        await self._producer.send(topic=LOCAL, value=b"v")
        await self._producer.send(self.own, b"v")
        await self._producer.send(self.CLASS_TOPIC, b"v")
        await self._producer.send(settings.orders_topic, b"v")
        await self._producer.send(f"{LOCAL}.v1", b"v")

    async def environment(self):
        await self._producer.send(ENV_TOPIC, b"v")
        await self._producer.send(settings.audit_topic, b"v")

    async def unknown(self, name):
        await self._producer.send(self.topic, b"v")
        await self._producer.send(name, b"v")
        await self._producer.send(NO_DEFAULT_TOPIC, b"v")
        await self._producer.send(f"{name}.v1", b"v")
        self.queue.send("queue", b"v")
        self.twice = "two"
        await self._producer.send(self.twice, b"v")
        for LOCAL in name:
            await self._producer.send(LOCAL, b"v")

def confluent(conf):
    p = CP(conf)
    name = "in-function"
    p.produce(name, value="v")
    p.flush()
    changing = "a"
    changing = "b"
    p.produce(changing, value="v")
`,
		"app/receive.py": `from aiokafka import AIOKafkaConsumer
from kafka import KafkaConsumer
import confluent_kafka
from .topics import REFUNDS

TOPICS = ["l1", REFUNDS]
module_consumer = AIOKafkaConsumer("module-level", group_id="g")

def built():
    return KafkaConsumer("c1", REFUNDS, bootstrap_servers="c-not")

def splat():
    return AIOKafkaConsumer(*TOPICS, group_id="g")

def subscribed(conf):
    consumer = confluent_kafka.Consumer(conf)
    consumer.subscribe(["s1", REFUNDS])
    consumer.subscribe(topics=["s2"])
    consumer.subscribe(TOPICS)
`,
		"app/across.py": `def notify():
    from app.clients import producer, mailer
    producer.send("across", {})
    mailer.send("mail", {})
`,
		"app/other.py": `class Sender:
    def run(self, producer):
        producer.send("ours", {})
`,
		"tests/test_send.py": `from kafka import KafkaProducer
def test_send():
    producer = KafkaProducer()
    producer.send("from-test", b"v")
`,
	})
	want := []string{
		"publish acme.shipped app/send.Sender.constants",
		"publish across app/across.notify",
		"publish class-topic app/send.Sender.constants",
		"publish from-env app/send.Sender.environment env_default",
		"publish from-environ app/send.Sender.environment env_default",
		"publish in-function app/send.confluent",
		"publish local app/send.Sender.constants",
		"publish local.v1 app/send.Sender.constants",
		"publish orders app/send.Sender.literal",
		"publish own app/send.Sender.constants",
		"publish refunds app/send.Sender.constants",
		"publish settings-orders app/send.Sender.constants",
		"subscribe c1 app/receive.built",
		"subscribe l1 app/receive.splat",
		"subscribe l1 app/receive.subscribed",
		"subscribe module-level",
		"subscribe refunds app/receive.built",
		"subscribe refunds app/receive.splat",
		"subscribe refunds app/receive.subscribed",
		"subscribe refunds app/receive.subscribed",
		"subscribe s1 app/receive.subscribed",
		"subscribe s2 app/receive.subscribed",
	}
	if got := topicSites(ff); !slices.Equal(got, want) {
		t.Errorf("topics:\n got %q\nwant %q", got, want)
	}
}

func TestPythonKafkaTopicNameSetMoreThanOnce(t *testing.T) {
	const send = `from aiokafka import AIOKafkaProducer
from app import names

class Sender:
    def __init__(self, producer: AIOKafkaProducer):
        self.producer = producer
    async def go(self):
        await self.producer.send(names.T, b"")
`
	const sent, fromEnv = "publish orders app/send.Sender.go", "publish orders app/send.Sender.go env_default"
	cases := []struct{ name, names, other, send, want string }{
		{"once", "T = \"orders\"\n", "", send, sent},
		{"twice", "T = \"first\"\nT = \"orders\"\n", "", send, ""},
		{"global in a function", "T = \"orders\"\ndef set():\n    global T\n    T = \"other\"\n", "", send, ""},
		{"global that is only read", "T = \"orders\"\ndef get():\n    global T\n    return T\n", "", send, sent},
		{"a local of a function", "T = \"orders\"\ndef get():\n    T = \"other\"\n    return T\n", "", send, sent},
		{"in a branch", "T = \"orders\"\nif DEBUG:\n    T = \"other\"\n", "", send, ""},
		{"added to", "T = \"orders\"\nT += \".v1\"\n", "", send, ""},
		{"a loop", "T = \"orders\"\nfor T in (\"a\", \"b\"):\n    pass\n", "", send, ""},
		{"annotation first", "T: str\nT = \"orders\"\n", "", send, sent},
		{"a part set twice", "P = \"a\"\nP = \"b\"\nT = P + \".orders\"\n", "", send, ""},
		{"environment without a default", "import os\nT = os.getenv(\"T\")\nif not T:\n    T = \"orders\"\n", "", send, fromEnv},
		{"environment or an exception", "import os\ntry:\n    T = os.environ[\"T\"]\nexcept KeyError:\n    T = \"orders\"\n", "", send, fromEnv},
		{"assigned by another module", "T = \"orders\"\n", "from app import names\ndef set():\n    names.T = \"other\"\n", send, ""},
		{"compared by another module", "T = \"orders\"\n", "from app import names\ndef same(x):\n    return (\n        names.T == x\n    )\n", send, sent},
		{"class attribute", "class Topics:\n    T = \"orders\"\n", "", strings.ReplaceAll(send, "names.T", "names.Topics.T"), sent},
		{"class attribute twice", "class Topics:\n    T = \"orders\"\n    T = \"other\"\n", "", strings.ReplaceAll(send, "names.T", "names.Topics.T"), ""},
		{"class attribute assigned on the class", "class Topics:\n    T = \"orders\"\n\nTopics.T = \"other\"\n", "", strings.ReplaceAll(send, "names.T", "names.Topics.T"), ""},
		{"instance", "class Settings:\n    topic: str = \"orders\"\n\nsettings = Settings()\n", "", strings.ReplaceAll(send, "names.T", "names.settings.topic"), sent},
		{"instance set twice", "class Settings:\n    topic: str = \"orders\"\n\nsettings = Settings()\nsettings = load()\n", "", strings.ReplaceAll(send, "names.T", "names.settings.topic"), ""},
		{"twice in the sender's file", "", "", strings.Replace(strings.ReplaceAll(send, "names.T", "T"), "\nclass", "T = \"orders\"\nT = \"other\"\n\nclass", 1), ""},
		{"imported and assigned", "T = \"orders\"\n", "", strings.Replace(strings.ReplaceAll(send, "names.T", "T"), "import names\n", "import names\nfrom app.names import T\nT = \"other\"\n", 1), ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := topicSites(extractRepo(t, map[string]string{"app/__init__.py": "", "app/names.py": c.names, "app/other.py": c.other, "app/send.py": c.send}))
			var want []string
			if c.want != "" {
				want = []string{c.want}
			}
			if !slices.Equal(got, want) {
				t.Errorf("topics = %q, want %q", got, want)
			}
		})
	}
}

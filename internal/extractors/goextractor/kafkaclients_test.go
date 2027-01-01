package goextractor

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

// kafkaSites extracts files and lists each topic call as `operation topic function`, with
// ` env` for the default of an environment variable.
func kafkaSites(t *testing.T, files map[string]string) []string {
	t.Helper()
	repo := t.TempDir()
	files["go.mod"] = "module ex.com/shop\n\ngo 1.22\n"
	var names []string
	for name, src := range files {
		path := filepath.Join(repo, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	slices.Sort(names)
	ff, err := New().Extract(context.Background(), repo, names)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, f := range ff {
		if f.Kind == facts.KindStorage && f.PropString(facts.PropSource) == facts.MessagingSourceGoKafkaCall {
			site := f.PropString(facts.PropMessagingOperation) + " " + f.Name + " " + f.PropString("code_symbol")
			if f.PropString("topic_from") == "env_default" {
				site += " env"
			}
			out = append(out, site)
		}
	}
	slices.Sort(out)
	return out
}

func TestKafkaGoClientTopics(t *testing.T) {
	const head = "package shop\n\nimport (\n\t\"context\"\n\n\t\"github.com/segmentio/kafka-go\"\n)\n\n"
	cases := []struct {
		name  string
		files map[string]string
		want  []string
	}{
		{"reader in a local", map[string]string{"a.go": head + `func consume() {
	r := kafka.NewReader(kafka.ReaderConfig{GroupID: "g", Topic: "orders"})
	r.ReadMessage(context.Background())
}`}, []string{"subscribe orders ex.com/shop.consume"}},
		{"reader that is returned", map[string]string{"a.go": head + `func reader() *kafka.Reader {
	return kafka.NewReader(kafka.ReaderConfig{Topic: "orders"})
}`}, []string{"subscribe orders ex.com/shop.reader"}},
		{"group topics", map[string]string{"a.go": head + `func reader() *kafka.Reader {
	cfg := kafka.ReaderConfig{GroupID: "g", GroupTopics: []string{"orders", "refunds"}}
	return kafka.NewReader(cfg)
}
func group() { kafka.NewConsumerGroup(kafka.ConsumerGroupConfig{ID: "g", Topics: []string{"audit"}}) }`},
			[]string{"subscribe audit ex.com/shop.group", "subscribe orders ex.com/shop.reader", "subscribe refunds ex.com/shop.reader"}},
		{"held by a field, topic in another file", map[string]string{
			"topics.go": "package shop\n\nconst TopicOrders, TopicPaid, TopicFailed = \"orders\", \"paid\", \"failed\"\n",
			"a.go": head + `type Consumer struct { reader *kafka.Reader }
func NewConsumer() *Consumer { return &Consumer{reader: kafka.NewReader(kafka.ReaderConfig{Topic: TopicOrders})} }
func (c *Consumer) Run(ctx context.Context) { c.reader.FetchMessage(ctx) }
func (c *Consumer) Close() error { return c.reader.Close() }
type Producer struct { paid, failed *kafka.Writer }
func NewProducer() *Producer {
	failed := &kafka.Writer{Topic: TopicFailed}
	p := &Producer{paid: &kafka.Writer{Topic: TopicPaid}, failed: failed}
	return p
}
func (p *Producer) Paid(ctx context.Context) error { return p.paid.WriteMessages(ctx, kafka.Message{}) }
func (p *Producer) Failed(ctx context.Context) error { return p.publish(ctx, p.failed) }
func (p *Producer) publish(ctx context.Context, w *kafka.Writer) error { return w.WriteMessages(ctx, kafka.Message{}) }`},
			[]string{"publish failed ex.com/shop.Producer.Failed", "publish paid ex.com/shop.Producer.Paid", "subscribe orders ex.com/shop.Consumer.Run"}},
		{"a field given two topics counts where each is made", map[string]string{"a.go": head + `type P struct { w *kafka.Writer }
func A() *P { return &P{w: &kafka.Writer{Topic: "a"}} }
func B() *P { return &P{w: &kafka.Writer{Topic: "b"}} }
func (p *P) Send(ctx context.Context) { p.w.WriteMessages(ctx, kafka.Message{}) }`},
			[]string{"publish a ex.com/shop.A", "publish b ex.com/shop.B"}},
		{"the message names the topic", map[string]string{"a.go": head + `func send(ctx context.Context) {
	w := &kafka.Writer{}
	w.WriteMessages(ctx, kafka.Message{Topic: "orders"})
}`}, []string{"publish orders ex.com/shop.send"}},
		{"passed in, or of another package", map[string]string{"a.go": `package shop

import (
	"ex.com/shop/kafka"
	kgo "github.com/segmentio/kafka-go"
)

func a(topic string) { kgo.NewReader(kgo.ReaderConfig{Topic: topic}) }
func b() { use(kafka.ReaderConfig{Topic: "orders"}) }`}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := kafkaSites(t, c.files); !slices.Equal(got, c.want) {
				t.Errorf("sites = %q, want %q", got, c.want)
			}
		})
	}
}

func TestKafkaTopicHeldByAnotherPackage(t *testing.T) {
	const send = `package shop

import (
	"ex.com/shop/bus"
	"github.com/IBM/sarama"
)

func send(p sarama.SyncProducer) {
	msg := sarama.ProducerMessage{Topic: bus.Topic}
	trace(&msg)
	p.SendMessage(&msg)
}
`
	cases := []struct{ name, bus, want string }{
		{"constant", `const Topic = "orders"`, "orders"},
		{"function with an environment variable", "import \"os\"\n\nvar Topic = getTopic()\n\nfunc getTopic() string {\n\tif topic := os.Getenv(\"KAFKA_TOPIC\"); topic != \"\" {\n\t\treturn topic\n\t}\n\treturn \"orders\"\n}", "orders env"},
		{"helper with a fallback", "import \"os\"\n\nvar Topic = getEnv(\"KAFKA_TOPIC\", \"orders\")\n\nfunc getEnv(key, fallback string) string {\n\tif v, ok := os.LookupEnv(key); ok {\n\t\treturn v\n\t}\n\treturn fallback\n}", "orders env"},
		{"cmp.Or", "import (\n\t\"cmp\"\n\t\"os\"\n)\n\nvar Topic = cmp.Or(os.Getenv(\"KAFKA_TOPIC\"), \"orders\")", "orders env"},
		{"no fallback", "import \"os\"\n\nvar Topic = os.Getenv(\"KAFKA_TOPIC\")", ""},
		{"two answers", "import \"os\"\n\nvar Topic = getTopic()\n\nfunc getTopic() string {\n\tif os.Getenv(\"DEV\") != \"\" {\n\t\treturn \"dev\"\n\t}\n\treturn \"orders\"\n}", ""},
		{"set by a flag", "import \"flag\"\n\nvar Topic = \"orders\"\n\nfunc init() { flag.StringVar(&Topic, \"topic\", \"\", \"\") }", ""},
		{"written again", "var Topic = \"orders\"\n\nfunc Use(t string) { Topic = t }", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := kafkaSites(t, map[string]string{"a.go": send, "bus/bus.go": "package bus\n\n" + c.bus + "\n"})
			var want []string
			if c.want != "" {
				topic, env := c.want, ""
				if len(topic) > 6 {
					topic, env = topic[:6], " env"
				}
				want = []string{"publish " + topic + " ex.com/shop.send" + env}
			}
			if !slices.Equal(got, want) {
				t.Errorf("sites = %q, want %q", got, want)
			}
		})
	}
}

func TestKafkaLocalHidesAPackageTopic(t *testing.T) {
	got := kafkaSites(t, map[string]string{
		"topics.go": "package shop\n\nconst topic = \"orders\"\n",
		"a.go": `package shop

import "github.com/segmentio/kafka-go"

func param(c *Client, topic string) { c.Subscribe(topic) }
func local(c *Client) {
	topic := pick()
	c.Subscribe(topic)
}
func renamed(c *Client) {
	topic := "refunds"
	c.Subscribe(topic)
}
func own(c *Client) { c.Subscribe(topic) }

var _ kafka.Message
`})
	want := []string{"subscribe orders ex.com/shop.own", "subscribe refunds ex.com/shop.renamed"}
	if !slices.Equal(got, want) {
		t.Errorf("sites = %q, want %q", got, want)
	}
}

func TestKafkaTopicWrittenByAnotherPackage(t *testing.T) {
	got := kafkaSites(t, map[string]string{
		"bus/bus.go": "package bus\n\nvar Orders = \"orders\"\nvar Refunds = \"refunds\"\nvar Audit = \"audit\"\n",
		"cmd/main.go": `package main

import (
	"flag"

	"ex.com/shop/bus"
)

func main() {
	bus.Orders = "other"
	flag.StringVar(&bus.Audit, "audit", bus.Audit, "")
}
`,
		"a.go": `package shop

import (
	"ex.com/shop/bus"
	"github.com/IBM/sarama"
)

func orders(p sarama.SyncProducer)  { p.SendMessage(&sarama.ProducerMessage{Topic: bus.Orders}) }
func refunds(p sarama.SyncProducer) { p.SendMessage(&sarama.ProducerMessage{Topic: bus.Refunds}) }
func audit(p sarama.SyncProducer)   { p.SendMessage(&sarama.ProducerMessage{Topic: bus.Audit}) }
`,
	})
	if want := []string{"publish refunds ex.com/shop.refunds"}; !slices.Equal(got, want) {
		t.Errorf("sites = %q, want %q", got, want)
	}
}

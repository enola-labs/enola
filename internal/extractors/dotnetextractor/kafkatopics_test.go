package dotnetextractor

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/enola-labs/enola/internal/facts"
)

func TestCSharpKafkaTopics(t *testing.T) {
	files := map[string]string{
		"src/App/Topics.cs": `namespace Shop.Messaging;
public static class Topics
{
    public const string Refunds = "refunds";
    private const string Prefix = "acme.";
    public static readonly string Shipped = Prefix + "shipped";
    public static readonly string Env = Environment.GetEnvironmentVariable("TOPIC") ?? "from-env";
    public static string Audit { get; } = "audit";
    public static string Arrow => "arrow";
    public static string Changing { get; set; } = "changing";
    public static string Field = "field";
}
`,
		"src/App/Worker.cs": `using System;
using Confluent.Kafka;
using Shop.Messaging;
using T = Shop.Messaging.Topics;

namespace Shop.Workers
{
    public class Worker
    {
        private const string Local = "local";
        private static readonly string[] Several = { "n2" };
        private readonly IProducer<string, string> _producer;
        private readonly IObservable<string> _events;
        private readonly IOptions<KafkaOptions> _options;

        public async Task Literal(Message<string, string> m) => await _producer.ProduceAsync("orders", m);
        public void Constants(Message<string, string> m)
        {
            this._producer.Produce(Topics.Refunds, m);
            _producer.Produce(T.Shipped, m);
            _producer.Produce(topic: Topics.Env, message: m);
            _producer?.Produce($"{Local}.v1", m);
            _producer.Produce(new TopicPartition("parts", 0), m);
            _producer.Produce(Topics.Arrow, m, r => { });
        }
        public void Unknown(string topic, Message<string, string> m)
        {
            _producer.Produce(topic, m);
            _producer.Produce(Topics.Changing, m);
            _producer.Produce(Topics.Field, m);
            _producer.Produce(_options.Value.Topic, m);
            _producer.Produce($"{topic}.v1", m);
            _events.Subscribe("events");
            var changed = "a1";
            changed = "a2";
            _producer.Produce(changed, m);
        }
        public void Consume(ConsumerConfig config)
        {
            using var consumer = new ConsumerBuilder<string, string>(config).Build();
            var name = "in-method";
            consumer.Subscribe(name);
            consumer.Subscribe(new[] { "c1", Topics.Audit });
            consumer.Subscribe(new List<string> { "c2" });
            consumer.Subscribe(["c3"]);
            var names = new[] { "n1", name };
            consumer.Subscribe(names);
            consumer.Subscribe(Several);
        }
    }
}
`,
		"src/App/Bus.cs": `namespace Shop.Workers;
class Bus { void Run(IProducer p, object m) { p.Produce("ours", m); } }
`,
		"tests/App.Tests/WorkerTests.cs": `using Confluent.Kafka;
class WorkerTests { void Run(IProducer<string, string> p) { p.Produce("from-test", null); } }
`,
	}
	repo := t.TempDir()
	var paths []string
	for path, src := range files {
		full := filepath.Join(repo, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, path)
	}
	slices.Sort(paths)
	ff, err := New().Extract(context.Background(), repo, paths)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range ff {
		if f.Kind == facts.KindStorage && f.PropString("storage_kind") == facts.StorageKindTopic {
			got = append(got, strings.TrimSpace(fmt.Sprint(f.PropString(facts.PropMessagingOperation), " ", f.Name, " ",
				f.PropString("code_symbol"), " ", f.PropString("topic_from"))))
		}
	}
	slices.Sort(got)
	const at = "src/App.Worker."
	want := []string{
		"publish acme.shipped " + at + "Constants",
		"publish arrow " + at + "Constants",
		"publish from-env " + at + "Constants env_default",
		"publish local.v1 " + at + "Constants",
		"publish orders " + at + "Literal",
		"publish parts " + at + "Constants",
		"publish refunds " + at + "Constants",
		"subscribe audit " + at + "Consume",
		"subscribe c1 " + at + "Consume",
		"subscribe c2 " + at + "Consume",
		"subscribe c3 " + at + "Consume",
		"subscribe in-method " + at + "Consume",
		"subscribe in-method " + at + "Consume",
		"subscribe n1 " + at + "Consume",
		"subscribe n2 " + at + "Consume",
	}
	if !slices.Equal(got, want) {
		t.Errorf("topics:\n got %q\nwant %q", got, want)
	}
}

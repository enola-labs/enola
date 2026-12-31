using Confluent.Kafka;

namespace Shop.Audit;

public class Auditor
{
    private static readonly string Paid = Environment.GetEnvironmentVariable("PAID_TOPIC") ?? "billing.paid";
    private readonly IConsumer<string, string> _consumer;

    public Auditor(IConsumer<string, string> consumer) => _consumer = consumer;

    public void Run()
    {
        _consumer.Subscribe(new[] { "orders.placed", Paid });
        Record(_consumer.Consume());
    }

    private void Record(ConsumeResult<string, string> result) { }
}

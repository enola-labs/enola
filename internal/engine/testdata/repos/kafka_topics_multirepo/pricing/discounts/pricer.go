package discounts

import (
	"context"

	"github.com/segmentio/kafka-go"

	"shop/pricing/topics"
)

type Pricer struct {
	reader *kafka.Reader
	writer *kafka.Writer
}

func NewPricer() *Pricer {
	return &Pricer{
		reader: kafka.NewReader(kafka.ReaderConfig{Topic: topics.Placed}),
		writer: &kafka.Writer{Topic: topics.Priced},
	}
}

func (p *Pricer) Run(ctx context.Context) error {
	for {
		order, err := p.reader.ReadMessage(ctx)
		if err != nil {
			return err
		}
		if err := p.price(ctx, order); err != nil {
			return err
		}
	}
}

func (p *Pricer) price(ctx context.Context, order kafka.Message) error {
	return p.writer.WriteMessages(ctx, kafka.Message{Value: order.Value})
}

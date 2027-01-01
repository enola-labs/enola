package shop.orders;

import org.apache.kafka.streams.StreamsBuilder;
import org.springframework.beans.factory.annotation.Value;
import org.springframework.kafka.annotation.KafkaListener;

public class PricedOrders {
    @Value("${orders.topics.totals:orders.totals}")
    private String totals;

    public void topology(StreamsBuilder builder) {
        builder.stream("billing.paid")
                .filter((id, order) -> order != null)
                .to(totals);
    }

    @KafkaListener(topics = "${orders.topics.priced}")
    public void onPriced(String order) {
    }
}

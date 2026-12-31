package shop.orders;

import org.springframework.kafka.core.KafkaTemplate;

public class OrderService {
    private final KafkaTemplate<String, String> template;

    OrderService(KafkaTemplate<String, String> template) {
        this.template = template;
    }

    public void place(String id) {
        template.send(Topics.PLACED, id, "{}");
    }

    public void forward(String topic, String id) {
        template.send(topic, id, "{}");
    }
}

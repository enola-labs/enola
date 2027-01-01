package shop.shipping

import org.springframework.kafka.annotation.KafkaListener

class Shipper {
    @KafkaListener(topics = ["orders.placed", "\${shipping.extra}"], groupId = "shipping")
    fun onPlaced(order: String) {
        ship(order)
    }

    private fun ship(order: String) {
        println(order)
    }
}

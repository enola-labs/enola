from aiokafka import AIOKafkaConsumer, AIOKafkaProducer

from billing.topics import INVOICE_PAID, ORDER_PLACED


class Biller:
    def __init__(self, producer: AIOKafkaProducer):
        self._producer = producer

    async def paid(self, order: bytes) -> None:
        await self._producer.send_and_wait(INVOICE_PAID, order)


async def run(biller: Biller) -> None:
    consumer = AIOKafkaConsumer(ORDER_PLACED, group_id="billing")
    await consumer.start()
    async for message in consumer:
        await biller.paid(message.value)

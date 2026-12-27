class HandlerRefundDecide:
    def handle(self, row: dict, event: dict) -> dict:
        return {**row, "approved": event["approved"]}

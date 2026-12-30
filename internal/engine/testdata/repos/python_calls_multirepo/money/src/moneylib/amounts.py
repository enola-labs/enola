from enum import Enum


class Currency(Enum):
    EUR = "eur"


class Document:
    def archive(self):
        return self


class Receipt(Document):
    def __init__(self, lines):
        self.lines = lines

    def total(self):
        return round_up(sum(self.lines))


def round_up(value):
    return int(value + 0.99)


def unused(value):
    return value

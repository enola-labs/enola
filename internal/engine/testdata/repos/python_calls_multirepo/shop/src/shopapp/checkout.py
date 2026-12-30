import otherlib
from moneylib import round_up as nearest
from moneylib.amounts import Currency, Receipt, round_up
from moneylib.legacy import Receipt as OldReceipt


def pay(amount):
    return round_up(amount)


def tip(amount):
    return nearest(amount * 0.1)


def show(lines):
    receipt = Receipt(lines)
    receipt.archive()
    return receipt.total(), Currency.EUR


def show_old(lines):
    return OldReceipt(lines)


def elsewhere(amount):
    return otherlib.round_up(amount)


class ShopReceipt(Receipt):
    pass

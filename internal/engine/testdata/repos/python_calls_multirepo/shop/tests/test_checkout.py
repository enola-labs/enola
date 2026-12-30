from unittest.mock import patch

from moneylib.amounts import round_up
from shopapp.checkout import pay


def test_pay():
    assert pay(1.2) == round_up(1.2)


@patch("moneylib.amounts.Receipt.total")
def test_total(total):
    pass

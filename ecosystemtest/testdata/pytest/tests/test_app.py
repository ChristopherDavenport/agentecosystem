from app import add


def test_add():
    assert add(1, 2) == 3


def test_add_nothing():
    assert add(0, 0) == 0

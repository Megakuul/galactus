import os
import tempfile
import unittest

from larder import Larder


class TestLarder(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.TemporaryDirectory()
        self.larder = Larder(os.path.join(self.dir.name, "l.json"))

    def tearDown(self):
        self.dir.cleanup()

    def test_add_change_remove(self):
        self.larder.add("Rice", 2)
        self.larder.add("rice", 1)
        self.larder.change("Rice", -5)
        self.assertEqual(self.larder.load(), [{"name": "Rice", "count": 0}])
        self.larder.remove("Rice")
        self.assertEqual(self.larder.load(), [])

    def test_refuses(self):
        for name, count in (("", 1), ("x" * 61, 1), ("Rice", 1000)):
            with self.assertRaises(ValueError):
                self.larder.add(name, count)


if __name__ == "__main__":
    unittest.main()

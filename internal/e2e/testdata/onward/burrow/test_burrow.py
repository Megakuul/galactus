import unittest

import burrow


class BurrowTest(unittest.TestCase):
    def test_exit_can_be_reached(self):
        for seed in range(3):
            g = burrow.Game(seed)
            self.assertTrue(burrow.reachable(g.grid, g.me, g.exit))

    def test_walls_stop(self):
        g = burrow.Game(1)
        g.moles = []
        g.step("w")
        self.assertEqual(g.me, (1, 1))

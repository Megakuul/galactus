import subprocess
import sys
import unittest

from untab import untab


class UntabTest(unittest.TestCase):
    def test_lines(self):
        for line, width, want in [
            (b"\tx\n", 4, b"    x\n"),
            (b"  \tx\ty\n", 4, b"    x\ty\n"),
            (b"\t\n", 2, b"  \n"),
            (b"x\ty", 4, b"x\ty"),
            (b"", 4, b""),
            (b"\t\xff\n", 1, b" \xff\n"),
        ]:
            self.assertEqual(untab(line, width), want)

    def test_program(self):
        out = subprocess.run([sys.executable, "untab.py", "-n", "2"], input=b"\ta\n\t\tb", capture_output=True, check=True).stdout
        self.assertEqual(out, b"  a\n    b")

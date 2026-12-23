import tempfile
import unittest
from pathlib import Path

from examples.check import check


class ProbeTest(unittest.TestCase):
    def test_samples(self):
        with tempfile.TemporaryDirectory() as tmp:
            inventory, a, b = [Path(tmp) / f for f in ("inventory", "a", "b")]
            inventory.write_text('[{"UUID":"GPU-abc","SM":30,"Grain":8}]')
            first = "SMIDS=0,1,2,3,4,5,6,7\n"
            second = "SMIDS=8,9,10,11,12,13,14,15\n"
            left = "GPU=GPU-abc CLAIM=a SHARE=one EXPECTED=8\nREADY\nREADY\n" + first
            right = "GPU=GPU-abc CLAIM=b SHARE=two EXPECTED=8\nREADY\n"
            a.write_text(left + first)
            b.write_text(right + second)
            self.assertIn("disjoint", check(inventory, a, b))
            a.write_text(left + second)
            with self.assertRaisesRegex(SystemExit, "different SM IDs"):
                check(inventory, a, b)
            a.write_text(left + first)
            b.write_text(right + first)
            with self.assertRaisesRegex(SystemExit, "Overlapping"):
                check(inventory, a, b)
            b.write_text(right.replace("two", "one") + second)
            with self.assertRaisesRegex(SystemExit, "distinct"):
                check(inventory, a, b)

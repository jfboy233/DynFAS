import unittest

from tools.ledger import MEMBER_BASE, owners


class LedgerTest(unittest.TestCase):
    def test_members_and_sparse_ids(self):
        lines = [
            "1: POSIX ADVISORY READ 21 08:10:234 11 12",
            "2: POSIX ADVISORY READ 21 08:10:234 1 2",
            f"3: POSIX ADVISORY READ 21 08:10:234 {MEMBER_BASE} {MEMBER_BASE}",
            "4: POSIX ADVISORY READ 22 08:10:234 1 2",
            "5: POSIX ADVISORY READ 22 08:10:234 11 12",
            f"6: POSIX ADVISORY READ 23 08:10:234 {MEMBER_BASE} {MEMBER_BASE}",
            "7: POSIX ADVISORY WRITE 24 08:10:999 1 8",
        ]
        row = {"admitting": False, "smids": [0, 1, 10, 11]}
        self.assertEqual(owners(lines, (8, 16, 234), 8), {21: row, 22: row})

    def test_exclusive_and_admission(self):
        lines = ["1: POSIX ADVISORY WRITE 21 08:10:234 0 2",
                 "2: POSIX ADVISORY WRITE 22 08:10:234 4 5"]
        self.assertEqual(owners(lines, (8, 16, 234), 8), {
            21: {"admitting": True, "smids": [0, 1]},
            22: {"admitting": False, "smids": [3, 4]},
        })

    def test_bad_range(self):
        for end in ["EOF", "4294967296"]:
            with self.assertRaises(RuntimeError):
                owners([f"1: POSIX ADVISORY READ 21 08:10:234 1 {end}"], (8, 16, 234), 8)

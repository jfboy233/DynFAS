"""Compare workers inside a share and samples across distinct shares."""
import json
import re
import sys
from pathlib import Path


def read(path, workers):
    log = Path(path).read_text()
    header = re.search(r"^GPU=(GPU-[0-9a-f-]+) CLAIM=(\S+) SHARE=(\S+) EXPECTED=(\d+)$", log, re.M)
    samples = re.findall(r"^SMIDS=(\d+(?:,\d+)*)$", log, re.M)
    if not header or len(samples) != workers or len(re.findall("^READY$", log, re.M)) != workers:
        sys.exit(f"{path}: expected {workers} complete probes with CDI metadata")
    sets = [set(map(int, s.split(","))) for s in samples]
    if any(ids != sets[0] for ids in sets[1:]):
        sys.exit(f"{path}: workers sharing a claim observed different SM IDs")
    gpu, claim, share, expected = header.groups()
    if int(expected) != len(sets[0]):
        sys.exit(f"{path}: sample count differs from HAMI_GREEN_EXPECTED_SMS")
    return gpu, claim, share, sets[0]


def check(inventory, log_a, log_b):
    cards = {c["UUID"]: c for c in json.loads(Path(inventory).read_text())}
    gpu, claim_a, share_a, a = read(log_a, 2)
    other, claim_b, share_b, b = read(log_b, 1)
    if gpu != other or gpu not in cards:
        sys.exit("Both pods must use the same GPU from the inventory")
    if claim_a == claim_b or share_a == share_b:
        sys.exit("Expected distinct claims and share IDs")
    card = cards[gpu]
    grain = card["Grain"]
    for pct, ids in [(30, a), (50, b)]:
        expected = card["SM"] * pct // 100 // grain * grain
        if not expected or len(ids) != expected:
            sys.exit(f"{pct}%: expected {expected} SMs, observed {len(ids)}")
    if a & b:
        sys.exit(f"Overlapping SM IDs: {sorted(a & b)}")
    return f"{gpu}: workers agree on {len(a)} SMs, disjoint from {len(b)} SMs"


if __name__ == "__main__":
    if len(sys.argv) != 4:
        sys.exit("check.py inventory.json a.log b.log")
    print(check(*sys.argv[1:]))

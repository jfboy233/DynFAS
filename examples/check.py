"""Verify two logs from overlapping probes on one GPU. Pass host inventory JSON."""
import json
import re
import sys
from pathlib import Path


def read(path):
    log = Path(path).read_text()
    gpu = re.search(r"GPU=(GPU-[0-9a-f-]+)", log)
    sample = re.search(r"^SMIDS=([0-9,]+)", log, re.M)
    if not gpu or not sample or "READY" not in log:
        sys.exit(f"{path}: no successful probe")
    return gpu[1], set(map(int, sample[1].split(",")))


def main():
    if len(sys.argv) != 4:
        sys.exit("check.py inventory.json a.log b.log")
    cards = {c["UUID"]: c for c in json.loads(Path(sys.argv[1]).read_text())}
    gpu, a = read(sys.argv[2])
    other, b = read(sys.argv[3])
    if gpu != other:
        sys.exit("Different GPUs. Restrict the test to one GPU.")
    card = cards[gpu]
    grain = card["Grain"]
    for pct, ids in [(30, a), (50, b)]:
        expected = card["SM"] * pct // 100 // grain * grain
        if not expected or len(ids) != expected:
            sys.exit(f"{pct}%: expected {expected} SMs, observed {len(ids)}")
    if a & b:
        sys.exit(f"Overlapping SM IDs: {sorted(a & b)}")
    print(f"{gpu}: {len(a)} + {len(b)} SMs, disjoint samples")


if __name__ == "__main__":
    main()

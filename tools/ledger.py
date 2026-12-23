"""Read Linux host POSIX locks without opening or modifying a live ledger."""
import json
import os
from pathlib import Path


# Core reserves offsets above SMID_MAX + 1 for membership, on the same inode.
MEMBER_BASE = (1 << 32) + 1


def owners(lines, key, total):
    result = {}
    for line in lines:
        f = line.split()
        if (len(f) != 8 or f[1:3] != ["POSIX", "ADVISORY"]
                or f[3] not in ("READ", "WRITE")):
            continue
        major, minor, inode = f[5].split(":")
        if (int(major, 16), int(minor, 16), int(inode)) != key:
            continue
        first = int(f[6])
        if first >= MEMBER_BASE:
            continue
        if f[7] == "EOF":
            raise RuntimeError("unexpected unbounded ledger lock")
        # Account for merged adjacent locks, including byte 0 (admission).
        last = min(int(f[7]), MEMBER_BASE - 1)
        if last < first or last - max(1, first) + 1 > total:
            raise RuntimeError("unexpected ledger lock range")
        row = result.setdefault(int(f[4]), {"admitting": False, "smids": []})
        row["admitting"] |= first == 0 and f[3] == "WRITE"
        row["smids"].extend(range(max(0, first - 1), last))
    for row in result.values():
        row["smids"].sort()
    return result


def identity(pid):
    keys = {b"DYNFAS_CLAIM_UID": "claim", b"HAMI_GREEN_ALLOCATION_ID": "share"}
    values = {"claim": None, "share": None}
    try:
        for part in Path(f"/proc/{pid}/environ").read_bytes().split(b"\0"):
            key, _, value = part.partition(b"=")
            if key in keys:
                values[keys[key]] = value.decode(errors="replace")
    except OSError:
        pass
    return values


def main():
    root = Path("/var/lib/dynfas")
    locks = Path("/proc/locks").read_text().splitlines()
    for card in json.loads((root / "inventory.json").read_text()):
        name = "green-sm-" + card["UUID"][4:].replace("-", "").lower()
        try:
            stat = (root / "ledger" / name).stat()
        except FileNotFoundError:
            continue
        key = (os.major(stat.st_dev), os.minor(stat.st_dev), stat.st_ino)
        for pid, row in owners(locks, key, card["SM"]).items():
            print(json.dumps(dict(gpu=card["UUID"], pid=pid, **identity(pid), **row)))


if __name__ == "__main__":
    main()

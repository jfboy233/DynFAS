"""Read Linux host POSIX locks without opening or modifying a live ledger."""
import json
import os
from pathlib import Path


def owners(lines, key, total):
    result = {}
    for line in lines:
        f = line.split()
        if len(f) != 8 or f[1:4] != ["POSIX", "ADVISORY", "WRITE"]:
            continue
        major, minor, inode = f[5].split(":")
        if (int(major, 16), int(minor, 16), int(inode)) != key:
            continue
        if f[7] == "EOF" or int(f[7]) - int(f[6]) > total:
            raise RuntimeError("unexpected ledger lock range")
        # Byte 0 serializes admission. Linux may merge adjacent ranges.
        first, last = int(f[6]), int(f[7])
        row = result.setdefault(int(f[4]), {"admitting": False, "smids": []})
        row["admitting"] |= first == 0
        row["smids"].extend(range(max(0, first - 1), last))
    return result


def claim(pid):
    try:
        for part in Path(f"/proc/{pid}/environ").read_bytes().split(b"\0"):
            if part.startswith(b"DYNFAS_CLAIM_UID="):
                return part.split(b"=", 1)[1].decode(errors="replace")
    except OSError:
        pass
    return None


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
            print(json.dumps(dict(gpu=card["UUID"], pid=pid, claim=claim(pid), **row)))


if __name__ == "__main__":
    main()

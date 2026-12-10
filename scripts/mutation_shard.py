#!/usr/bin/env python3
"""Write one shard of the mutation tables as a table of its own.

Usage: python3 scripts/mutation_shard.py I/N DIRECTORY TABLE...

Shard I/N holds the entries whose position across all the tables, counted
from 0, leaves remainder I when divided by N. The shard is written to
DIRECTORY as a new table, unchanged entry by entry, and its path printed,
so `scripts/comfy.py mutate` tests each entry in its own copy exactly as it
would from the original tables. Shards 0/N to N-1/N together hold every
entry exactly once, so parallel CI jobs can each run one. An empty shard is
an error: it means N is larger than the number of entries.
"""
import json
from pathlib import Path
import re
import sys

SPEC = re.compile(r"([0-9]{1,2})/([0-9]{1,2})", re.ASCII)


def parse(spec):
    """Return (index, count) for an I/N shard, or raise ValueError."""
    match = SPEC.fullmatch(spec)
    if match is None or any(len(part) > 1 and part.startswith("0") for part in match.groups()):
        raise ValueError("shard must be I/N with 0 <= I < N, got: " + repr(spec))
    index, count = int(match[1]), int(match[2])
    if index >= count:
        raise ValueError("shard must be I/N with 0 <= I < N, got: " + repr(spec))
    return index, count


def entries(tables):
    """Return every entry of every table, in order."""
    found = []
    for table in tables:
        value = json.loads(Path(table).read_text(encoding="utf-8"))
        if not isinstance(value, list):
            raise ValueError(table + ": a table must be a list")
        found.extend(value)
    return found


def main(argv):
    if len(argv) < 3:
        print(__doc__.strip().splitlines()[2], file=sys.stderr)
        return 2
    try:
        index, count = parse(argv[0])
    except ValueError as error:
        print(error, file=sys.stderr)
        return 2
    try:
        selected = [entry for position, entry in enumerate(entries(argv[2:])) if position % count == index]
    except (OSError, ValueError) as error:
        print(error, file=sys.stderr)
        return 1
    if not selected:
        print("shard {} of the tables is empty".format(argv[0]), file=sys.stderr)
        return 1
    output = Path(argv[1]) / "mutation-shard-{}-of-{}.json".format(index, count)
    output.write_text(json.dumps(selected, indent=2) + "\n", encoding="utf-8")
    print(output)
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))

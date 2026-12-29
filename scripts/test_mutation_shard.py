#!/usr/bin/env python3
"""Check scripts/mutation_shard.py and the CI jobs that run its shards."""
import json
from pathlib import Path
import re
import subprocess
import sys
import tempfile
import unittest

ROOT = Path(__file__).resolve().parents[1]
SHARD = ROOT / "scripts" / "mutation_shard.py"


def entry(name):
    return {"name": name, "file": "x.go", "before": "a", "after": "b", "package": "./x", "run": "^TestX$"}


class MutationShardTest(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory(prefix="mutation-shard-")
        self.addCleanup(self.temporary.cleanup)
        self.dir = Path(self.temporary.name)
        self.tables = []
        for table, names in (("one.json", "abcde"), ("two.json", "fg"), ("three.json", "h")):
            path = self.dir / table
            path.write_text(json.dumps([entry(name) for name in names]), encoding="utf-8")
            self.tables.append(str(path))

    def shard(self, spec, *tables):
        out = self.dir / "out"
        out.mkdir(exist_ok=True)
        result = subprocess.run([sys.executable, str(SHARD), spec, str(out), *tables],
                                capture_output=True, text=True, check=False)
        return result.stdout.strip(), result.returncode

    def test_shards_partition_the_entries_unchanged(self):
        everything = [entry(name) for name in "abcdefgh"]
        for count in range(1, len(everything) + 1):
            seen = []
            for index in range(count):
                path, status = self.shard("{}/{}".format(index, count), *self.tables)
                self.assertEqual(status, 0, (index, count))
                part = json.loads(Path(path).read_text(encoding="utf-8"))
                self.assertEqual(part, everything[index::count])
                seen.extend(part)
            self.assertEqual(sorted(seen, key=lambda e: e["name"]), everything)

    def test_adversarial_shards_are_refused(self):
        for spec in ("1/1", "2/1", "-1/2", "1", "/", "/2", "1/", "a/b", "0/0", "00/2", "0/02", "0/2/3",
                     " 0/2", "0/2 ", "0x1/2", "١/2", "1/100", "$(id)/2", "*/2", ""):
            with self.subTest(spec=spec):
                self.assertEqual(self.shard(spec, *self.tables), ("", 2))
        self.assertEqual(self.shard("8/9", *self.tables)[1], 1)
        self.assertEqual(self.shard("0/1", str(self.dir / "missing.json"))[1], 1)
        (self.dir / "object.json").write_text("{}", encoding="utf-8")
        self.assertEqual(self.shard("0/1", str(self.dir / "object.json"))[1], 1)
        self.assertEqual(self.shard("0/1")[1], 2)

    def test_release_runs_every_shard_of_every_table(self):
        makefile = (ROOT / "Makefile").read_text(encoding="utf-8")
        tables = re.search(r"^test-mutations:\n\tpython3 scripts/comfy.py mutate (.*)$", makefile, re.M)
        self.assertIsNotNone(tables)
        shard_tables = re.search(r'mutation_shard.py "\$\(MUTATION_SHARD\)" "\$\$dir" (.*)\); \\$', makefile, re.M)
        self.assertIsNotNone(shard_tables)
        self.assertEqual(shard_tables[1].split(), tables[1].split())
        for workflow in ("release.yml",):
            text = (ROOT / ".github" / "workflows" / workflow).read_text(encoding="utf-8")
            matrix = re.search(r"^\s+shard: \[([0-9, ]+)\]\n\s+shards: \[([0-9]+)\]$", text, re.M)
            self.assertIsNotNone(matrix, workflow + " has no mutation shard matrix")
            count = int(matrix[2])
            self.assertEqual([int(x) for x in matrix[1].split(",")], list(range(count)), workflow)
            self.assertIn('make test-mutation-shard MUTATION_SHARD="${{ matrix.shard }}/${{ matrix.shards }}" || exit 1',
                          text, workflow)
            # comfy.py runs the pinned Comfylib's tooling, which a fresh
            # runner has only after the modules are downloaded.
            self.assertRegex(text, r"run: go mod download \|\| exit 1\n\s+- name: Mutations, shard ", workflow)


    def test_race_tests_run_in_full(self):
        workflows = ROOT / ".github" / "workflows"
        release = (workflows / "release.yml").read_text(encoding="utf-8")
        matrix = re.search(r"^\s+part: \[([0-9, ]+)\]\n\s+parts: \[([0-9]+)\]$", release, re.M)
        self.assertIsNotNone(matrix)
        first = re.search(r"^\s+RACE_SHARD: 0/([0-9]+)$", release, re.M)
        self.assertEqual(first[1], matrix[2])
        self.assertEqual([0] + [int(x) for x in matrix[1].split(",")], list(range(int(matrix[2]))))
        self.assertIn('make test-race RACE_SHARD="${{ matrix.part }}/${{ matrix.parts }}" || exit 1', release)
        # A new machine has no modules, and the race tool comes from one of them.
        job = re.search(r"^  race:\n(?:    .*\n|\n)+", release, re.M)[0]
        self.assertIn("run: go mod download || exit 1", job[:job.index("make test-race")])
        self.assertIn("RACE_SHARD: 0/" + matrix[2], (workflows / "ci.yml").read_text(encoding="utf-8"))
        # Every commit the smaller workflow sees, the release workflow sees too.
        self.assertIn("  push:\n    branches: ['**']\n    tags: ['v*']\n  pull_request:\n", release)


if __name__ == "__main__":
    unittest.main()

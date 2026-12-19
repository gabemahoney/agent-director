"""Check that the b.n2z slow-read configurations partition precision exactly.

Run inside the scheduler check context: python3 spec/tla/omt/check-partitions.py
This checks manifest coverage; SANY/TLC still have to check every partition.
"""

import csv
import itertools
from pathlib import Path
import re


root = Path(__file__).resolve().parent
rows = list(csv.reader(
    (line for line in (root / "suite.tsv").read_text().splitlines()
     if line and not line.startswith("#")),
    delimiter="\t",
))
partitions = []
for row in rows:
    if not row[2].startswith("ms_slowidle_p"):
        continue
    if len(row) != 8 or row[4] != "pass" or row[5] != "fast" or row[7] != "-":
        raise SystemExit(f"Invalid green partition row: {row}")
    cfg = (root / "cfg" / (row[2] + ".cfg")).read_text()
    for declaration in ('MaxTurns = 2', 'Design = "ms"', 'SlowReads = TRUE',
                        'EndKinds = {"stop", "idle"}'):
        if not re.search(r"(?m)^\s*" + re.escape(declaration) + r"\s*$", cfg):
            raise SystemExit(f"{row[2]} does not set {declaration}")
    match = re.search(r"(?m)^\s*PreciseRows = \{([0-9, ]*)\}\s*$", cfg)
    if not match:
        raise SystemExit(f"Missing precision partition in {row[2]}")
    partitions.append(frozenset(int(r.strip()) for r in match[1].split(",") if r.strip()))

expected = {frozenset(subset) for size in range(4)
            for subset in itertools.combinations((1, 2, 3), size)}
if len(partitions) != 8 or set(partitions) != expected:
    raise SystemExit(f"Expected each subset of rows 1, 2, 3 exactly once; found {partitions}")
print("PASS: eight disjoint precision assignments cover all subsets of rows 1, 2, 3")

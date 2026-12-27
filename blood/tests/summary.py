"""Print per-run ranges from tests/measure.py JSON lines."""
import collections
import json
import statistics
import sys

groups = collections.defaultdict(list)
peaks = collections.defaultdict(list)

for line in open(sys.argv[1], encoding="utf-8"):
    row = json.loads(line)
    groups[row["case"], row["server"]].append(row)
    peaks[row["server"]].append(row["peak_kib"])


def spread(rows, field):
    values = [row[field] for row in rows]
    return f"{statistics.median(values)} ({min(values)}–{max(values)})"


for (case, server), rows in groups.items():
    field = "cores" if case == "streams" else "cpu_us"
    print(case, server, field, spread(rows, field), "p99_ms", spread(rows, "p99"),
          "requests", sum(r["requests"] for r in rows), "errors", sum(r["s5xx"] + r["failed"] for r in rows))

for server, values in peaks.items():
    print(server, "peak MiB", round(max(values) / 1024, 1))

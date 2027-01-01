"""Interleave local servers using the load example from the Rust branch."""

import json
import os
import pathlib
import subprocess
import sys
import time

from fixture import Server, Valkey

EXES = [item.split("=", 1) for item in sys.argv[1:]]
CASES = {
    "full": ("production", 0, 2, 4, 64, 0),
    "paced": ("production", 150, 6, 4, 32, 0),
    "flood": ("flood", 0, 2, 4, 64, 0),
    "badge": ("badge", 0, 2, 4, 64, 0),
    "streams": ("streams", 100, 3, 2, 16, 3000),
}


def measure(db, name, exe, case, turn):
    scenario, rate, duration, conns, concurrency, streams = CASES[case]
    db.conn.flushall()
    db.conn.set("K:load:hot", 0)
    db.conn.mset({f"K:load:k{i}": 10 for i in range(2000)})
    limited = case in ("full", "paced", "flood")
    with Server(db, pathlib.Path(exe).resolve(), RATE_LIMIT_ENABLED=str(limited).lower()) as s:
        assert s.request("/hit/smoke/key")[:2] == (200, b'{"value":1}')
        assert s.request("/get/load/k101/shield")[0] == 200

        if limited:
            for ip in range(4):
                headers = {"X-Forwarded-For": f"10.0.{ip}.7"}

                for i in range(31):
                    status = s.request("/hit/smoke/key", **headers)[0]
                    assert status == (200 if i < 30 else 429), (i, status)

        row = dict(case=case, server=name, turn=turn, start=time.time(), load=os.getloadavg()[0])
        result = subprocess.check_output([os.environ["LOAD"], s.addr, str(s.proc.pid), scenario,
                                          *map(str, [rate, duration, conns, concurrency, streams])], timeout=60)
        row.update(json.loads(result))

        for line in pathlib.Path(f"/proc/{s.proc.pid}/status").read_text().splitlines():
            if line.startswith("VmHWM:"):
                row["peak_kib"] = int(line.split()[1])

        print(json.dumps(row), flush=True)

        # End this isolated instance after the measured interval. Go otherwise
        # idles for its full five-second shutdown deadline between samples.
        if name == "go":
            s.proc.kill()
            s.proc.wait()
            s.killed_after_sample = True

        assert not row["failed"] and not row["s5xx"] and row["requests"] > 0
        assert row["s2xx"] + row["s4xx"] == row["requests"]

        if case == "badge":
            assert 0.01 < row["s4xx"] / row["requests"] < 0.03  # k0 through k9 fail key validation

        if case == "streams":
            assert not row["s4xx"]

        if case == "flood":
            assert row["s4xx"] >= row["requests"] * 0.999


with Valkey() as db:
    for turn in range(int(os.getenv("ROUNDS", "3"))):
        for case in os.getenv("CASES", ",".join(CASES)).split(","):
            for name, exe in EXES[turn % len(EXES):] + EXES[:turn % len(EXES)]:
                measure(db, name, exe, case, turn)

"""Exercise the release binary against a fresh Valkey. Run from blood/."""

import contextlib
import http.client
import json
import pathlib
import random
import re
import socket
import struct
import sys
import time
from concurrent.futures import ThreadPoolExecutor

import h2.config
import h2.connection
import h2.events
import h2.settings
import hpack

from fixture import Server, Valkey, port, wait


class H2:
    def __init__(self, s, window=65535):
        self.sock = s.socket()
        self.conn = h2.connection.H2Connection(config=h2.config.H2Configuration(client_side=True))
        self.conn.initiate_connection()
        self.conn.update_settings({h2.settings.SettingCodes.INITIAL_WINDOW_SIZE: window})
        self.flush()
        self.status = {}
        self.data = {}
        self.done = set()
        self.until(lambda: self.conn.remote_settings.max_concurrent_streams == 1000)

    def flush(self):
        self.sock.sendall(self.conn.data_to_send())

    def get(self, path):
        i = self.conn.get_next_available_stream_id()
        self.conn.send_headers(i, [(":method", "GET"), (":scheme", "http"),
                                    (":authority", "test"), (":path", path)], end_stream=True)
        self.data[i] = bytearray()

        return i

    def until(self, check):
        self.flush()
        deadline = time.monotonic() + 10

        while not check():
            assert time.monotonic() < deadline
            data = self.sock.recv(65536)
            assert data, "unexpected EOF"

            for event in self.conn.receive_data(data):
                if isinstance(event, h2.events.ResponseReceived):
                    self.status[event.stream_id] = int(dict(event.headers)[b":status"])
                elif isinstance(event, h2.events.DataReceived):
                    self.data[event.stream_id] += event.data
                    self.conn.acknowledge_received_data(event.flow_controlled_length, event.stream_id)
                elif isinstance(event, h2.events.StreamEnded):
                    self.done.add(event.stream_id)
                elif isinstance(event, (h2.events.StreamReset, h2.events.ConnectionTerminated)):
                    raise AssertionError(event)

            self.flush()

    def close(self):
        self.sock.close()


def values(data):
    return [json.loads(x[6:])["value"] for x in data.split(b"\n\n") if x]


def streams(s, db):
    key = "/stream/load/one"
    code, body, _ = s.request("/create/load/one?initializer=1", "POST")
    assert code == 201
    auth = {"Authorization": "Bearer " + json.loads(body)["admin_key"]}

    with contextlib.closing(H2(s)) as c:
        i = c.get(key)
        c.until(lambda: c.data[i])
        assert values(c.data[i]) == [1]

        for op, n in [("set", 50), ("update", -4), ("reset", 0)]:
            assert s.request(f"/{op}/load/one?value={n}", "POST", **auth)[0] == 200

        c.until(lambda: b'"value":0}' in c.data[i])
        assert values(c.data[i]) == [1, 50, 46, 0]
        c.conn.reset_stream(i)
        c.flush()
        wait(lambda: s.metric("abacus_sse_clients_total") == 0)

    with contextlib.closing(H2(s, window=100)) as slow, contextlib.closing(H2(s)) as hits:
        i = slow.get(key)
        slow.until(lambda: i in slow.status)

        for _ in range(25):
            ids = [hits.get("/hit/load/one") for j in range(100)]
            hits.until(lambda: ids[-1] in hits.done)

        assert sorted(json.loads(x)["value"] for x in hits.data.values()) == list(range(1, 2501))
        assert db.conn.get("K:load:one") == b"2500"
        slow.until(lambda: b'"value":2500}' in slow.data[i])
        seen = values(slow.data[i])
        assert seen == sorted(set(seen)) and len(seen) < 2501
        assert s.metric("abacus_sse_message_drops_total") > 0

    with contextlib.ExitStack() as stack:
        pool = [stack.enter_context(contextlib.closing(H2(s))) for _ in range(3)]
        for c in pool:
            for _ in range(10):
                ids = [c.get(key) for _ in range(100)]
                c.until(lambda: all(c.data[i] for i in ids))

            assert len(c.status) == 1000

        assert s.metric("abacus_sse_clients_total") == 3000

        # The client library correctly refuses to open stream 1001. Send a
        # literal HEADERS frame to test the peer enforcing its own limit.
        extra = hpack.Encoder().encode([(":method", "GET"), (":scheme", "http"),
                                        (":authority", "test"), (":path", key)])
        sock = pool[0].sock
        sock.sendall(len(extra).to_bytes(3, "big") + struct.pack("!BBI", 1, 5, 2001) + extra)
        head = sock.recv(9, socket.MSG_WAITALL)
        assert head[3] == 3 and int.from_bytes(head[5:], "big") == 2001, head
        assert int.from_bytes(sock.recv(4, socket.MSG_WAITALL), "big") == 7
        assert s.metric("abacus_sse_clients_total") == 3000

        with ThreadPoolExecutor(6) as workers:
            pending = [workers.submit(s.request, "/hit/load/one") for _ in range(24)]
            assert s.request("/delete/load/one", "POST", **auth)[0] == 200
            assert all(t.result()[0] == 200 for t in pending)

        for c in pool:
            c.until(lambda: len(c.done) == 1000)
            assert all(values(raw)[0] == 2500 for raw in c.data.values())

    wait(lambda: s.metric("abacus_sse_clients_total") == 0)
    assert s.metric("abacus_sse_keys_tracked") == 0


def malformed_targets(s, db):
    # Compare the exact SVG with the default label at each expected count.
    # A tiny H2 window forces DATA to resume on WINDOW_UPDATE. Repeating
    # targets on the same connection exercises indexed HPACK entries.
    with contextlib.closing(H2(s, window=64)) as conn:
        def h2_get(path):
            stream = conn.get(path)
            conn.until(lambda: stream in conn.done)

            return conn.status[stream], bytes(conn.data[stream])

        n = 0

        for get in (lambda path: s.request(path)[:2], h2_get, h2_get):
            for query in ("text=100%", "x=50%off", "a=%", "a=x|y{z}^`\\<\">[]"):
                n += 1
                db.conn.set(f"K:expected:badge{n}", n)
                expected = s.request(f"/get/expected/badge{n}/shield")[:2]
                assert expected[0] == 200 and b"<svg" in expected[1]
                assert get("/hit/probe/key/shield?" + query) == expected
                assert int(db.conn.get("K:probe:key")) == n

            for bad in ("%", "%2", "%zz"):
                assert get("/hit/probe/key" + bad + "?a=%")[0] == 400

            assert get(f"/get/expected/badge{n}?callback=%zz&callback=ok") == (
                200, b'ok({"value":%d});' % n)
            assert int(db.conn.get("K:probe:key")) == n
            assert db.conn.keys("K:probe:*") == [b"K:probe:key"]


def basic(s, db):
    code, body, _ = s.request("/hit/malformed/label/shield?text=A%FFB")
    assert code == 200 and b"A\xffB" in body and b"\xef\xbf\xbd" not in body
    assert s.request("/get/load/abc")[0] == 404
    assert s.request("/hit/load/abc?callback=%zz&callback=ok")[:2] == (200, b'ok({"value":1});')
    assert s.request("/get/load/abc")[0] == 404
    time.sleep(0.3)
    db.conn.expire("K:load:abc", 30)
    assert s.request("/get/load/abc")[1] == b'{"value":1}'
    assert db.conn.ttl("K:load:abc") > 14515190
    db.conn.expire("K:load:abc", 30)
    assert s.request("/hit/load/abc")[1] == b'{"value":2}'
    assert db.conn.ttl("K:load:abc") > 14515190
    db.conn.set("K:load:abc", -(2**63))
    assert json.loads(s.request("/hit/load/abc")[1])["value"] == -(2**63) + 1
    db.conn.set("K:load:abc", 2**63 - 3)

    with contextlib.closing(H2(s)) as c:
        ids = [c.get("/hit/load/abc") for _ in range(5)]
        c.until(lambda: len(c.done) == 5)
        assert sorted(c.status.values()) == [200, 200, 500, 500, 500]
        assert int(db.conn.get("K:load:abc")) == 2**63 - 1

    assert s.request("/stats")[0] == 200

    with s.socket() as client:
        client.sendall(b"GET /stream/load/abc HTTP/1.1\r\nHost: test\r\n\r\n")
        wait(lambda: s.metric("abacus_sse_clients_total") == 1)
        assert s.request("/get/load/abc")[0] == 200
        s.stop()
        assert b"0\r\n\r\n" in client.makefile("rb").read()

    assert int(db.conn.get("stats:hit")) == 9


def limited(db):
    with Server(db, RATE_LIMIT_ENABLED="true", CLIENT_IP_HEADER="Fly-Client-IP") as s:
        for n in range(31):
            code, _, h = s.request("/hit/load/lim", **{"Fly-Client-IP": "2001:db8::1",
                                                        "X-Forwarded-For": f"10.0.0.{n}"})
            assert code == (200 if n < 30 else 429)
            assert int(h["Ratelimit-Remaining"]) == max(29 - n, 0)

        assert 1 <= int(h["Retry-After"]) <= 10 and h["Ratelimit-Policy"] == "30;w=10"
        assert db.conn.get("K:load:lim") == b"30"
        assert s.request("/hit/load/lim", **{"Fly-Client-IP": "2001:db8::2"})[0] == 200


def outage(db):
    failed = (500, b'{"error":"Failed to get data. Try again later."}')

    with Server(db, REDIS_PORT=str(port())) as s:
        assert s.request("/hit/load/down")[:2] == failed

    with Server(db) as s:
        assert s.request("/hit/load/down")[0] == 200
        db.conn.execute_command("CLIENT", "PAUSE", 600, "ALL")
        assert s.request("/hit/load/down")[1] == b'{"value":2}'
        db.command("pause")

        try:
            t = time.monotonic()
            assert s.request("/hit/load/down")[:2] == failed
            assert time.monotonic() - t < 2.5
            assert s.started()
        finally:
            db.command("unpause")

        wait(lambda: s.request("/info/load/down")[0] == 200)
        assert int(db.conn.get("K:load:down")) in (2, 3)
        db.command("restart", "-t", "1")
        wait(lambda: s.request("/info/load/down")[0] == 200)
        assert s.request("/hit/load/down")[1] == b'{"value":1}'


def raw(s, data):
    with s.socket() as client:
        try:
            client.sendall(data)
            client.settimeout(0.05)

            return client.recv(16384)
        except OSError:
            return b""


def hostile(s):
    req = b"GET /healthcheck HTTP/1.1\r\nHost: test\r\n\r\n"

    with s.socket() as client:
        client.sendall(req * 100 + req.replace(b"Host:", b"Connection: close\r\nHost:"))
        assert client.makefile("rb").read().count(b"200 OK") == 101

    assert b"200 OK" in raw(s, b"POST /create/raw/one HTTP/1.1\r\nHost: t\r\nTransfer-Encoding: chunked\r\n\r\n3\r\nabc\r\n0\r\n\r\n" + req)
    assert b" 4" in raw(s, b"GET / HTTP/1.1\r\nHost: x\r\nX: " + b"x" * 100000 + b"\r\n\r\n")
    assert b" 4" in raw(s, b"POST / HTTP/1.1\r\nHost: x\r\nContent-Length: 18446744073709551615\r\n\r\n")
    assert s.request("/hit/abc/def")[0] == 200
    rng = random.Random(493)
    preface = b"PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n" + bytes.fromhex("000000040000000000")
    cases = []

    for _ in range(1500):
        junk = rng.randbytes(rng.randrange(1, 256))
        frame = len(junk).to_bytes(3, "big") + bytes([rng.choice([1, 1, 1, 4, 5, 8, 9]), rng.choice([5, 4, 0, 255])]) + struct.pack("!I", 1)
        cases.extend([junk, preface + frame + junk, b"GET /get/abc/" + junk + req[16:],
                      b"GET /get/abc/def/shield?text=" + bytes(b for b in junk if b > 32) + req[16:]])

    with ThreadPoolExecutor(24) as pool:
        list(pool.map(lambda data: raw(s, data), cases))

    assert s.started()

    with s.socket() as silent, s.socket() as slow:
        for _ in range(12):
            try:
                slow.sendall(b"G")
            except OSError:
                break

            time.sleep(1)

        assert silent.recv(1) == slow.recv(1) == b""


def descriptors(db):
    with Server(db, limit=48) as s, contextlib.ExitStack() as stack:
        active = stack.enter_context(s.socket())

        for _ in range(80):
            stack.enter_context(s.socket())

        time.sleep(.15)
        active.sendall(b"GET /healthcheck HTTP/1.1\r\nHost: test\r\n\r\n")
        assert b"200 OK" in active.recv(1024)
        stack.close()
        wait(s.started)


def memory(s):
    before = []

    with s.socket() as client:
        f = client.makefile("rb")

        for block in range(3):
            for batch in range(1000):
                def request(i):
                    ip = f"10.{i >> 16}.{(i >> 8) % 256}.{i % 256}"
                    return f"GET /get/abc/key{i} HTTP/1.1\r\nHost: test\r\nX-Forwarded-For: {ip}\r\n\r\n".encode()

                start = block * 100000 + batch * 100
                client.sendall(b"".join(request(i) for i in range(start, start + 100)))

                for _ in range(100):
                    assert b" 404 " in f.readline()
                    headers = http.client.parse_headers(f)
                    assert f.read(int(headers["Content-Length"])) == b'{"error":"Key not found"}'

            status = pathlib.Path(f"/proc/{s.proc.pid}/status").read_text()
            before.append(int(re.search(r"VmRSS:\s+(\d+)", status)[1]))
            print(f"{(block+1)*100000} unique IPs and keys, RSS KiB {before[-1]}", flush=True)

    assert before[-1] < 128 * 1024 and before[-1] < before[1] + 32 * 1024


if __name__ == "__main__":
    with Valkey() as db:
        if "memory" in sys.argv:
            with Server(db, RATE_LIMIT_ENABLED="true") as s:
                memory(s)
        else:
            with Server(db) as s:
                basic(s, db)

            print("routes, bytes, cache, expiry, integer limits and shutdown passed", flush=True)
            limited(db)

            with Server(db) as s:
                malformed_targets(s, db)
                streams(s, db)

            print("limiter, slow reader, 3000 streams and concurrent delete passed", flush=True)
            outage(db)
            descriptors(db)
            print("Valkey failures, reconnect and fd exhaustion passed", flush=True)

            with Server(db) as s:
                hostile(s)

            print("pipelining, limits, 6000 raw cases and slow clients passed", flush=True)

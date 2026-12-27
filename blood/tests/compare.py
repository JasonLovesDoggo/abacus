#!/usr/bin/env python3
"""Sends the same requests to two Abacus servers and reports every difference.

    compare.py http://127.0.0.1:28080 http://127.0.0.1:28081 [max] [--h2]

Point the servers at different, empty Redis databases with rate limiting off.
The first is the reference. Never point this at production.

The corpus excludes font sizes that are NaN, hexadecimal or over 512.
"""
import http.client, itertools, json, re, sys, threading, time
import ipaddress
from concurrent.futures import ThreadPoolExecutor
from urllib.parse import quote, urlparse

for u in sys.argv[1:3]:
    if not ipaddress.ip_address(urlparse(u).hostname).is_loopback:
        raise ValueError("comparison is restricted to loopback addresses")

A, B = (urlparse(u).netloc for u in sys.argv[1:3])
RUN = f"{int(time.time()) % 10**7}"
IGNORED = {"date", "content-length", "last-modified", "accept-ranges", "transfer-encoding"}
MASKS = [
    (rb'"admin_key":"[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}"', b'"admin_key":X'),
    (rb'"(uptime|db_uptime|shard|expired_keys__since_restart|key_misses__since_restart)":"[^"]*"', rb'"\1":X'),
]

# Characters that belong escaped in a URL, but that clients send as they are.
RAW = ["a|b", "{x}", "a^b", "a`b", "a\\b", "[a]", "a'b", "a<b>", 'a"b', "!*()", "a#b", "caf\u00e9", "\u65e5\u672c"]
http.client.HTTPConnection._encode_request = lambda self, request: request.encode()
local = threading.local()


def h2send(host, method, path, headers):
    import socket
    import h2.config
    import h2.connection
    import h2.events

    conns = local.__dict__.setdefault("h2", {})
    if host not in conns:
        address, port = host.rsplit(":", 1)
        sock = socket.create_connection((address, int(port)), timeout=10)
        conn = h2.connection.H2Connection(config=h2.config.H2Configuration(client_side=True))
        conn.initiate_connection()
        conns[host] = (sock, conn)

    sock, conn = conns[host]
    stream = conn.get_next_available_stream_id()
    fields = [(":method", method), (":scheme", "http"), (":authority", host), (":path", path)]
    fields.extend((k.lower(), v) for k, v in headers.items())
    conn.send_headers(stream, fields, end_stream=True)
    body = bytearray()
    result = []

    while True:
        sock.sendall(conn.data_to_send())
        data = sock.recv(65536)
        if not data:
            raise EOFError(host, path)

        for ev in conn.receive_data(data):
            if isinstance(ev, h2.events.ResponseReceived):
                for k, v in ev.headers:
                    if k == b":status":
                        status = int(v)
                    elif k.decode() not in IGNORED:
                        result.append((k.decode(), v.decode("latin-1")))

            if isinstance(ev, h2.events.DataReceived):
                body.extend(ev.data)
                conn.acknowledge_received_data(ev.flow_controlled_length, ev.stream_id)

            if isinstance(ev, h2.events.StreamReset):
                return 0, [], b"RST_STREAM"

            if isinstance(ev, h2.events.StreamEnded):
                return status, sorted(result), bytes(body)


def send(host, method, path, headers, tokens={}):
    if "--h2" in sys.argv:
        return h2send(host, method, path, headers)

    conns = local.__dict__.setdefault("conns", {})

    for attempt in (0, 1):
        c = conns.get(host) or conns.setdefault(host, http.client.HTTPConnection(host, timeout=20))

        try:
            c.putrequest(method, path, skip_accept_encoding=True)

            for k, v in headers.items():
                c.putheader(k, v)

            if method == "POST":
                c.putheader("Content-Length", "0")

            c.endheaders()
            r = c.getresponse()
            body = r.read()
            break
        except (http.client.HTTPException, OSError):
            conns.pop(host).close()

            if attempt:
                raise

    # A client can't tell a missing Content-Length from a chunked body, but it
    # can tell a wrong one, and http.client checks that for us.
    return r.status, sorted((k, v) for k, v in r.getheaders() if k.lower() not in IGNORED), body


def masked(reply, extra):
    status, headers, body = reply

    for pattern, to in MASKS + extra:
        body = re.sub(pattern, to, body)

    return status, headers, body


def compare(name, method, path, headers={}, extra=[], paths=None):
    a = masked(send(A, method, (paths or [path] * 2)[0], headers), extra)
    b = masked(send(B, method, (paths or [path] * 2)[1], headers), extra)
    if a == b:
        return None

    return f"{name}: {method} {path} {headers}\n    want {a}\n    got  {b}"


def in_order():
    """Requests that change state, so their order matters."""
    ns, out = "cmp" + RUN, []

    def t(method, path, **kw):
        out.append(compare("state", method, path, **kw))

    get, post = "GET", "POST"
    t(get, f"/get/{ns}/one")
    t(get, f"/info/{ns}/one")

    for _ in range(3):
        t(get, f"/hit/{ns}/one")

    time.sleep(0.4)

    for q in ("", "?callback=cb", "?callback=", "?callback=a.b%5B%22x%22%5D%3C%2Fscript%3E%26'%5C", "?callback=%C3%A9%0A",
              "?callback=a+b", "?callback=%zz&callback=ok", "?callback=a;b", "?x=1&callback=q"):
        t(get, f"/get/{ns}/one{q}")
        t(get, f"/hit/{ns}/one{q}")

    for raw in RAW:
        t(get, f"/hit/{ns}/one?callback={raw}")

    t(get, f"/info/{ns}/one")
    t(get, f"/info/{ns}/one/")
    t(post, f"/create/{ns}/made?initializer=41")
    t(post, f"/create/{ns}/made")
    t(get, f"/create/{ns}/made2")
    t(get, f"/create/{ns}/made3/")

    for bad in ("x", "1.5", "", "9223372036854775808", "+5", "-5", "0x10", "1_000", " 5"):
        t(get, f"/create/{ns}/init{abs(hash(bad)) % 9999}?initializer={quote(bad)}")

    t(get, f"/create/justkey{RUN}/")
    t(get, f"/get/default/justkey{RUN}")
    t(get, f"/info/justkey{RUN}/")
    t(get, "/create/", extra=[(rb'"(key|namespace)":"[A-Za-z0-9_-]{16}"', rb'"\1":X')])

    admin = [json.loads(send(h, post, f"/create/{ns}/owned?initializer=10", {})[2])["admin_key"] for h in (A, B)]

    for action in ("update", "set", "reset", "delete"):
        for q in ("", "?token=", "?token=nope", "?value=3"):
            t(post, f"/{action}/{ns}/owned{q}")
            t(post, f"/{action}/{ns}/one{q}")
            t(post, f"/{action}/{ns}/missing{q}")

        for auth in ("Bearer nope", "bearer x", "Bearer ", "Basic x", "Bearer"):
            t(post, f"/{action}/{ns}/owned", headers={"Authorization": auth})

        t(post, f"/{action}/{ns}/one?token=x")

    for action, value in [("update", v) for v in ("5", "-7", "0", "x", "1.5", "", "99999999999999999999", "+2")] + [
        ("set", v) for v in ("100", "-1", "0", "x", "", "9223372036854775807")
    ] + [("update", "1"), ("reset", ""), ("reset", "5"), ("update", "9")]:
        paths = [f"/{action}/{ns}/owned?token={a}&value={quote(value)}" for a in admin]
        t(post, paths[0], paths=paths)
        t(get, f"/info/{ns}/owned")

    paths = [f"/delete/{ns}/owned?token={a}" for a in admin]
    t(post, paths[0], paths=paths)
    t(post, paths[0], paths=paths)
    t(get, f"/info/{ns}/owned")
    t(get, f"/hit/{ns}/owned")

    return out


def stateless():
    ns = "cmp" + RUN
    names = ["ab", "abc", "a" * 64, "a" * 65, "a.b", "a-b_c", "a%20b", "a%2Fb", "%C3%A9%C3%A9", "a+b", "a$b", "...", "%00%00%00",
             ":HOST:", ":PATH:", "%3AHOST%3A", "a%22b%3C%26%3E"]
    paths = ["", "/", "//", "/healthcheck", "/healthcheck/", "/docs", "/docs/", "/stats/", "/favicon.ico", "/favicon.svg",
             "/favicon.ico/", "/create", "/create?initializer=3", "/get", "/get/", "/get/ab", "/get/abc/", "/get//key", "/get/abc//",
             "/get/abc/def/", "/get/abc/def/shield/", "/get/abc/def/other", "/get/abc/def/shield/x", "/hit", "/hit/", "/hit/abc",
             "/hit/abc/def/", "/hit//def", "/info", "/info/", "/info/abc", "/info/abc/a/b", "/info/abc//", "/info//abc", "/stream",
             "/stream/", "/stream/abc", "/stream/abc/a/b", "/stream/ab/", "/create/abc/a/b", "/create//abc", "/create//", "/nope",
             "/nope/a/b", "/GET/abc/def", "/get/abc/def?callback", "/../x", "/get/./abc", "/set/abc", "/delete/abc/", "/update//x",
             "/metrics", "/debug/pprof/", "/robots.txt", "/create/abc?q='&x"]
    paths = [p for p in paths if p]
    cases = [(m, p, {}) for p in paths for m in ("GET", "POST", "HEAD", "PUT", "DELETE", "OPTIONS", "PATCH")
             if not (p.startswith("/create/") and m == "GET" and p == "/create/")]
    cases += [("GET", f"/{a}/{x}/abc{s}", {}) for a in ("get", "hit") for x in names for s in ("", "/shield")]
    cases += [("GET", f"/{a}/abc/{x}{s}", {}) for a in ("get", "hit") for x in names for s in ("", "/shield")]
    cases += [(m, f"/{a}/{x}/{y}", {}) for m, a in (("POST", "set"), ("GET", "info")) for x, y in
              itertools.chain(((n, "abc") for n in names), (("abc", n) for n in names)) if ":HOST" not in x + y or a == "info"]
    cases += [("GET", p, {}) for x in RAW for p in (f"/get/{x}/abc", f"/get/abc/{x}", f"/info/abc/{x}/", f"/info/{x}", f"/get/abc/def/?q={x}")]
    cases += [("GET", f"/stream/abc/{x}", {}) for x in ("ab", "a%20b", "a" * 65)]
    urls = ["https://example.com", "http://a.co", "http://x", "ftp://x.com", "example.com", "https://" + "a" * 80 + ".com", "null",
            "https://exa mple.com", "https://example.com/a/b?c=d", "https://example.com:8080", "https://example.com/%20", "", "HTTPS://A.COM",
            "https://", "http://[::1]", "https://é.com", "https://user@host.com", "https://a.com/#f"]
    for u in urls:
        for h, tok in (("Origin", ":HOST:"), ("Referer", ":PATH:")):
            enc = {h: u.encode()}
            cases += [("GET", f"/{a}/{tok}/abc", enc) for a in ("get", "hit", "info")]
            cases += [("GET", f"/{a}/abc/{tok}", enc) for a in ("get", "info", "create")]

        cases += [(m, p, {"Origin": u.encode()}) for m in ("GET", "OPTIONS", "POST", "HEAD")
                  for p in ("/healthcheck", "/get/abc/def", "/nope", "/favicon.ico", "/create", "/set/abc/def")]

    same_mask = [(rb'"uptime":"[^"]*"', b"X")]

    # Counters outlive a run, so give each run its own.
    return [("path", m, p.replace("/abc", f"/c{RUN}"), h, same_mask) for m, p, h in cases]


def badges():
    ns = "bdg" + RUN

    for h in (A, B):
        send(h, "POST", f"/create/{ns}/big?initializer=1234567890", {})
        send(h, "POST", f"/create/{ns}/neg?initializer=-42", {})
        send(h, "POST", f"/create/{ns}/one?initializer=7", {})

    texts = ["counter", "", "Hits today!", "AVAVTo.", "éàü ñ", "日本", "<b>&\"'", "x" * 60, "fi fl 1234567890", "%", "a b\tc",
             "!\"#$%&'()*+,-./:;<=>?@[\\]^_`{|}~", "ABCDEFGHIJKLMNOPQRSTUVWXYZ", "abcdefghijklmnopqrstuvwxyz"]
    fonts = ["verdana", "Arial", "courier_new", "courier", "jetbrainsmono", "jetbrains", "verdana_bold", "verdana_italic",
             "verdana_bold_italic", "arial_bold", "arial_italic", "arial_bold_italic", "nope", "../x"]
    sizes = ["11", "3", "3.01", "4", "7.5", "9", "10", "12", "13.37", "16", "24", "40", "72", "x", "-5", "1e1", ""]
    q = lambda **kw: "&".join(f"{k}={quote(v)}" for k, v in kw.items())
    urls = [q(font=f, fontsize=s, text=t) for f in fonts for s in ("11", "14.5", "24") for t in texts]
    urls += [q(font=f, fontsize=s) for f in fonts for s in sizes]
    urls += [q(style=s, text=t) for s in ("flat", "flat-square", "flat-simple", "plastic", "for-the-badge", "FLAT", "semaphore", "social", "x", "")
             for t in texts]
    colors = ["fff", "FFF", "#fff", "ffffff", "red", "blue", "brightgreen", "zzz", "12", "1234567", "", "12345678", "rgb(1,2,3)", "0f0f", "<"]
    urls += [q(**{k: c}) for k in ("bgcolor", "textcolor") for c in colors]
    urls += [f"text={raw}" for raw in RAW]
    urls += [""]

    return [("badge", "GET", f"/get/{ns}/{k}/shield?{u}", {}, []) for u in urls for k in ("big",)] + [
        ("badge", "GET", f"/{a}/{ns}/{k}/shield", {}, []) for a in ("get", "hit") for k in ("neg", "one")]


def main():
    cases = stateless() + badges()

    # Hits must not race each other, or the two servers count differently.
    ordered = [c for c in cases if "/hit/" in c[2] or c[2].startswith("/create")]
    free = [c for c in cases if c not in ordered]
    problems = in_order() + [compare(*c) for c in ordered]

    with ThreadPoolExecutor(6) as pool:
        problems += pool.map(lambda c: compare(*c), free)

    bad = [p for p in problems if p]
    for p in bad[: int(sys.argv[3]) if len(sys.argv) > 3 and sys.argv[3].isdigit() else 25]:
        print(p)

    print(f"{len(problems)} requests, {len(bad)} differ")
    sys.exit(bool(bad))


main()

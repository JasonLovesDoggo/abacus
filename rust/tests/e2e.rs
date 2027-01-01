//! Runs the real binary against a real Redis (REDIS_HOST and REDIS_PORT,
//! 127.0.0.1:6379 by default). Every test uses its own namespace.

use std::collections::BTreeSet;
use std::io::{BufRead, BufReader, Read, Write};
use std::net::{Shutdown, TcpListener, TcpStream};
use std::process::{Child, Command, Stdio};
use std::sync::Arc;
use std::sync::atomic::{AtomicU8, AtomicU32, Ordering::SeqCst};
use std::thread;
use std::time::{Duration, Instant};

const TTL: i64 = 24 * 7 * 24 * 3600;

fn env(name: &str, default: &str) -> String {
    std::env::var(name).unwrap_or(default.into())
}

fn redis_addr() -> String {
    format!("{}:{}", env("REDIS_HOST", "127.0.0.1"), env("REDIS_PORT", "6379"))
}

/// Sends one inline command and returns the first line of the answer, or the
/// value for a string.
fn redis(command: &str) -> String {
    let mut c = TcpStream::connect(redis_addr()).expect("these tests need a Redis");
    write!(c, "{command}\r\n").unwrap();

    let mut lines = BufReader::new(c).lines().map(|l| l.unwrap());
    let first = lines.next().unwrap();
    if first.starts_with('$') && first != "$-1" { lines.next().unwrap() } else { first }
}

fn unique(name: &str) -> String {
    static N: AtomicU32 = AtomicU32::new(0);
    let now = std::time::SystemTime::now().duration_since(std::time::UNIX_EPOCH).unwrap().as_nanos();

    format!("{name}-{}-{}", now % 1_000_000_000_000, N.fetch_add(1, SeqCst))
}

struct Server {
    child: Child,
    port: u16,
    metrics: u16,
}

impl Drop for Server {
    fn drop(&mut self) {
        let _ = self.child.kill();
        let _ = self.child.wait();
    }
}

struct Answer {
    status: u16,
    headers: String,
    body: String,
}

impl Answer {
    fn header(&self, name: &str) -> Option<&str> {
        self.headers
            .lines()
            .find_map(|l| l.split_once(": ").filter(|(n, _)| n.eq_ignore_ascii_case(name)))
            .map(|(_, v)| v)
    }

    fn value(&self) -> i64 {
        let digits = self.body.strip_prefix("{\"value\":").and_then(|b| b.strip_suffix('}'));
        digits.and_then(|d| d.parse().ok()).unwrap_or_else(|| panic!("{} {}", self.status, self.body))
    }
}

impl Server {
    fn start(vars: &[(&str, &str)]) -> Server {
        let mut child = Command::new(env!("CARGO_BIN_EXE_abacus"))
            .env("PORT", "0")
            .env("METRICS_ADDR", "127.0.0.1:0")
            .env("SENTRY_ENABLED", "false")
            .env("REDIS_HOST", env("REDIS_HOST", "127.0.0.1"))
            .env("REDIS_PORT", env("REDIS_PORT", "6379"))
            .envs(vars.iter().copied())
            .stdout(Stdio::piped())
            .spawn()
            .unwrap();
        let mut log = BufReader::new(child.stdout.take().unwrap());
        let mut line = String::new();
        while !line.contains("listening on port ") {
            line.clear();
            assert!(log.read_line(&mut line).unwrap() > 0, "the server did not start");
        }

        // Keep reading, or the server's log would back up.
        thread::spawn(move || std::io::copy(&mut log, &mut std::io::sink()));

        let mut ports = line.split("port ").skip(1).map(|p| p.trim_end_matches([',', '\n']));
        let mut port = || ports.next().unwrap().split(',').next().unwrap().parse().unwrap();

        Server { port: port(), metrics: port(), child }
    }

    fn open(&self, method: &str, path: &str, headers: &str) -> TcpStream {
        let mut c = TcpStream::connect(("127.0.0.1", self.port)).unwrap();
        c.set_read_timeout(Some(Duration::from_secs(10))).unwrap();
        write!(c, "{method} {path} HTTP/1.1\r\nHost: test\r\nConnection: close\r\n{headers}\r\n").unwrap();

        c
    }

    fn send(&self, method: &str, path: &str, headers: &str) -> Answer {
        let mut text = String::new();
        self.open(method, path, headers).read_to_string(&mut text).unwrap();

        let (head, body) = text.split_once("\r\n\r\n").unwrap();
        let (status, headers) = head.split_once("\r\n").unwrap();

        Answer { status: status[9..12].parse().unwrap(), headers: headers.into(), body: body.into() }
    }

    fn get(&self, path: &str) -> Answer {
        self.send("GET", path, "")
    }

    /// Opens a stream and returns its lines after the headers.
    fn stream(&self, path: &str) -> (TcpStream, impl Iterator<Item = String> + use<>) {
        let c = self.open("GET", path, "");
        let mut lines = BufReader::new(c.try_clone().unwrap()).lines().map_while(|l| l.ok());
        assert_eq!(lines.next().unwrap(), "HTTP/1.1 200 OK");
        lines.by_ref().find(|l| l.is_empty()).unwrap();

        (c, lines.filter(|l| l.starts_with("data: ")))
    }

    fn metric(&self, name: &str) -> f64 {
        let mut c = TcpStream::connect(("127.0.0.1", self.metrics)).unwrap();
        write!(c, "GET /metrics HTTP/1.1\r\nHost: test\r\nConnection: close\r\n\r\n").unwrap();

        let mut text = String::new();
        c.read_to_string(&mut text).unwrap();

        let line = text.lines().find_map(|l| l.strip_prefix(name)?.strip_prefix(' '));

        line.unwrap_or_else(|| panic!("no metric {name}")).parse().unwrap()
    }

    fn wait_for(&self, name: &str, want: f64) {
        let deadline = Instant::now() + Duration::from_secs(5);

        while self.metric(name) != want {
            assert!(Instant::now() < deadline, "{name} is {}, not {want}", self.metric(name));
            thread::sleep(Duration::from_millis(20));
        }
    }

    fn stop(&mut self) -> (Option<i32>, Duration) {
        let start = Instant::now();

        // SAFETY: signals a child we started and have not waited for yet.
        unsafe { libc::kill(self.child.id() as i32, libc::SIGTERM) };

        (self.child.wait().unwrap().code(), start.elapsed())
    }
}

#[test]
fn concurrent_hits_each_get_their_own_number() {
    let server = Server::start(&[]);
    let ns = unique("hits");
    let path = format!("/hit/{ns}/key");
    let mut seen = BTreeSet::new();

    thread::scope(|s| {
        let threads: Vec<_> = (0..20)
            .map(|_| s.spawn(|| (0..50).map(|_| server.get(&path).value()).collect::<Vec<_>>()))
            .collect();
        for t in threads {
            seen.extend(t.join().unwrap());
        }
    });

    assert_eq!(seen, (1..=1000).collect());

    assert_eq!(redis(&format!("GET K:{ns}:key")), "1000");
}

#[test]
fn hits_and_reads_both_refresh_the_expiry() {
    let server = Server::start(&[]);
    let key = unique("ttl");

    for action in ["hit", "get"] {
        redis(&format!("SET K:{key}:key 5 EX 100"));
        server.get(&format!("/{action}/{key}/key")).value();

        let ttl: i64 = redis(&format!("TTL K:{key}:key"))[1..].parse().unwrap();

        assert!((TTL - 5..=TTL).contains(&ttl), "{action} left a TTL of {ttl}");
    }
}

#[test]
fn a_stream_shows_every_change_and_ends_on_delete() {
    let server = Server::start(&[]);
    let ns = unique("sse");
    let made = server.send("POST", &format!("/create/{ns}/key?initializer=5"), "Content-Length: 0\r\n");
    assert_eq!(made.status, 201);

    let token = made.body.split('"').nth(3).unwrap();
    let owner = |action: &str| {
        let headers = format!("Authorization: Bearer {token}\r\nContent-Length: 0\r\n");
        assert_eq!(server.send("POST", &format!("/{action}"), &headers).status, 200, "{action}");
    };

    let (_c, mut lines) = server.stream(&format!("/stream/{ns}/key"));
    let mut next = || lines.next();
    assert_eq!(next().unwrap(), "data: {\"value\":5}");
    server.get(&format!("/hit/{ns}/key"));
    assert_eq!(next().unwrap(), "data: {\"value\":6}");
    server.get(&format!("/hit/{ns}/key/shield"));
    assert_eq!(next().unwrap(), "data: {\"value\":7}");
    owner(&format!("update/{ns}/key?value=-3"));
    assert_eq!(next().unwrap(), "data: {\"value\":4}");
    owner(&format!("set/{ns}/key?value=99"));
    assert_eq!(next().unwrap(), "data: {\"value\":99}");
    owner(&format!("reset/{ns}/key"));
    assert_eq!(next().unwrap(), "data: {\"value\":0}");
    owner(&format!("delete/{ns}/key"));

    assert_eq!(next(), None);
}

#[test]
fn a_client_that_leaves_is_forgotten() {
    let server = Server::start(&[]);
    let path = format!("/stream/{}/key", unique("gone"));
    let (left, _lines) = server.stream(&path);
    let (_stays, _lines) = server.stream(&path);
    server.wait_for("abacus_sse_clients_total", 2.0);
    left.shutdown(Shutdown::Both).unwrap();
    server.wait_for("abacus_sse_clients_total", 1.0);

    server.wait_for("abacus_sse_keys_tracked", 1.0);
}

#[test]
fn http2_works_without_tls_on_the_same_port() {
    use http_body_util::{BodyExt, Empty};
    use hyper_util::rt::{TokioExecutor, TokioIo};

    let server = Server::start(&[]);
    let ns = unique("h2c");
    let runtime = tokio::runtime::Builder::new_current_thread().enable_all().build().unwrap();

    runtime.block_on(async {
        let stream = tokio::net::TcpStream::connect(("127.0.0.1", server.port)).await.unwrap();
        let (client, connection) =
            hyper::client::conn::http2::handshake(TokioExecutor::new(), TokioIo::new(stream)).await.unwrap();
        tokio::spawn(connection);

        let send = |path: String| {
            let request = http::Request::get(format!("http://test{path}")).body(Empty::<bytes::Bytes>::new());
            client.clone().send_request(request.unwrap())
        };

        // The headers have to arrive before there is anything to stream.
        let open = tokio::time::timeout(Duration::from_secs(5), send(format!("/stream/{ns}/key")));
        let mut open = open.await.unwrap().unwrap();
        assert_eq!(open.headers()["content-type"], "text/event-stream");

        // Many requests at once over the one connection.
        let hits = futures_util::future::join_all((0..200).map(|_| send(format!("/hit/{ns}/key")))).await;
        assert!(hits.iter().all(|r| r.as_ref().unwrap().status() == 200));

        let mut events = String::new();
        while !events.contains("{\"value\":200}") {
            let frame = tokio::time::timeout(Duration::from_secs(5), open.frame()).await.unwrap();
            events += std::str::from_utf8(frame.unwrap().unwrap().data_ref().unwrap()).unwrap();
        }

        let want: String = (1..=200).map(|n| format!("data: {{\"value\":{n}}}\n\n")).collect();

        assert_eq!(events, want);
    });
}

#[test]
fn the_thirty_first_request_in_ten_seconds_is_refused() {
    let server = Server::start(&[("RATE_LIMIT_ENABLED", "true"), ("CLIENT_IP_HEADER", "Fly-Client-IP")]);
    let path = format!("/hit/{}/key", unique("limit"));
    let from = |headers: &str| server.send("GET", &path, headers);

    for left in (0..30).rev() {
        let ok = from("X-Forwarded-For: 192.0.2.1, 10.0.0.1\r\n");
        assert_eq!((ok.status, ok.header("ratelimit-remaining").unwrap()), (200, &*left.to_string()));
    }

    let refused = from("X-Forwarded-For: 192.0.2.1\r\n");
    assert_eq!(refused.status, 429);

    let wait: u32 = refused.header("retry-after").unwrap().parse().unwrap();
    assert!((1..=10).contains(&wait));
    assert_eq!(refused.body, format!("{{\"error\":\"Too many requests. Try again in {wait}s\"}}"));
    assert_eq!(from("X-Forwarded-For: 192.0.2.2\r\n").status, 200);
    assert_eq!(from("").status, 200);

    // The configured header wins, so a forged X-Forwarded-For changes nothing.
    for _ in 0..30 {
        from("Fly-Client-IP: 192.0.2.9\r\nX-Forwarded-For: 192.0.2.3\r\n");
    }

    assert_eq!(from("Fly-Client-IP: 192.0.2.9\r\nX-Forwarded-For: 192.0.2.4\r\n").status, 429);

    // The refused requests never reached the counter.
    assert_eq!(server.get(&path.replace("hit", "get")).value(), 62);
}

#[test]
fn a_slow_reader_skips_to_the_newest_value() {
    use http_body_util::{BodyExt, Empty};
    use hyper_util::rt::{TokioExecutor, TokioIo};

    let server = Server::start(&[]);
    let ns = unique("slow");
    let runtime = tokio::runtime::Builder::new_current_thread().enable_all().build().unwrap();
    runtime.block_on(async {
        let connect = async |window: u32| {
            let stream = tokio::net::TcpStream::connect(("127.0.0.1", server.port)).await.unwrap();
            let mut http = hyper::client::conn::http2::Builder::new(TokioExecutor::new());
            http.initial_stream_window_size(window);

            let (client, connection) = http.handshake(TokioIo::new(stream)).await.unwrap();
            tokio::spawn(connection);
            client
        };

        let get = |path: &str| {
            http::Request::get(format!("http://test/{path}/{ns}/key"))
                .body(Empty::<bytes::Bytes>::new())
                .unwrap()
        };

        // Room for about five events until the client reads some.
        let mut slow = connect(100).await.send_request(get("stream")).await.unwrap();
        let hits = connect(65535).await;

        for _ in 0..25 {
            let all = (0..100).map(|_| hits.clone().send_request(get("hit")));
            for hit in futures_util::future::join_all(all).await {
                assert_eq!(hit.unwrap().status(), 200);
            }
        }

        let mut events = String::new();
        while !events.contains("{\"value\":2500}") {
            let frame = tokio::time::timeout(Duration::from_secs(5), slow.frame()).await.unwrap();
            events += std::str::from_utf8(frame.unwrap().unwrap().data_ref().unwrap()).unwrap();
        }

        let seen: Vec<i64> = events
            .split_terminator("\n\n")
            .map(|e| e.strip_prefix("data: {\"value\":").unwrap().strip_suffix('}').unwrap().parse().unwrap())
            .collect();
        assert!(seen.len() < 2500, "nothing was skipped");
        assert!(seen.is_sorted());
    });

    assert!(server.metric("abacus_sse_message_drops_total") > 0.0);
}

/// A TCP proxy in front of Redis that can stall or refuse.
struct Proxy {
    port: String,
    mode: Arc<AtomicU8>,
}

const PASS: u8 = 0;
const STALL: u8 = 1;
const CUT: u8 = 2;

impl Proxy {
    fn start() -> Proxy {
        let listener = TcpListener::bind("127.0.0.1:0").unwrap();
        let port = listener.local_addr().unwrap().port().to_string();
        let mode = Arc::new(AtomicU8::new(PASS));
        let shared = mode.clone();

        thread::spawn(move || {
            for client in listener.incoming() {
                let client = client.unwrap();

                if shared.load(SeqCst) == CUT {
                    continue;
                }

                let server = TcpStream::connect(redis_addr()).unwrap();
                let pairs = [(client.try_clone(), server.try_clone()), (Ok(server), Ok(client))];
                for (from, to) in pairs.map(|(a, b)| (a.unwrap(), b.unwrap())) {
                    let mode = shared.clone();
                    from.set_read_timeout(Some(Duration::from_millis(5))).unwrap();

                    thread::spawn(move || copy(from, to, &mode));
                }
            }
        });

        Proxy { port, mode }
    }
}

fn copy(mut from: TcpStream, mut to: TcpStream, mode: &AtomicU8) {
    let mut buffer = [0; 65536];

    loop {
        match mode.load(SeqCst) {
            STALL => {
                thread::sleep(Duration::from_millis(2));
                continue;
            }
            CUT => break,
            _ => {}
        }

        match from.read(&mut buffer) {
            Ok(0) => break,
            Ok(n) => _ = to.write_all(&buffer[..n]),
            Err(e) if e.kind() == std::io::ErrorKind::WouldBlock => {}
            Err(_) => break,
        }
    }

    let _ = from.shutdown(Shutdown::Both);
    let _ = to.shutdown(Shutdown::Both);
}

#[test]
fn redis_trouble_fails_fast_and_heals() {
    let proxy = Proxy::start();
    let server = Server::start(&[("REDIS_HOST", "127.0.0.1"), ("REDIS_PORT", &proxy.port)]);
    let ns = unique("redis");
    let path = format!("/hit/{ns}/key");
    assert_eq!(server.get(&path).value(), 1);

    for trouble in [STALL, CUT] {
        proxy.mode.store(trouble, SeqCst);
        thread::sleep(Duration::from_millis(50));

        for _ in 0..3 {
            let start = Instant::now();
            let answer = server.get(&path);
            assert_eq!(answer.status, 500);
            assert_eq!(answer.body, "{\"error\":\"Failed to get data. Try again later.\"}");
            assert!(start.elapsed() < Duration::from_secs(2), "took {:?}", start.elapsed());

            assert_eq!(server.get("/healthcheck").status, 200);
        }

        proxy.mode.store(PASS, SeqCst);

        let deadline = Instant::now() + Duration::from_secs(3);

        while server.get(&path).status != 200 {
            assert!(Instant::now() < deadline, "did not reconnect");
            thread::sleep(Duration::from_millis(20));
        }
    }

    // Never counts a request twice: at most the 10 or so sent above.
    let first = server.get(&path).value();

    assert_eq!(server.get(&path).value(), first + 1);
}

#[test]
fn stopping_ends_streams_and_saves_stats() {
    let mut server = Server::start(&[("REDIS_DB", "9")]);
    let ns = unique("stop");
    let total = || -> i64 {
        let mut c = TcpStream::connect(redis_addr()).unwrap();
        write!(c, "SELECT 9\r\nGET stats:Total\r\n").unwrap();
        let mut lines = BufReader::new(c).lines().map(|l| l.unwrap());
        assert_eq!(lines.next().unwrap(), "+OK");
        if lines.next().unwrap() == "$-1" { 0 } else { lines.next().unwrap().parse().unwrap() }
    };
    let before = total();
    let (_c, mut lines) = server.stream(&format!("/stream/{ns}/key"));

    for n in 1..=7 {
        assert_eq!(server.get(&format!("/hit/{ns}/key")).value(), n);
        assert_eq!(lines.next().unwrap(), format!("data: {{\"value\":{n}}}"));
    }

    let (code, took) = server.stop();
    assert_eq!(code, Some(0));
    assert!(took < Duration::from_secs(2), "stopping took {took:?}");
    assert_eq!(lines.next(), None);

    assert_eq!(total() - before, 8);
}

//! Load driver. Reports the server's own CPU time per request, which stays
//! meaningful on a busy machine where latency and throughput don't.
//!
//!   load ADDR PID SCENARIO RATE SECONDS CONNECTIONS CONCURRENCY [STREAMS]
//!
//! RATE 0 sends as fast as CONCURRENCY allows. Otherwise requests leave on a
//! fixed schedule and latency counts from when each one was due, so a stall
//! shows up in every request it delayed. All traffic is HTTP/2 without TLS,
//! like the Fly proxy's. Only for local servers.

use std::sync::Arc;
use std::sync::atomic::{AtomicU64, Ordering::Relaxed};
use std::time::{Duration, Instant};

use bytes::Bytes;
use http_body::Body as _;
use hyper::body::Incoming;
use hyper::client::conn::http2::{self, SendRequest};
use hyper_util::rt::{TokioExecutor, TokioIo};
use tokio::net::TcpStream;

type Empty = http_body_util::Empty<Bytes>;

/// User and system CPU seconds, and resident megabytes.
fn usage(pid: &str) -> (f64, f64, f64) {
    let stat = std::fs::read_to_string(format!("/proc/{pid}/stat")).expect("the server is running");
    let fields: Vec<&str> = stat.rsplit_once(')').unwrap().1.split_whitespace().collect();
    let ticks = |i: usize| fields[i].parse::<f64>().unwrap() / 100.0;

    (ticks(11), ticks(12), fields[21].parse::<f64>().unwrap() * 4096.0 / 1e6)
}

/// A cheap, repeatable random number for request `n`.
fn mix(n: u64) -> u64 {
    let mut x = n.wrapping_mul(0x9e37_79b9_7f4a_7c15);
    x = (x ^ (x >> 30)).wrapping_mul(0xbf58_476d_1ce4_e5b9);

    x ^ (x >> 27)
}

fn path(scenario: &str, n: u64) -> (String, String) {
    let r = mix(n);
    let ip = |clients: u64| format!("10.{}.{}.7", r % clients / 256, r % clients % 256);
    let key = r >> 32;

    match scenario {
        "hit-hot" | "streams" => ("/hit/load/hot".into(), ip(60000)),
        "hit" => (format!("/hit/load/k{}", key % 20000), ip(60000)),
        "get" => (format!("/get/load/k{}", key % 20000), ip(60000)),
        "badge" => (format!("/get/load/k{}/shield?text=visits&style=flat", key % 500), ip(60000)),
        "flood" => ("/hit/load/hot".into(), ip(4)),
        // Roughly what production sees: mostly hits, some reads of missing
        // keys, and a few heavy clients being turned away.
        "production" => match r % 100 {
            0..22 => (format!("/hit/load/k{}", key % 2000), ip(4)),
            22..75 => (format!("/hit/load/k{}", key % 2000), ip(60000)),
            75..85 => (format!("/get/load/k{}", key % 2000), ip(60000)),
            85..98 => (format!("/get/load/missing{}", key % 5000), ip(60000)),
            _ => (format!("/hit/load/k{}/shield", key % 200), ip(60000)),
        },
        other => panic!("unknown scenario {other}"),
    }
}

async fn drain(mut body: Incoming) -> bool {
    while let Some(frame) = std::future::poll_fn(|cx| std::pin::Pin::new(&mut body).poll_frame(cx)).await {
        if frame.is_err() {
            return false;
        }
    }

    true
}

async fn connect(addr: &str) -> SendRequest<Empty> {
    let stream = TcpStream::connect(addr).await.expect("the server accepts connections");
    stream.set_nodelay(true).unwrap();

    let (send, connection) = http2::handshake(TokioExecutor::new(), TokioIo::new(stream)).await.unwrap();
    tokio::spawn(connection);

    send
}

#[derive(Default)]
struct Totals {
    statuses: [AtomicU64; 6],
    failed: AtomicU64,
    late: AtomicU64,
}

async fn send(
    to: &SendRequest<Empty>,
    addr: &str,
    scenario: &str,
    n: u64,
    due: Instant,
    totals: &Totals,
) -> u32 {
    let (path, ip) = path(scenario, n);
    let request = http::Request::get(format!("http://{addr}{path}")).header("x-forwarded-for", ip);
    let request = request.body(Empty::new()).unwrap();
    let mut to = to.clone();
    let sent = async {
        to.ready().await.ok()?;

        let response = to.send_request(request).await.ok()?;
        let status = response.status().as_u16();

        drain(response.into_body()).await.then_some(status)
    };
    match tokio::time::timeout(Duration::from_secs(10), sent).await {
        Ok(Some(status)) => _ = totals.statuses[status as usize / 100].fetch_add(1, Relaxed),
        _ => _ = totals.failed.fetch_add(1, Relaxed),
    }

    due.elapsed().as_micros() as u32
}

#[tokio::main(worker_threads = 3)]
async fn main() {
    let args: Vec<String> = std::env::args().skip(1).collect();
    let [addr, pid, scenario, rate, seconds, connections, concurrency] = &args[..7] else { unreachable!() };
    assert!(addr.starts_with("127.0.0.1:"), "only for local servers");
    let streams: usize = args.get(7).map_or(0, |s| s.parse().unwrap());
    let rate: f64 = rate.parse().unwrap();
    let length = Duration::from_secs_f64(seconds.parse().unwrap());
    let concurrency: u64 = concurrency.parse().unwrap();

    let mut pool = Vec::new();
    for _ in 0..connections.parse::<usize>().unwrap() {
        pool.push(connect(addr).await);
    }
    let frames = Arc::new(AtomicU64::new(0));
    let mut stream_pool = Vec::new();
    for i in 0..streams {
        if i % 200 == 0 {
            stream_pool.push(connect(addr).await);
        }

        let request = http::Request::get(format!("http://{addr}/stream/load/hot"))
            .header("x-forwarded-for", format!("10.9.{}.{}", i / 250, i % 250))
            .body(Empty::new())
            .unwrap();
        let to = stream_pool.last_mut().unwrap();
        to.ready().await.unwrap();

        let mut body = to.send_request(request).await.unwrap().into_body();
        assert!(!body.is_end_stream());

        let frames = frames.clone();

        tokio::spawn(async move {
            while let Some(Ok(frame)) =
                std::future::poll_fn(|cx| std::pin::Pin::new(&mut body).poll_frame(cx)).await
            {
                // Several events can share one HTTP/2 frame.
                let events = frame.data_ref().map_or(0, |d| d.windows(2).filter(|w| w == b"\n\n").count());
                frames.fetch_add(events as u64, Relaxed);
            }
        });
    }
    tokio::time::sleep(Duration::from_millis(300)).await;

    let totals = Arc::new(Totals::default());
    let next = Arc::new(AtomicU64::new(0));
    frames.store(0, Relaxed);
    let before = usage(pid);
    let start = Instant::now();
    let mut workers = Vec::new();
    for worker in 0..concurrency {
        let to = pool[worker as usize % pool.len()].clone();
        let (addr, scenario, totals, next) = (addr.clone(), scenario.clone(), totals.clone(), next.clone());

        workers.push(tokio::spawn(async move {
            let mut took = Vec::new();
            loop {
                let n = next.fetch_add(1, Relaxed);
                let mut due = Instant::now();

                if rate > 0.0 {
                    let at = start + Duration::from_secs_f64(n as f64 / rate);
                    if at > due {
                        tokio::time::sleep_until(at.into()).await;
                    } else if due - at > Duration::from_millis(20) {
                        totals.late.fetch_add(1, Relaxed);
                    }

                    due = at;
                }

                if due >= start + length {
                    return took;
                }

                took.push(send(&to, &addr, &scenario, n, due, &totals).await);
            }
        }));
    }
    let mut took = Vec::new();
    for worker in workers {
        took.extend(worker.await.unwrap());
    }
    let wall = start.elapsed().as_secs_f64();
    let after = usage(pid);
    took.sort_unstable();
    let n = took.len() as f64;
    let at = |q: f64| took[((n * q) as usize).min(took.len() - 1)] as f64 / 1000.0;
    let (user, system) = (after.0 - before.0, after.1 - before.1);
    let status = |i: usize| totals.statuses[i].load(Relaxed);
    println!(
        "{{\"scenario\":\"{scenario}\",\"requests\":{n},\"rps\":{:.0},\"cpu_us\":{:.2},\"user_us\":{:.2},\"sys_us\":{:.2},\
         \"cores\":{:.4},\"rss_mb\":{:.1},\"p50\":{:.2},\"p99\":{:.2},\"p999\":{:.2},\"max\":{:.2},\"s2xx\":{},\"s4xx\":{},\
         \"s5xx\":{},\"failed\":{},\"late\":{},\"frames\":{}}}",
        n / wall,
        (user + system) * 1e6 / n,
        user * 1e6 / n,
        system * 1e6 / n,
        (user + system) / wall,
        after.2,
        at(0.5),
        at(0.99),
        at(0.999),
        at(1.0),
        status(2),
        status(4),
        status(5),
        totals.failed.load(Relaxed),
        totals.late.load(Relaxed),
        frames.load(Relaxed),
    );
}

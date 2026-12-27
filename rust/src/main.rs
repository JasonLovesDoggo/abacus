//! Abacus, a hit counter. A drop-in replacement for the Go server.
//!
//! Everything but log writing runs on one thread. Requests spend their time
//! waiting on Redis, and a single thread means no locks, no cross-core wakeups
//! and one Redis connection that batches whatever arrives together.

mod badge;
mod cache;
mod gofmt;
mod limiter;
mod log;
mod metrics;
mod redis;
mod routes;
mod server;
mod sse;
mod truetype;

use std::cell::Cell;
use std::future::Future;
use std::net::SocketAddr;
use std::panic::AssertUnwindSafe;
use std::rc::Rc;
use std::str::FromStr;
use std::time::{Duration, Instant, SystemTime, UNIX_EPOCH};

use futures_util::FutureExt;
use http::{HeaderName, Request, Response, StatusCode};
use hyper::body::Incoming;
use hyper::service::service_fn;
use hyper_util::rt::TokioIo;
use hyper_util::server::conn::auto;
use tokio::net::TcpListener;
use tokio::sync::watch;

use metrics::Route;
use server::Body;

#[global_allocator]
static ALLOCATOR: mimalloc::MiMalloc = mimalloc::MiMalloc;

pub const VERSION: &str = env!("CARGO_PKG_VERSION");
/// Counters expire 24 weeks after they were last hit or read.
const TTL_SECONDS: u64 = 24 * 7 * 24 * 3600;
const DRAIN: Duration = Duration::from_secs(5);

pub struct App {
    redis: Rc<redis::Client>,
    cache: cache::Cache,
    hub: Rc<sse::Hub>,
    limiter: limiter::Limiter,
    badges: badge::Badges,
    metrics: metrics::Metrics,
    log: log::Log,
    stats: Stats,
    start: Instant,
    shard: String,
    ttl: String,
    rate_limit: bool,
    client_ip_header: Option<HeaderName>,
}

/// Requests per route since the last save to Redis.
#[derive(Default)]
struct Stats {
    pending: [Cell<i64>; metrics::ROUTES.len()],
    seen: [Cell<bool>; metrics::ROUTES.len()],
}

impl Stats {
    fn record(&self, route: Route) {
        self.pending[route as usize].set(self.pending[route as usize].get() + 1);
        self.seen[route as usize].set(true);
    }

    fn seen(&self) -> usize {
        self.seen.iter().filter(|s| s.get()).count()
    }

    async fn save(&self, app: &App) {
        let counts = self.pending.each_ref().map(|c| c.replace(0));
        let total: i64 = counts.iter().sum();
        if total == 0 {
            return;
        }

        let mut rows = vec![("stats:Total".to_string(), total.to_string())];
        for (route, n) in counts.iter().enumerate().filter(|(_, n)| **n > 0) {
            rows.push((format!("stats:{}", server::stats_name(route)), n.to_string()));
        }

        let commands: Vec<[&[u8]; 3]> =
            rows.iter().map(|(name, n)| [&b"INCRBY"[..], name.as_bytes(), n.as_bytes()]).collect();
        let commands: Vec<&[&[u8]]> = commands.iter().map(|c| &c[..]).collect();
        if app.redis.pipeline(&commands).await.is_err() {
            for (pending, n) in self.pending.iter().zip(counts) {
                pending.set(pending.get() + n);
            }
        }
    }
}

fn env(name: &str, default: &str) -> String {
    std::env::var(name).ok().filter(|v| !v.is_empty()).unwrap_or_else(|| default.to_string())
}

fn is_true(name: &str) -> bool {
    env(name, "").eq_ignore_ascii_case("true")
}

/// Loads .env without overriding variables that are already set.
fn load_dotenv() {
    let Ok(text) = std::fs::read_to_string(".env") else {
        return;
    };

    for line in text.lines().map(str::trim).filter(|l| !l.starts_with('#')) {
        let line = line.strip_prefix("export ").unwrap_or(line);
        if let Some((name, value)) = line.split_once('=') {
            let (name, value) = (name.trim(), value.trim());
            let quoted = ['"', '\''].iter().find_map(|q| value.strip_prefix(*q)?.strip_suffix(*q));
            let value = quoted.unwrap_or_else(|| value.split(" #").next().unwrap_or("").trim());

            if std::env::var_os(name).is_none() {
                // SAFETY: called first thing in main, before any other thread.
                unsafe { std::env::set_var(name, value) };
            }
        }
    }
}

/// Go duration syntax, as far as GET_CACHE_TTL needs it: "250ms", "1s", "0".
fn parse_duration(s: &str) -> Option<Duration> {
    if s == "0" {
        return Some(Duration::ZERO);
    }

    let unit = s.find(|c: char| c.is_ascii_alphabetic() || c == 'µ')?;
    let scale = match &s[unit..] {
        "ns" => 1e-9,
        "us" | "µs" => 1e-6,
        "ms" => 1e-3,
        "s" => 1.0,
        "m" => 60.0,
        "h" => 3600.0,
        _ => return None,
    };

    Duration::try_from_secs_f64((s[..unit].parse::<f64>().ok()? * scale).max(0.0)).ok()
}

/// ":8080" means every address, IPv6 and IPv4.
async fn listen(addr: &str) -> std::io::Result<TcpListener> {
    match addr.strip_prefix(':') {
        Some(port) => match TcpListener::bind(format!("[::]:{port}")).await {
            Ok(listener) => Ok(listener),
            Err(_) => TcpListener::bind(format!("0.0.0.0:{port}")).await,
        },
        None => TcpListener::bind(addr).await,
    }
}

fn init_sentry() -> Option<sentry::ClientInitGuard> {
    if env("SENTRY_ENABLED", "").eq_ignore_ascii_case("false") || is_true("TESTING") {
        return None;
    }

    let dsn = env(
        "SENTRY_DSN",
        "https://76e82ebd5a8b301511aa8a518f1baf36@o4505315141025792.ingest.us.sentry.io/4511403097194496",
    );
    let options = sentry::ClientOptions {
        dsn: sentry::types::Dsn::from_str(&dsn).ok(),
        release: Some(format!("abacus@{VERSION}").into()),
        environment: Some(env("SENTRY_ENV", "production").into()),
        ..Default::default()
    };

    // The panic integration is on by default, and panics are all we report.
    Some(sentry::init(options))
}

fn main() {
    load_dotenv();

    let _sentry = init_sentry();
    let (log, log_thread) = log::Log::new();
    let runtime = tokio::runtime::Builder::new_current_thread().enable_all().build().expect("tokio starts");
    let result = tokio::task::LocalSet::new().block_on(&runtime, run(log));

    // Every task holding the log is gone once the runtime is, which lets the
    // writer thread finish what it was given.
    drop(runtime);

    let _ = log_thread.join();

    if let Err(e) = result {
        eprintln!("fatal: {e}");
        std::process::exit(1);
    }
}

async fn run(log: log::Log) -> std::io::Result<()> {
    const ADJECTIVES: [&str; 16] = [
        "amber", "brisk", "calm", "daring", "eager", "fuzzy", "gentle", "hardy", "icy", "jolly", "keen",
        "livid", "mellow", "nimble", "quiet", "rusty",
    ];
    const ANIMALS: [&str; 16] = [
        "badger", "crab", "dingo", "egret", "ferret", "gecko", "heron", "ibis", "jackal", "koala", "lemur",
        "marmot", "newt", "otter", "puffin", "scarab",
    ];

    let [a, b] = server::random::<2>();
    let db: i64 = env("REDIS_DB", "0").parse().unwrap_or(0);
    if !(0..=16).contains(&db) {
        return Err(std::io::Error::other(format!("REDIS_DB must be between 0 and 16, not {db}")));
    }

    let addr = format!("{}:{}", env("REDIS_HOST", "127.0.0.1"), env("REDIS_PORT", "6379"));
    log.line(&format!("redis: {addr}, db {db}"));

    let app = Rc::new(App {
        redis: Rc::new(redis::Client::new(
            redis::Config {
                addr,
                username: env("REDIS_USERNAME", ""),
                password: env("REDIS_PASSWORD", ""),
                db,
            },
            TTL_SECONDS,
        )),
        cache: cache::Cache::new(
            parse_duration(&env("GET_CACHE_TTL", "250ms")).unwrap_or(Duration::from_millis(250)),
        ),
        hub: Rc::default(),
        limiter: limiter::Limiter::default(),
        badges: badge::Badges::default(),
        metrics: metrics::Metrics::new(),
        log,
        stats: Stats::default(),
        start: Instant::now(),
        shard: format!("{}-{}", ADJECTIVES[a as usize % 16], ANIMALS[b as usize % 16]),
        ttl: TTL_SECONDS.to_string(),
        rate_limit: env("RATE_LIMIT_ENABLED", "") == "true",
        client_ip_header: env("CLIENT_IP_HEADER", "").parse().ok(),
    });

    let public = listen(&format!(":{}", env("PORT", "8080"))).await?;
    let private = listen(&env("METRICS_ADDR", ":9091")).await?;

    // Not the requested ports, which may be 0 to have one picked.
    let (port, metrics_port) = (public.local_addr()?.port(), private.local_addr()?.port());
    let mut interrupt = tokio::signal::unix::signal(tokio::signal::unix::SignalKind::interrupt())?;
    let mut terminate = tokio::signal::unix::signal(tokio::signal::unix::SignalKind::terminate())?;

    tokio::task::spawn_local(app.redis.clone().run(app.clone()));
    tokio::task::spawn_local(housekeeping(app.clone()));

    let (stop, stopping) = watch::channel(());
    tokio::task::spawn_local(serve(private, app.clone(), stopping.clone(), async |app, _, req| {
        Ok(match req.uri().path() {
            "/metrics" => Response::builder()
                .header("content-type", "text/plain; version=0.0.4; charset=utf-8")
                .body(Body::Full(Some(app.metrics.render(&app).into())))
                .expect("static response parts are valid"),
            _ => status(StatusCode::NOT_FOUND),
        })
    }));

    app.log.line(&format!("listening on port {port}, metrics on port {metrics_port}"));

    let accepting = tokio::task::spawn_local(serve(public, app.clone(), stopping, async |app, peer, req| {
        server::handle(app, peer.ip().to_canonical(), req).await
    }));

    tokio::select! {
        _ = interrupt.recv() => {}
        _ = terminate.recv() => {}
    }
    app.log.line("shutting down");

    // Stop accepting, end the streams, and let requests in progress finish.
    let _ = stop.send(());
    let _ = accepting.await;
    app.hub.close_all();

    if tokio::time::timeout(DRAIN, stop.closed()).await.is_err() {
        app.log.line("some connections did not close in time");
    }

    app.stats.save(&app).await;
    app.log.line("stopped");
    app.log.flush();

    Ok(())
}

fn status(code: StatusCode) -> Response<Body> {
    let mut r = Response::new(Body::Full(None));
    *r.status_mut() = code;
    r
}

async fn housekeeping(app: Rc<App>) {
    let mut tick = tokio::time::interval(Duration::from_millis(50));
    tick.set_missed_tick_behavior(tokio::time::MissedTickBehavior::Delay);

    for n in 1u64.. {
        tick.tick().await;
        app.log.flush();

        if n % 20 == 0 {
            let app = app.clone();
            tokio::task::spawn_local(async move { app.stats.save(&app).await });
        }

        if n % 100 == 0 {
            app.cache.sweep();
            let now = SystemTime::now().duration_since(UNIX_EPOCH).unwrap_or_default().as_secs();

            app.limiter.sweep(now as i64);
        }
    }
}

/// Lets hyper spawn its HTTP/2 streams on this thread.
#[derive(Clone)]
struct Local;

impl<F: Future<Output: 'static> + 'static> hyper::rt::Executor<F> for Local {
    fn execute(&self, task: F) {
        tokio::task::spawn_local(task);
    }
}

/// Accepts HTTP/1.1 and HTTP/2 without TLS on one port. Each connection holds
/// a clone of `stopping`, so the sender can tell when the last one is gone.
async fn serve(
    listener: TcpListener,
    app: Rc<App>,
    mut stopping: watch::Receiver<()>,
    handler: impl AsyncFn(
        Rc<App>,
        SocketAddr,
        Request<Incoming>,
    ) -> Result<Response<Body>, std::convert::Infallible>
    + Copy
    + 'static,
) {
    let mut http = auto::Builder::new(Local);
    http.http1().title_case_headers(true);

    // Each stream subscriber holds one HTTP/2 stream open, so leave room.
    http.http2().max_concurrent_streams(1000);

    let http = Rc::new(http);

    loop {
        let (stream, peer) = tokio::select! {
            accepted = listener.accept() => match accepted {
                Ok(accepted) => accepted,
                Err(e) => {
                    // Usually out of file descriptors. Give some time to close.
                    app.log.line(&format!("accept failed: {e}"));
                    tokio::time::sleep(Duration::from_millis(50)).await;

                    continue;
                }
            },
            _ = stopping.changed() => return,
        };
        let _ = stream.set_nodelay(true);
        let (app, http, mut stopping) = (app.clone(), http.clone(), stopping.clone());

        tokio::task::spawn_local(async move {
            let service = service_fn(|req| {
                let app = app.clone();
                async move {
                    // One bad request shouldn't take down its connection. The
                    // panic hook has already told Sentry.
                    let answer = AssertUnwindSafe(handler(app, peer, req)).catch_unwind().await;
                    answer.unwrap_or_else(|_| Ok(status(StatusCode::INTERNAL_SERVER_ERROR)))
                }
            });

            let mut connection = std::pin::pin!(http.serve_connection(TokioIo::new(stream), service));

            tokio::select! {
                _ = connection.as_mut() => return,
                _ = stopping.changed() => connection.as_mut().graceful_shutdown(),
            }

            let _ = connection.await;
        });
    }
}

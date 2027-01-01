//! Prometheus metrics, under the names and labels the dashboards already use.

use std::cell::{Cell, RefCell};
use std::fmt::Write;
use std::time::Duration;

use crate::App;

/// Upper bounds in nanoseconds and as Go prints them: 20 exponential steps
/// from 100µs to 30s.
const BUCKETS: [(u64, &str); 20] = [
    (100_000, "0.0001"),
    (194_209, "0.00019420908392894573"),
    (377_171, "0.0003771716828052028"),
    (732_501, "0.0007325016700153732"),
    (1_422_584, "0.0014225847831010852"),
    (2_762_788, "0.0027627888753731966"),
    (5_365_586, "0.005365586965753107"),
    (10_420_457, "0.010420457293600024"),
    (20_237_474, "0.020237474651107614"),
    (39_303_014, "0.039303014130268696"),
    (76_330_023, "0.07633002369885893"),
    (148_239_839, "0.1482398397883011"),
    (287_895_234, "0.2878952348705963"),
    (559_118_698, "0.5591186983172718"),
    (1_085_859_302, "1.0858593020774192"),
    (2_108_837_403, "2.1088374033217994"),
    (4_095_553_802, "4.0955538025422324"),
    (7_953_937_521, "7.953937521734371"),
    (15_447_269_197, "15.447269197241008"),
    (29_999_999_999, "29.99999999999997"),
];

#[derive(Clone, Default)]
struct Histogram {
    buckets: [u64; BUCKETS.len()],
    count: u64,
    nanos: u64,
}

impl Histogram {
    fn observe(&mut self, d: Duration) {
        let ns = d.as_nanos() as u64;
        if let Some(i) = BUCKETS.iter().position(|(bound, _)| ns <= *bound) {
            self.buckets[i] += 1;
        }

        self.count += 1;

        self.nanos += ns;
    }

    fn write(&self, out: &mut String, name: &str, labels: &str) {
        let mut total = 0;
        for (n, (_, le)) in self.buckets.iter().zip(BUCKETS) {
            total += n;
            let _ = writeln!(out, "{name}_bucket{{{labels},le=\"{le}\"}} {total}");
        }

        let _ = writeln!(out, "{name}_bucket{{{labels},le=\"+Inf\"}} {}", self.count);
        let _ = writeln!(out, "{name}_sum{{{labels}}} {}", self.nanos as f64 / 1e9);
        let _ = writeln!(out, "{name}_count{{{labels}}} {}", self.count);
    }
}

/// Redis command labels.
#[derive(Clone, Copy)]
pub enum Redis {
    Incr,
    Expire,
    GetEx,
    Get,
    Set,
    Del,
    Eval,
    Pipeline,
}

const REDIS: [&str; 8] = ["incrby", "expire", "getex", "get", "set", "del", "eval", "pipeline"];

/// Methods get their own label. Anything else is "OTHER": a method is client
/// input, and one series per made-up method would grow without limit.
const METHODS: [&str; 8] = ["GET", "POST", "HEAD", "OPTIONS", "PUT", "PATCH", "DELETE", "OTHER"];
const CLASSES: [&str; 5] = ["1xx", "2xx", "3xx", "4xx", "5xx"];

/// Route templates, never raw paths, which hold user-made keys.
#[derive(Clone, Copy, PartialEq, Eq, Debug)]
pub enum Route {
    FaviconSvg,
    FaviconIco,
    Healthcheck,
    Docs,
    Stats,
    Get,
    GetShield,
    Hit,
    HitShield,
    Stream,
    Create,
    CreateRandom,
    Info,
    Delete,
    Set,
    Reset,
    Update,
    Unmatched,
}

pub const ROUTES: [&str; 18] = [
    "/favicon.svg",
    "/favicon.ico",
    "/healthcheck",
    "/docs",
    "/stats",
    "/get/:namespace/:key",
    "/get/:namespace/:key/shield",
    "/hit/:namespace/:key",
    "/hit/:namespace/:key/shield",
    "/stream/:namespace/*key",
    "/create/:namespace/*key",
    "/create/",
    "/info/:namespace/*key",
    "/delete/:namespace/*key",
    "/set/:namespace/*key",
    "/reset/:namespace/*key",
    "/update/:namespace/*key",
    "unmatched",
];

const HTTP_SERIES: usize = ROUTES.len() * METHODS.len() * CLASSES.len();

pub struct Metrics {
    http: RefCell<Vec<Option<Box<Histogram>>>>,
    redis: RefCell<[Histogram; REDIS.len()]>,
    redis_errors: [Cell<u64>; REDIS.len()],
}

impl Metrics {
    pub fn new() -> Metrics {
        Metrics {
            http: RefCell::new(vec![None; HTTP_SERIES]),
            redis: RefCell::default(),
            redis_errors: Default::default(),
        }
    }

    pub fn http(&self, method: &str, route: Route, status: u16, took: Duration) {
        let method = METHODS.iter().position(|m| *m == method).unwrap_or(METHODS.len() - 1);
        let class = (status as usize / 100).clamp(1, 5) - 1;
        let series = (route as usize * METHODS.len() + method) * CLASSES.len() + class;

        self.http.borrow_mut()[series].get_or_insert_default().observe(took);
    }

    pub fn redis(&self, kind: Redis, took: Duration, failed: bool) {
        self.redis.borrow_mut()[kind as usize].observe(took);

        if failed {
            let errors = &self.redis_errors[kind as usize];
            errors.set(errors.get() + 1);
        }
    }

    pub fn render(&self, app: &App) -> String {
        let mut out = String::with_capacity(64 * 1024);
        let name = "abacus_http_request_duration_seconds";
        let _ = writeln!(out, "# TYPE {name} histogram");

        for (i, series) in self.http.borrow().iter().enumerate() {
            if let Some(h) = series {
                let class = CLASSES[i % CLASSES.len()];
                let method = METHODS[i / CLASSES.len() % METHODS.len()];
                let route = ROUTES[i / CLASSES.len() / METHODS.len()];

                h.write(&mut out, name, &format!("method=\"{method}\",route=\"{route}\",status=\"{class}\""));
            }
        }

        let name = "abacus_redis_cmd_duration_seconds";
        let _ = writeln!(out, "# TYPE {name} histogram");

        for (h, cmd) in self.redis.borrow().iter().zip(REDIS).filter(|(h, _)| h.count > 0) {
            h.write(&mut out, name, &format!("cmd=\"{cmd}\",pool=\"main\""));
        }

        let _ = writeln!(out, "# TYPE abacus_redis_cmd_errors_total counter");

        for (n, cmd) in self.redis_errors.iter().zip(REDIS).filter(|(n, _)| n.get() > 0) {
            let _ = writeln!(out, "abacus_redis_cmd_errors_total{{cmd=\"{cmd}\",pool=\"main\"}} {}", n.get());
        }

        let mut single = |name: &str, kind: &str, value: f64| {
            let _ = writeln!(out, "# TYPE {name} {kind}\n{name} {value}");
        };

        single("abacus_sse_clients_total", "gauge", app.hub.clients() as f64);
        single("abacus_sse_keys_tracked", "gauge", app.hub.keys() as f64);
        single("abacus_sse_message_queue_depth", "gauge", 0.0);
        single("abacus_sse_client_drops_total", "counter", 0.0);
        single("abacus_sse_message_drops_total", "counter", app.hub.skipped() as f64);
        single("abacus_get_cache_hits_total", "counter", app.cache.hits.get() as f64);
        single("abacus_get_cache_misses_total", "counter", app.cache.misses.get() as f64);
        single("abacus_get_cache_evicted_total", "counter", app.cache.evicted.get() as f64);
        single("abacus_get_cache_size", "gauge", app.cache.len() as f64);
        single("abacus_stats_paths_tracked", "gauge", app.stats.seen() as f64);

        let tasks = tokio::runtime::Handle::current().metrics().num_alive_tasks();
        single("abacus_tasks", "gauge", tasks as f64);

        let _ = writeln!(
            out,
            "# TYPE abacus_redis_pool_total_conns gauge\nabacus_redis_pool_total_conns{{pool=\"main\"}} {}",
            app.redis.connected.get() as u8
        );
        process(&mut out);

        out
    }
}

/// The standard process_* metrics, from /proc.
fn process(out: &mut String) {
    let Ok(stat) = std::fs::read_to_string("/proc/self/stat") else {
        return;
    };

    // Fields after the parenthesised name, which may itself contain spaces.
    let fields: Vec<f64> = match stat.rsplit_once(')') {
        Some((_, rest)) => rest.split_whitespace().map(|f| f.parse().unwrap_or(0.0)).collect(),
        None => return,
    };

    let field = |n: usize| fields.get(n - 3).copied().unwrap_or(0.0);

    // SAFETY: sysconf has no preconditions.
    let (ticks, page) =
        unsafe { (libc::sysconf(libc::_SC_CLK_TCK) as f64, libc::sysconf(libc::_SC_PAGESIZE) as f64) };
    let boot = std::fs::read_to_string("/proc/stat")
        .ok()
        .and_then(|s| s.lines().find_map(|l| l.strip_prefix("btime ")?.parse::<f64>().ok()))
        .unwrap_or(0.0);
    let fds = std::fs::read_dir("/proc/self/fd").map(|d| d.count()).unwrap_or(0);

    for (name, kind, value) in [
        ("process_cpu_seconds_total", "counter", (field(14) + field(15)) / ticks),
        ("process_resident_memory_bytes", "gauge", field(24) * page),
        ("process_virtual_memory_bytes", "gauge", field(23)),
        ("process_start_time_seconds", "gauge", boot + field(22) / ticks),
        ("process_open_fds", "gauge", fds as f64),
    ] {
        let _ = writeln!(out, "# TYPE {name} {kind}\n{name} {value}");
    }
}

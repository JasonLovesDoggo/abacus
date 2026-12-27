//! Request handling.

// Handlers return early with a finished response as the error.
#![allow(clippy::result_large_err)]

use std::borrow::Cow;
use std::convert::Infallible;
use std::net::IpAddr;
use std::pin::Pin;
use std::rc::Rc;
use std::task::{Context, Poll};
use std::time::{Duration, Instant, SystemTime, UNIX_EPOCH};

use bytes::Bytes;
use http::header::{self, HeaderName, HeaderValue};
use http::{HeaderMap, Request, Response, StatusCode, Version};
use http_body::{Frame, SizeHint};
use hyper::body::Incoming;

use crate::badge::Params;
use crate::cache::Counter;
use crate::gofmt;
use crate::limiter::LIMIT;
use crate::log::Access;
use crate::metrics::{ROUTES, Redis as Command, Route};
use crate::redis::Value;
use crate::routes::{Match, encode_path, find, percent_decode, query};
use crate::sse::Subscription;
use crate::{App, VERSION};

const DOCS: &str = "https://jasoncameron.dev/abacus/";
const JSON: HeaderValue = HeaderValue::from_static("application/json; charset=utf-8");
const SVG: HeaderValue = HeaderValue::from_static("image/svg+xml");
const HTML: HeaderValue = HeaderValue::from_static("text/html; charset=utf-8");
const EVENT_STREAM: HeaderValue = HeaderValue::from_static("text/event-stream");

const GET_FAILED: &str = "Failed to get data. Try again later.";
const SET_FAILED: &str = "Failed to set data. Try again later.";
const NO_KEY: &str = "Key does not exist, please use a different key.";

pub enum Body {
    Full(Option<Bytes>),
    Stream(Stream),
}

pub struct Stream {
    subscription: Subscription,
    app: Rc<App>,
    start: Instant,
    ip: IpAddr,
    target: String,
}

/// Gin logs a stream when it ends, so its line carries how long it was open.
impl Drop for Stream {
    fn drop(&mut self) {
        self.app.log.access(&Access {
            status: 200,
            latency: self.start.elapsed(),
            ip: self.ip,
            method: "GET",
            path: &self.target,
        });
    }
}

impl http_body::Body for Body {
    type Data = Bytes;
    type Error = Infallible;

    fn poll_frame(self: Pin<&mut Self>, cx: &mut Context) -> Poll<Option<Result<Frame<Bytes>, Infallible>>> {
        match self.get_mut() {
            Body::Full(bytes) => Poll::Ready(bytes.take().map(|b| Ok(Frame::data(b)))),
            Body::Stream(s) => s.subscription.poll_next(cx).map(|f| f.map(|b| Ok(Frame::data(b)))),
        }
    }

    fn is_end_stream(&self) -> bool {
        matches!(self, Body::Full(None))
    }

    fn size_hint(&self) -> SizeHint {
        match self {
            Body::Full(bytes) => SizeHint::with_exact(bytes.as_ref().map_or(0, |b| b.len() as u64)),
            Body::Stream(_) => SizeHint::default(),
        }
    }
}

type Reply = Response<Body>;

fn reply(status: StatusCode, content_type: HeaderValue, body: impl Into<Bytes>) -> Reply {
    let mut r = Response::new(Body::Full(Some(body.into())));
    *r.status_mut() = status;
    r.headers_mut().insert(header::CONTENT_TYPE, content_type);

    r
}

fn empty(status: StatusCode) -> Reply {
    let mut r = Response::new(Body::Full(None));
    *r.status_mut() = status;
    r
}

fn error(status: StatusCode, message: &str) -> Reply {
    let mut body = Vec::with_capacity(message.len() + 16);
    body.extend_from_slice(b"{\"error\":");
    gofmt::json_string(&mut body, message);
    body.push(b'}');

    reply(status, JSON, body)
}

fn bad_request(message: &str) -> Reply {
    error(StatusCode::BAD_REQUEST, message)
}

fn internal(message: &str) -> Reply {
    error(StatusCode::INTERNAL_SERVER_ERROR, message)
}

/// `{"value":N}`, or a JSONP call when ?callback= is given.
fn value(count: i64, callback: Option<Cow<str>>) -> Reply {
    let mut n = itoa::Buffer::new();
    let n = n.format(count);

    match callback.filter(|c| !c.is_empty()) {
        None => reply(StatusCode::OK, JSON, [b"{\"value\":", n.as_bytes(), b"}"].concat()),
        Some(callback) => reply(
            StatusCode::OK,
            HeaderValue::from_static("application/javascript; charset=utf-8"),
            format!("{}({{\"value\":{n}}});", gofmt::js_escape(&callback)),
        ),
    }
}

/// Like Go's http.Redirect: a small HTML body, but only for GET and HEAD.
fn redirect(method: &str, status: StatusCode, to: &str) -> Reply {
    let mut r = match method {
        "GET" => {
            let href = to.replace('&', "&amp;").replace('\'', "&#39;").replace('"', "&#34;");
            let href = href.replace('<', "&lt;").replace('>', "&gt;");
            let text = status.canonical_reason().unwrap_or_default();

            reply(status, HTML, format!("<a href=\"{href}\">{text}</a>.\n\n"))
        }
        "HEAD" => reply(status, HTML, ""),
        _ => empty(status),
    };

    if let Ok(location) = HeaderValue::from_str(to) {
        r.headers_mut().insert(header::LOCATION, location);
    }

    r
}

struct Call<'a> {
    app: &'a Rc<App>,
    headers: &'a HeaderMap,
    path: &'a str,
    query: &'a str,
    namespace: &'a str,
    key: &'a str,
}

pub async fn handle(app: Rc<App>, peer: IpAddr, req: Request<Incoming>) -> Result<Reply, Infallible> {
    let start = Instant::now();
    let (parts, body) = req.into_parts();
    drop(body);

    let method = parts.method.as_str();
    let raw_query = parts.uri.query().unwrap_or("");
    let Some(path) = percent_decode(parts.uri.path(), false) else {
        return Ok(reply(
            StatusCode::BAD_REQUEST,
            HeaderValue::from_static("text/plain; charset=utf-8"),
            "400 Bad Request",
        ));
    };

    let (route, namespace, key) = match find(method, &path) {
        Match::Route(route, namespace, key) => (route, namespace, key),
        // Gin answers these before any middleware: no log, metrics or CORS.
        Match::Redirect(to) => {
            let mut to = encode_path(&to);

            if let Some(q) = parts.uri.query() {
                to = format!("{to}?{q}");
            }

            let status =
                if method == "GET" { StatusCode::MOVED_PERMANENTLY } else { StatusCode::TEMPORARY_REDIRECT };

            return Ok(redirect(method, status, &to));
        }
        Match::None => (Route::Unmatched, "", ""),
    };

    let ip = client_ip(&app, &parts.headers).unwrap_or(peer);
    let cross_origin = is_cross_origin(&parts.headers, parts.uri.authority().map(|a| a.as_str()));
    let call = Call { app: &app, headers: &parts.headers, path: &path, query: raw_query, namespace, key };

    let mut response = if cross_origin && method == "OPTIONS" {
        preflight()
    } else {
        match route {
            Route::Unmatched => redirect(method, StatusCode::PERMANENT_REDIRECT, DOCS),
            Route::FaviconSvg => favicon(method, "image/svg+xml", include_bytes!("../../assets/favicon.svg")),
            Route::FaviconIco => {
                favicon(method, "image/vnd.microsoft.icon", include_bytes!("../../assets/favicon.ico"))
            }
            _ => {
                app.stats.record(route);
                call.limited(route, ip, start, parts.version).await
            }
        }
    };

    if cross_origin && method != "OPTIONS" {
        response.headers_mut().insert(header::ACCESS_CONTROL_ALLOW_ORIGIN, HeaderValue::from_static("*"));
    }

    if !matches!(response.body(), Body::Stream(_)) {
        let latency = start.elapsed();
        let status = response.status().as_u16();

        // Health checks would swamp the histogram, and a stream's length
        // isn't a latency.
        if !matches!(route, Route::Healthcheck | Route::Stream) {
            app.metrics.http(method, route, status, latency);
        }

        app.log.access(&Access { status, latency, ip, method, path: &call.target() });
    }

    Ok(response)
}

/// The client's address as gin finds it: the first X-Forwarded-For entry if
/// the whole header is valid, then X-Real-Ip. With CLIENT_IP_HEADER set, that
/// header comes first; Fly sets Fly-Client-IP itself, so clients can't fake it.
fn client_ip(app: &App, headers: &HeaderMap) -> Option<IpAddr> {
    let parse = |v: &str| v.trim().parse::<IpAddr>().ok();

    if let Some(name) = &app.client_ip_header
        && let Some(ip) = headers.get(name).and_then(|v| parse(v.to_str().ok()?))
    {
        return Some(ip);
    }

    const FORWARDED: HeaderName = HeaderName::from_static("x-forwarded-for");
    const REAL: HeaderName = HeaderName::from_static("x-real-ip");
    [FORWARDED, REAL].iter().find_map(|name| {
        let mut first = None;

        for value in headers.get_all(name) {
            for item in value.to_str().ok()?.split(',') {
                let ip = parse(item)?;
                first.get_or_insert(ip);
            }
        }

        first
    })
}

fn is_cross_origin(headers: &HeaderMap, authority: Option<&str>) -> bool {
    let Some(origin) = headers.get(header::ORIGIN).filter(|o| !o.is_empty()) else {
        return false;
    };
    let host = authority.or_else(|| headers.get(header::HOST)?.to_str().ok()).unwrap_or("");
    let origin = origin.to_str().unwrap_or("");
    let bare = origin.strip_prefix("http://").or_else(|| origin.strip_prefix("https://"));

    bare != Some(host)
}

fn preflight() -> Reply {
    let mut r = empty(StatusCode::NO_CONTENT);
    let h = r.headers_mut();
    h.insert(
        header::ACCESS_CONTROL_ALLOW_HEADERS,
        HeaderValue::from_static("Origin,Content-Length,Content-Type,Authorization"),
    );
    h.insert(
        header::ACCESS_CONTROL_ALLOW_METHODS,
        HeaderValue::from_static("GET,POST,PUT,PATCH,DELETE,HEAD,OPTIONS"),
    );
    h.insert(header::ACCESS_CONTROL_ALLOW_ORIGIN, HeaderValue::from_static("*"));
    h.insert(header::ACCESS_CONTROL_MAX_AGE, HeaderValue::from_static("43200"));

    r
}

fn favicon(method: &str, content_type: &'static str, data: &'static [u8]) -> Reply {
    let mut r = reply(StatusCode::OK, HeaderValue::from_static(content_type), data);

    if method == "HEAD" {
        r.headers_mut().insert(header::CONTENT_LENGTH, data.len().into());
        *r.body_mut() = Body::Full(None);
    }

    r
}

fn from_origin_or_referer(value: Option<&HeaderValue>, header: &str, token: &str) -> Result<String, Reply> {
    let value = value.map(|v| String::from_utf8_lossy(v.as_bytes())).unwrap_or_default();
    if value.is_empty() {
        return Err(bad_request(&format!("{header} header is required if {token} is used")));
    }

    let scheme = value.starts_with("http://") || value.starts_with("https://");
    if !scheme || value.contains([' ', '\t', '\n', '\r', '<', '>', '"', '\'', '\\', '%', '{', '}']) {
        return Err(bad_request(&format!("Invalid {header} header format")));
    }

    let mut value = value.into_owned();
    let mut end = value.len().min(64);
    while !value.is_char_boundary(end) {
        end -= 1;
    }

    value.truncate(end);

    Ok(value)
}

fn validate(what: &str, s: &str) -> Result<(), Reply> {
    if s.len() < 3 || s.len() > 64 {
        return Err(bad_request(&format!(
            "Invalid {what}: length must be between 3 and 64 characters inclusive"
        )));
    }

    if !s.bytes().all(|b| b.is_ascii_alphanumeric() || b"_-.".contains(&b)) {
        return Err(bad_request(&format!(
            "Invalid {what}: must match the pattern ^[A-Za-z0-9_\\-.]{{3,64}}$"
        )));
    }

    Ok(())
}

impl Call<'_> {
    fn param(&self, name: &str) -> Option<Cow<'_, str>> {
        query(self.query, name)
    }

    /// The path and query, for the access log.
    fn target(&self) -> Cow<'_, str> {
        if self.query.is_empty() { self.path.into() } else { format!("{}?{}", self.path, self.query).into() }
    }

    /// The namespace and key from the path. A lone key lands in "default".
    fn names(&self) -> Result<(&str, &str), Reply> {
        let key = self.key.trim_matches('/');
        if key.contains('/') {
            return Err(error(
                StatusCode::NOT_FOUND,
                "Route not found. Use /create/:namespace/:key or /hit/:key instead.",
            ));
        }

        let (namespace, key) =
            if key.is_empty() { ("default", self.namespace) } else { (self.namespace, key) };

        // Gin's handlers return without writing here, which sends a bare 200.
        if namespace.is_empty() || key.is_empty() {
            return Err(empty(StatusCode::OK));
        }

        Ok((namespace, key))
    }

    /// Resolves :HOST: and :PATH:.
    fn resolve<'b>(&self, name: &'b str) -> Result<Cow<'b, str>, Reply> {
        match name.trim_matches('/') {
            ":HOST:" => {
                from_origin_or_referer(self.headers.get(header::ORIGIN), "Origin", ":HOST:").map(Cow::Owned)
            }
            ":PATH:" => {
                from_origin_or_referer(self.headers.get(header::REFERER), "Referer", ":PATH:").map(Cow::Owned)
            }
            name => Ok(Cow::Borrowed(name)),
        }
    }

    /// The counter's Redis key, `K:namespace:key`.
    fn db_key(&self, check: bool) -> Result<Bytes, Reply> {
        let (namespace, key) = self.names()?;
        let (namespace, key) = (self.resolve(namespace)?, self.resolve(key)?);

        if check {
            validate("namespace", &namespace)?;
            validate("key", &key)?;
        }

        let mut out = Vec::with_capacity(3 + namespace.len() + key.len());
        for part in ["K:", &namespace, ":", &key] {
            out.extend_from_slice(part.as_bytes());
        }

        Ok(out.into())
    }

    /// Applies the rate limit, then runs the route.
    async fn limited(&self, route: Route, ip: IpAddr, start: Instant, version: Version) -> Reply {
        if !self.app.rate_limit {
            return self.run(route, ip, start, version).await;
        }

        let now = SystemTime::now().duration_since(UNIX_EPOCH).unwrap_or_default().as_secs() as i64;
        let decision = self.app.limiter.check(ip, now);
        let mut r = if decision.limited {
            let wait = (decision.reset - now).max(1);
            let mut r =
                error(StatusCode::TOO_MANY_REQUESTS, &format!("Too many requests. Try again in {wait}s"));
            r.headers_mut().insert(header::RETRY_AFTER, wait.into());

            r
        } else {
            self.run(route, ip, start, version).await
        };

        const POLICY: HeaderName = HeaderName::from_static("ratelimit-policy");
        const REMAINING: HeaderName = HeaderName::from_static("ratelimit-remaining");
        const RESET: HeaderName = HeaderName::from_static("ratelimit-reset");
        debug_assert!(decision.remaining <= LIMIT);

        let h = r.headers_mut();
        h.insert(POLICY, HeaderValue::from_static("30;w=10"));
        h.insert(REMAINING, decision.remaining.into());
        h.insert(RESET, decision.reset.into());

        r
    }

    async fn run(&self, route: Route, ip: IpAddr, start: Instant, version: Version) -> Reply {
        let result = match route {
            Route::Hit => self.hit().await,
            Route::Get => self.get().await,
            Route::HitShield => self.hit_shield().await,
            Route::GetShield => self.get_shield().await,
            Route::Stream => return self.stream(ip, start, version).await.unwrap_or_else(|r| r),
            Route::Create => self.create().await,
            Route::CreateRandom => {
                let (namespace, key) = (random_name(), random_name());
                Call { namespace: &namespace, key: &key, ..*self }.create().await
            }
            Route::Info => self.info().await,
            Route::Stats => self.stats().await,
            Route::Docs => Ok(redirect("GET", StatusCode::PERMANENT_REDIRECT, DOCS)),
            Route::Healthcheck => {
                let uptime = gofmt::duration(self.app.start.elapsed());
                Ok(reply(StatusCode::OK, JSON, format!("{{\"status\":\"ok\",\"uptime\":\"{uptime}\"}}")))
            }
            Route::Delete | Route::Set | Route::Reset | Route::Update => self.owner(route).await,
            Route::FaviconSvg | Route::FaviconIco | Route::Unmatched => Ok(empty(StatusCode::NOT_FOUND)),
        };

        result.unwrap_or_else(|r| r)
    }

    async fn hit(&self) -> Result<Reply, Reply> {
        let count = self.app.redis.hit(&self.db_key(true)?).await.map_err(|_| internal(GET_FAILED))?;
        Ok(value(count, self.param("callback")))
    }

    async fn counter(&self) -> Result<Counter, Reply> {
        let key = self.db_key(true)?;
        match self.app.cache.get(&key, &self.app.redis, &self.app.ttl).await {
            Ok(Counter::Missing) => Err(error(StatusCode::NOT_FOUND, "Key not found")),
            Ok(counter) => Ok(counter),
            Err(_) => Err(internal(GET_FAILED)),
        }
    }

    async fn get(&self) -> Result<Reply, Reply> {
        let count = match self.counter().await? {
            Counter::Value(n) => n,
            _ => 0,
        };

        Ok(value(count, self.param("callback")))
    }

    fn badge(&self, count: i64) -> Result<Reply, String> {
        let p = ["bgcolor", "textcolor", "text", "style", "fontsize", "font"].map(|name| self.param(name));
        let params = Params {
            bgcolor: p[0].as_deref(),
            textcolor: p[1].as_deref(),
            text: p[2].as_deref(),
            style: p[3].as_deref(),
            fontsize: p[4].as_deref(),
            font: p[5].as_deref(),
        };

        Ok(reply(StatusCode::OK, SVG, self.app.badges.render(&params, count)?))
    }

    async fn hit_shield(&self) -> Result<Reply, Reply> {
        let count = self.app.redis.hit(&self.db_key(true)?).await.map_err(|_| internal(GET_FAILED))?;
        let mut r = self.badge(count).map_err(|message| {
            // The key really is "error:" in the Go server.
            let mut body = b"{\"error:\":".to_vec();
            gofmt::json_string(&mut body, &message);
            body.push(b'}');
            reply(StatusCode::INTERNAL_SERVER_ERROR, JSON, body)
        })?;

        // GitHub's image proxy caches badges unless told not to.
        r.headers_mut().insert(
            header::CACHE_CONTROL,
            HeaderValue::from_static("max-age=0, no-cache, no-store, must-revalidate"),
        );

        Ok(r)
    }

    async fn get_shield(&self) -> Result<Reply, Reply> {
        match self.counter().await? {
            Counter::Value(n) => self.badge(n).map_err(|_| internal("Failed to get SVG data.")),
            _ => Err(internal("Failed to get data. Invalid data format.")),
        }
    }

    async fn stream(&self, ip: IpAddr, start: Instant, version: Version) -> Result<Reply, Reply> {
        let as_stream = |mut r: Reply| {
            let h = r.headers_mut();
            h.insert(header::CONTENT_TYPE, EVENT_STREAM);
            h.insert(header::CACHE_CONTROL, HeaderValue::from_static("no-cache"));
            h.insert(HeaderName::from_static("x-accel-buffering"), HeaderValue::from_static("no"));

            if version < Version::HTTP_2 {
                h.insert(header::CONNECTION, HeaderValue::from_static("keep-alive"));
            }

            r
        };

        let key = self.db_key(true).map_err(|mut r| {
            if r.status() == StatusCode::OK {
                *r.status_mut() = StatusCode::BAD_REQUEST;
            }

            as_stream(r)
        })?;

        // Subscribe before reading, so no update can fall between the two.
        let subscription = self.app.hub.subscribe(key.clone());
        match self.app.redis.call(Command::Get, &[b"GET", &key]).await {
            Ok(v) => {
                if let Some(n) = gofmt::atoi(v.text()) {
                    subscription.start_with(n);
                }
            }
            Err(_) => self.app.log.line("stream: could not read the starting value"),
        }

        let stream =
            Stream { subscription, app: self.app.clone(), start, ip, target: self.target().into_owned() };

        Ok(as_stream(Response::new(Body::Stream(stream))))
    }

    async fn create(&self) -> Result<Reply, Reply> {
        let db_key = self.db_key(true)?;
        let initial = match self.param("initializer") {
            None => 0,
            Some(v) => gofmt::atoi(&v).ok_or_else(|| bad_request("initializer must be a number"))?,
        };

        const SCRIPT: &[u8] =
            b"if redis.call('SET', KEYS[1], ARGV[1], 'NX', 'EX', ARGV[2]) == false then return 0 end \
            redis.call('SET', KEYS[2], ARGV[3]) return 1";

        let admin_key = uuid_v4();
        let created = self
            .app
            .redis
            .call(
                Command::Eval,
                &[
                    b"EVAL",
                    SCRIPT,
                    b"2",
                    &db_key,
                    &admin_name(&db_key),
                    initial.to_string().as_bytes(),
                    self.app.ttl.as_bytes(),
                    admin_key.as_bytes(),
                ],
            )
            .await
            .map_err(|_| internal("Failed to create. Try again later."))?;
        if created == Value::Int(0) {
            return Err(error(StatusCode::CONFLICT, "Key already exists, please use a different key."));
        }

        self.app.hub.publish(&db_key, initial);

        let (namespace, key) = self.names()?;
        let mut body = format!("{{\"admin_key\":\"{admin_key}\",\"key\":").into_bytes();
        gofmt::json_string(&mut body, key);
        body.extend_from_slice(b",\"namespace\":");
        gofmt::json_string(&mut body, namespace);
        body.extend_from_slice(format!(",\"value\":{initial}}}").as_bytes());

        Ok(reply(StatusCode::CREATED, JSON, body))
    }

    async fn info(&self) -> Result<Reply, Reply> {
        let key = self.db_key(false)?;
        let admin = admin_name(&key);
        let replies = self
            .app
            .redis
            .pipeline(&[&[b"GET", &key], &[b"EXISTS", &admin], &[b"TTL", &key]])
            .await
            .map_err(|_| internal(GET_FAILED))?;
        let [count, admin_exists, ttl] = &replies[..] else {
            return Err(internal(GET_FAILED));
        };
        let (Value::Int(admin_exists), Value::Int(ttl)) = (admin_exists, ttl) else {
            return Err(internal(GET_FAILED));
        };
        if matches!(count, Value::Error(_)) {
            return Err(internal(GET_FAILED));
        }

        let exists = *ttl != -2;
        let count = if exists { gofmt::atoi(count.text()).unwrap_or(0) } else { -1 };

        // -1 (no expiry) and -2 (no key) come out as nanoseconds in Go.
        let (seconds, text) = match ttl {
            t if *t < 0 => (format!("{t}e-09"), format!("{t}ns")),
            t => (t.to_string(), gofmt::duration(Duration::from_secs(*t as u64))),
        };

        let mut body = format!(
            "{{\"exists\":{exists},\"expires_in\":{seconds},\"expires_str\":\"{text}\",\"full_key\":"
        )
        .into_bytes();
        gofmt::json_string(&mut body, &String::from_utf8_lossy(&key));
        body.extend_from_slice(
            format!(",\"is_genuine\":{},\"value\":{count}}}", *admin_exists == 0).as_bytes(),
        );

        Ok(reply(StatusCode::OK, JSON, body))
    }

    async fn stats(&self) -> Result<Reply, Reply> {
        let failed = || internal("Failed to get stats. Try again later.");
        let replies = self
            .app
            .redis
            .pipeline(&[
                &[b"INFO"],
                &[b"GET", b"stats:Total"],
                &[b"GET", b"stats:hit"],
                &[b"GET", b"stats:get"],
                &[b"GET", b"stats:create"],
            ])
            .await
            .map_err(|_| failed())?;
        if replies.iter().any(|r| matches!(r, Value::Error(_))) {
            return Err(failed());
        }
        let info = replies[0].text();
        let field = |name: &str| {
            let line = info.lines().find_map(|l| l.strip_prefix(name)?.strip_prefix(':'));
            line.unwrap_or("").trim().to_string()
        };
        let [total, hit, get, create] =
            [1, 2, 3, 4].map(|i: usize| gofmt::atoi(replies[i].text()).unwrap_or(0));
        let mut body = format!(
            "{{\"commands\":{{\"create\":{create},\"get\":{get},\"hit\":{hit},\"total\":{total}}},\
             \"db_uptime\":\"{}\",\"db_version\":\"{}\",\"expired_keys__since_restart\":\"{}\",\
             \"key_misses__since_restart\":\"{}\",\"shard\":",
            field("uptime_in_seconds"),
            field("redis_version"),
            field("expired_keys"),
            field("keyspace_misses"),
        )
        .into_bytes();
        gofmt::json_string(&mut body, &self.app.shard);

        let uptime = gofmt::duration(self.app.start.elapsed());

        // 60 hits per key, the average over the first 6 million requests.
        let keys = create + hit / 60;
        body.extend_from_slice(
            format!(",\"total_keys\":{keys},\"uptime\":\"{uptime}\",\"version\":\"{VERSION}\"}}").as_bytes(),
        );

        Ok(reply(StatusCode::OK, JSON, body))
    }

    /// Checks the admin token, then runs /delete, /set, /reset or /update.
    async fn owner(&self, route: Route) -> Result<Reply, Reply> {
        let bearer =
            self.headers.get(header::AUTHORIZATION).and_then(|v| v.to_str().ok()?.strip_prefix("Bearer "));
        let token = match bearer {
            Some(t) => Cow::Borrowed(t),
            None => self.param("token").filter(|t| !t.is_empty()).ok_or_else(|| {
                bad_request(
                    "Token is required, please provide a token in the format of a Bearer token header or \
                     ?token=ADMIN_TOKEN",
                )
            })?,
        };

        let key = self.db_key(false).map_err(|mut r| {
            if r.status() == StatusCode::OK {
                *r.status_mut() = StatusCode::BAD_REQUEST;
            }

            r
        })?;

        let admin = admin_name(&key);
        match self.app.redis.call(Command::Get, &[b"GET", &admin]).await {
            Ok(Value::Bytes(want)) if same(&want, token.as_bytes()) => {}
            Ok(Value::Bytes(_)) => return Err(error(StatusCode::UNAUTHORIZED, "token is invalid")),
            Ok(_) => {
                return Err(bad_request(
                    "This entry is genuine and does not have an admin key. You cannot delete it. If you wanted \
                     to delete it, you should have created it with the /create endpoint.",
                ));
            }
            Err(_) => return Err(internal("Failed to verify token. Try again later.")),
        }

        let number = |not_a_number: &str| {
            let raw = self.param("value").filter(|v| !v.is_empty()).ok_or_else(|| {
                bad_request("value is required, please provide a number in the fmt of ?value=NEW_VALUE")
            })?;

            gofmt::atoi(&raw).ok_or_else(|| bad_request(not_a_number))
        };

        match route {
            Route::Delete => {
                let _ = self.app.redis.call(Command::Del, &[b"DEL", &key, &admin]).await;
                self.app.hub.close(&key);

                let mut body = b"{\"message\":".to_vec();
                gofmt::json_string(&mut body, &format!("Deleted key: {}", String::from_utf8_lossy(&key)));
                body.extend_from_slice(b",\"status\":\"ok\"}");

                Ok(reply(StatusCode::OK, JSON, body))
            }
            Route::Update => {
                let by = number("value must be a number, this means no floats.")?;
                if by == 0 {
                    return Err(bad_request(
                        "changing value by 0 does nothing, please provide a non-zero value in the fmt of \
                         ?value=NEW_VALUE",
                    ));
                }

                let key = self.db_key(true)?;
                const SCRIPT: &[u8] = b"if redis.call('EXISTS', KEYS[1]) == 0 then return nil end \
                    return redis.call('INCRBY', KEYS[1], ARGV[1])";

                let by = by.to_string();
                let args: [&[u8]; 5] = [b"EVAL", SCRIPT, b"1", &key, by.as_bytes()];
                match self.app.redis.call(Command::Eval, &args).await {
                    Ok(Value::Int(n)) => {
                        self.app.hub.publish(&key, n);
                        Ok(value(n, None))
                    }
                    Ok(_) => Err(error(
                        StatusCode::CONFLICT,
                        "Key does not exist, please first create it using /create.",
                    )),
                    Err(_) => Err(internal(SET_FAILED)),
                }
            }
            _ => {
                let to = if route == Route::Set { number("value must be a number")? } else { 0 };
                let key = self.db_key(true)?;
                let text = to.to_string();
                let args: [&[u8]; 6] = [b"SET", &key, text.as_bytes(), b"EX", self.app.ttl.as_bytes(), b"XX"];
                match self.app.redis.call(Command::Set, &args).await {
                    Ok(Value::Nil) => Err(error(StatusCode::CONFLICT, NO_KEY)),
                    Ok(_) => {
                        self.app.hub.publish(&key, to);
                        Ok(value(to, None))
                    }
                    Err(_) => Err(internal(SET_FAILED)),
                }
            }
        }
    }
}

/// `K:namespace:key` to `A:namespace:key`.
fn admin_name(key: &[u8]) -> Vec<u8> {
    [b"A:", &key[2..]].concat()
}

/// Compares tokens without stopping at the first difference.
fn same(a: &[u8], b: &[u8]) -> bool {
    a.len() == b.len() && a.iter().zip(b).fold(0, |diff, (x, y)| diff | (x ^ y)) == 0
}

pub fn random<const N: usize>() -> [u8; N] {
    let mut bytes = [0; N];
    getrandom::fill(&mut bytes).expect("the OS random source works");

    bytes
}

fn random_name() -> String {
    const CHARS: &[u8; 64] = b"abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_";
    random::<16>().iter().map(|b| CHARS[*b as usize % 64] as char).collect()
}

fn uuid_v4() -> String {
    let mut b = random::<16>();
    b[6] = b[6] & 0x0f | 0x40;
    b[8] = b[8] & 0x3f | 0x80;

    let hex: String = b.iter().map(|b| format!("{b:02x}")).collect();

    format!("{}-{}-{}-{}-{}", &hex[..8], &hex[8..12], &hex[12..16], &hex[16..20], &hex[20..])
}

/// The first path segment, which is what the stats:* counters are named after.
pub fn stats_name(route: usize) -> &'static str {
    ROUTES[route].trim_start_matches('/').split('/').next().unwrap_or("")
}

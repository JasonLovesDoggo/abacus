//! A small Redis client: one connection, pipelined.
//!
//! Every command issued while the loop is busy goes out in the next write, so
//! under load many requests share one syscall in each direction. Hits on the
//! same key within a write are merged into one INCRBY, and each caller still
//! gets its own distinct value.

use std::cell::{Cell, RefCell};
use std::collections::VecDeque;
use std::rc::Rc;
use std::time::Duration;

use ahash::AHashMap;
use bytes::{Buf, Bytes, BytesMut};
use tokio::io::{AsyncReadExt, AsyncWriteExt};
use tokio::net::TcpStream;
use tokio::sync::{Notify, oneshot};
use tokio::time::Instant;

use crate::App;
use crate::metrics::Redis as Command;

/// The Go client gives up on a reply after 500 ms and sends the command again,
/// which can count a hit twice. Wait about as long in total, but send it once.
const REPLY_TIMEOUT: Duration = Duration::from_millis(1500);
const CONNECT_TIMEOUT: Duration = Duration::from_millis(1200);
/// Commands waiting to be written. Past this, new ones fail at once.
const MAX_QUEUED: usize = 50_000;

#[derive(Debug, Clone, PartialEq)]
pub enum Value {
    Nil,
    Int(i64),
    Bytes(Bytes),
    Error(Bytes),
    Array(Vec<Value>),
}

impl Value {
    pub fn text(&self) -> &str {
        match self {
            Value::Bytes(b) => std::str::from_utf8(b).unwrap_or(""),
            _ => "",
        }
    }
}

/// The command may or may not have run.
#[derive(Debug, Clone, Copy)]
pub struct Failed;

type Reply<T> = oneshot::Sender<Result<T, Failed>>;

enum Waiter {
    One(Reply<Value>),
    /// Collects one reply per command, then answers once.
    Many(usize, Vec<Value>, Reply<Vec<Value>>),
    /// Callers sharing one INCRBY, in arrival order, and the key to retry.
    Hits(Bytes, Vec<Reply<i64>>),
    Ignore,
}

/// Hits on one key that will share an INCRBY.
struct Hits {
    key: Bytes,
    waiters: Vec<Reply<i64>>,
    at: Instant,
}

struct InFlight {
    at: Instant,
    kind: Command,
    waiter: Waiter,
}

pub struct Config {
    pub addr: String,
    pub username: String,
    pub password: String,
    pub db: i64,
}

pub struct Client {
    ttl: String,
    config: Config,
    out: RefCell<BytesMut>,
    in_flight: RefCell<VecDeque<InFlight>>,
    /// Hits waiting for the next write.
    hits: RefCell<Vec<Hits>>,
    hit_index: RefCell<AHashMap<Bytes, usize>>,
    wake: Notify,
    pub connected: Cell<bool>,
}

pub fn command(out: &mut BytesMut, args: &[&[u8]]) {
    let mut n = itoa::Buffer::new();
    out.extend_from_slice(b"*");
    out.extend_from_slice(n.format(args.len()).as_bytes());
    out.extend_from_slice(b"\r\n");

    for arg in args {
        out.extend_from_slice(b"$");
        out.extend_from_slice(n.format(arg.len()).as_bytes());
        out.extend_from_slice(b"\r\n");
        out.extend_from_slice(arg);

        out.extend_from_slice(b"\r\n");
    }
}

impl Client {
    pub fn new(config: Config, ttl_seconds: u64) -> Client {
        Client {
            ttl: ttl_seconds.to_string(),
            config,
            out: RefCell::default(),
            in_flight: RefCell::default(),
            hits: RefCell::default(),
            hit_index: RefCell::default(),
            wake: Notify::new(),
            connected: Cell::new(false),
        }
    }

    fn push(&self, kind: Command, waiter: Waiter, args: &[&[u8]]) {
        command(&mut self.out.borrow_mut(), args);
        self.in_flight.borrow_mut().push_back(InFlight { at: Instant::now(), kind, waiter });

        self.wake.notify_one();
    }

    fn full(&self) -> bool {
        self.in_flight.borrow().len() + self.hits.borrow().len() >= MAX_QUEUED
    }

    /// Runs one command. An error reply counts as a failure.
    pub async fn call(&self, kind: Command, args: &[&[u8]]) -> Result<Value, Failed> {
        if self.full() {
            return Err(Failed);
        }

        let (tx, rx) = oneshot::channel();
        self.push(kind, Waiter::One(tx), args);

        match rx.await {
            Ok(Ok(Value::Error(_))) | Err(_) => Err(Failed),
            Ok(reply) => reply,
        }
    }

    /// Runs several commands in one round trip.
    pub async fn pipeline(&self, commands: &[&[&[u8]]]) -> Result<Vec<Value>, Failed> {
        if self.full() || commands.is_empty() {
            return Err(Failed);
        }

        let (tx, rx) = oneshot::channel();

        for args in commands {
            command(&mut self.out.borrow_mut(), args);
        }

        let waiter = Waiter::Many(commands.len(), Vec::with_capacity(commands.len()), tx);
        self.in_flight.borrow_mut().push_back(InFlight {
            at: Instant::now(),
            kind: Command::Pipeline,
            waiter,
        });
        self.wake.notify_one();

        rx.await.unwrap_or(Err(Failed))
    }

    /// Adds one to a counter, refreshes its TTL, and returns its new value.
    pub async fn hit(&self, key: &Bytes) -> Result<i64, Failed> {
        if self.full() {
            return Err(Failed);
        }

        let (tx, rx) = oneshot::channel();

        {
            let mut hits = self.hits.borrow_mut();
            let mut index = self.hit_index.borrow_mut();
            match index.get(key) {
                Some(&i) => hits[i].waiters.push(tx),
                None => {
                    index.insert(key.clone(), hits.len());
                    hits.push(Hits { key: key.clone(), waiters: vec![tx], at: Instant::now() });
                }
            }
        }
        self.wake.notify_one();

        rx.await.unwrap_or(Err(Failed))
    }

    /// Moves waiting hits into the write buffer.
    fn encode_hits(&self) {
        let mut hits = self.hits.borrow_mut();
        if hits.is_empty() {
            return;
        }

        self.hit_index.borrow_mut().clear();

        let mut out = self.out.borrow_mut();
        let mut in_flight = self.in_flight.borrow_mut();
        let mut n = itoa::Buffer::new();
        for Hits { key, waiters, at } in hits.drain(..) {
            command(&mut out, &[b"INCRBY", &key, n.format(waiters.len()).as_bytes()]);
            in_flight.push_back(InFlight {
                at,
                kind: Command::Incr,
                waiter: Waiter::Hits(key.clone(), waiters),
            });
            command(&mut out, &[b"EXPIRE", &key, self.ttl.as_bytes()]);
            in_flight.push_back(InFlight { at, kind: Command::Expire, waiter: Waiter::Ignore });
        }
    }

    /// Fails everything queued. A dropped sender reads as `Failed`.
    fn fail_all(&self, app: &App) {
        self.out.borrow_mut().clear();
        self.hit_index.borrow_mut().clear();
        self.hits.borrow_mut().clear();

        for f in self.in_flight.borrow_mut().drain(..) {
            app.metrics.redis(f.kind, f.at.elapsed(), true);
        }
    }

    /// Owns the connection for the life of the process.
    pub async fn run(self: Rc<Self>, app: Rc<App>) {
        let mut backoff = 8;
        let mut was_down = false;
        loop {
            match tokio::time::timeout(CONNECT_TIMEOUT, self.connect()).await {
                Ok(Ok((stream, leftover))) => {
                    if was_down {
                        app.log.line("redis: reconnected");
                    }

                    (backoff, was_down) = (8, false);
                    self.connected.set(true);

                    // Time spent connecting doesn't count as a slow reply.
                    let now = Instant::now();
                    self.in_flight.borrow_mut().iter_mut().for_each(|f| f.at = now);
                    self.hits.borrow_mut().iter_mut().for_each(|h| h.at = now);

                    let error = self.serve(stream, leftover, &app).await;
                    self.connected.set(false);

                    app.log.line(&format!("redis: connection lost: {error}"));
                }
                Ok(Err(error)) if !was_down => app.log.line(&format!("redis: cannot connect: {error}")),
                Err(_) if !was_down => app.log.line("redis: cannot connect: timed out"),
                _ => {}
            }

            if !self.connected.get() {
                was_down = true;
            }

            self.fail_all(&app);
            tokio::time::sleep(Duration::from_millis(backoff)).await;

            backoff = (backoff * 2).min(100);
        }
    }

    /// Dials, authenticates and selects the database.
    async fn connect(&self) -> std::io::Result<(TcpStream, BytesMut)> {
        let mut stream = TcpStream::connect(&self.config.addr).await?;
        stream.set_nodelay(true)?;

        let mut hello = BytesMut::new();
        let mut expected = 1;
        let (user, password) = (self.config.username.as_bytes(), self.config.password.as_bytes());
        if !password.is_empty() {
            expected += 1;

            if user.is_empty() {
                command(&mut hello, &[b"AUTH", password]);
            } else {
                command(&mut hello, &[b"AUTH", user, password]);
            }
        }

        command(&mut hello, &[b"SELECT", self.config.db.to_string().as_bytes()]);
        stream.write_all(&hello).await?;

        let mut input = BytesMut::new();

        while expected > 0 {
            match parse(&mut input) {
                Ok(Some(Value::Error(e))) => {
                    return Err(std::io::Error::other(String::from_utf8_lossy(&e).into_owned()));
                }
                Ok(Some(_)) => expected -= 1,
                Ok(None) => {
                    if stream.read_buf(&mut input).await? == 0 {
                        return Err(std::io::ErrorKind::UnexpectedEof.into());
                    }
                }
                Err(e) => return Err(std::io::Error::other(e)),
            }
        }

        Ok((stream, input))
    }

    async fn serve(&self, mut stream: TcpStream, mut input: BytesMut, app: &App) -> std::io::Error {
        let (mut reader, mut writer) = stream.split();
        let mut writing = BytesMut::new();
        let mut watchdog = tokio::time::interval(REPLY_TIMEOUT / 12);

        loop {
            if !writing.has_remaining() {
                self.encode_hits();
                std::mem::swap(&mut writing, &mut *self.out.borrow_mut());
            }

            tokio::select! {
                read = reader.read_buf(&mut input) => match read {
                    Ok(0) => return std::io::ErrorKind::UnexpectedEof.into(),
                    Ok(_) => loop {
                        match parse(&mut input) {
                            Ok(Some(value)) => self.answer(value, app),
                            Ok(None) => break,
                            Err(e) => return std::io::Error::other(e),
                        }
                    },
                    Err(e) => return e,
                },
                wrote = writer.write_buf(&mut writing), if writing.has_remaining() => {
                    if let Err(e) = wrote {
                        return e;
                    }
                }
                () = self.wake.notified(), if !writing.has_remaining() => {}
                _ = watchdog.tick() => {
                    let oldest = self.in_flight.borrow().front().map(|f| f.at);
                    if oldest.is_some_and(|at| at.elapsed() > REPLY_TIMEOUT) {
                        return std::io::ErrorKind::TimedOut.into();
                    }
                }
            }
        }
    }

    fn answer(&self, value: Value, app: &App) {
        let mut in_flight = self.in_flight.borrow_mut();
        if let Some(InFlight { waiter: Waiter::Many(left, values, _), .. }) = in_flight.front_mut() {
            *left -= 1;

            if *left > 0 {
                values.push(value);
                return;
            }
        }

        let Some(InFlight { at, kind, waiter }) = in_flight.pop_front() else {
            return;
        };
        drop(in_flight);
        app.metrics.redis(kind, at.elapsed(), matches!(value, Value::Error(_)));

        match waiter {
            Waiter::One(tx) => {
                let _ = tx.send(Ok(value));
            }
            Waiter::Many(_, mut values, tx) => {
                values.push(value);
                let _ = tx.send(Ok(values));
            }
            Waiter::Hits(key, waiters) => match value {
                Value::Int(last) => {
                    let first = last - waiters.len() as i64 + 1;

                    for (i, tx) in waiters.into_iter().enumerate() {
                        let count = first + i as i64;

                        // Published here, not by the request, so subscribers
                        // hear about hits whose client has already left.
                        app.hub.publish(&key, count);
                        let _ = tx.send(Ok(count));
                    }
                }
                // A merged increment can overflow where single ones would
                // not. Nothing was applied, so try them one at a time.
                Value::Error(_) if waiters.len() > 1 => {
                    let mut hits = self.hits.borrow_mut();
                    for tx in waiters {
                        hits.push(Hits { key: key.clone(), waiters: vec![tx], at: Instant::now() });
                    }

                    self.wake.notify_one();
                }
                _ => {}
            },
            Waiter::Ignore => {}
        }
    }
}

/// Takes one complete reply off the front of `input`, if there is one.
fn parse(input: &mut BytesMut) -> Result<Option<Value>, &'static str> {
    let Some(end) = reply_end(input, 0)? else {
        return Ok(None);
    };
    let mut reply = input.split_to(end).freeze();

    Ok(Some(decode(&mut reply)))
}

fn line_end(input: &[u8], from: usize) -> Option<usize> {
    let rest = input.get(from..)?;
    rest.iter().position(|&b| b == b'\n').map(|i| from + i + 1)
}

fn number(line: &[u8]) -> Result<i64, &'static str> {
    std::str::from_utf8(line).ok().and_then(|s| s.trim_end().parse().ok()).ok_or("malformed reply")
}

/// Where the reply starting at `from` ends, or `None` if more is needed.
fn reply_end(input: &[u8], from: usize) -> Result<Option<usize>, &'static str> {
    let Some(line) = line_end(input, from) else {
        return Ok(None);
    };
    let size = || number(&input[from + 1..line]);

    match input[from] {
        b'+' | b'-' | b':' => Ok(Some(line)),
        b'$' => match size()? {
            n if n < 0 => Ok(Some(line)),
            n => {
                let end = line + n as usize + 2;
                Ok((input.len() >= end).then_some(end))
            }
        },
        b'*' => {
            let mut at = line;
            for _ in 0..size()?.max(0) {
                match reply_end(input, at)? {
                    Some(end) => at = end,
                    None => return Ok(None),
                }
            }

            Ok(Some(at))
        }
        _ => Err("malformed reply"),
    }
}

/// Decodes a reply that `reply_end` has already checked.
fn decode(reply: &mut Bytes) -> Value {
    let end = line_end(reply, 0).unwrap_or(reply.len());
    let mut line = reply.split_to(end);
    let kind = line[0];
    line.advance(1);
    line.truncate(line.len() - 2);

    let n = || number(&line).unwrap_or(-1);

    match kind {
        b'+' => Value::Bytes(line),
        b'-' => Value::Error(line),
        b':' => Value::Int(n()),
        b'*' if n() >= 0 => Value::Array((0..n()).map(|_| decode(reply)).collect()),
        b'$' if n() >= 0 => {
            let body = reply.split_to(n() as usize);
            reply.advance(2);

            Value::Bytes(body)
        }
        _ => Value::Nil,
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn replies_parse_at_every_split() {
        let wire = b"+OK\r\n:-42\r\n$-1\r\n$5\r\na\r\nb!\r\n*2\r\n$0\r\n\r\n:7\r\n-ERR no\r\n";
        let bytes = |b: &'static [u8]| Value::Bytes(Bytes::from_static(b));
        let want = vec![
            bytes(b"OK"),
            Value::Int(-42),
            Value::Nil,
            bytes(b"a\r\nb!"),
            Value::Array(vec![bytes(b""), Value::Int(7)]),
            Value::Error(Bytes::from_static(b"ERR no")),
        ];

        for split in 0..=wire.len() {
            let (mut input, mut got) = (BytesMut::new(), Vec::new());
            for part in [&wire[..split], &wire[split..]] {
                input.extend_from_slice(part);

                while let Some(value) = parse(&mut input).unwrap() {
                    got.push(value);
                }
            }

            assert_eq!(got, want, "split at {split}");
        }

        assert!(parse(&mut BytesMut::from(&b"?huh\r\n"[..])).is_err());
    }
}

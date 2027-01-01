//! A short-lived cache in front of /get, with one fetch per key at a time.

use std::cell::{Cell, RefCell};
use std::time::{Duration, Instant};

use ahash::AHashMap;
use bytes::Bytes;
use tokio::sync::oneshot;

use crate::metrics::Redis as Command;
use crate::redis::{Client, Failed, Value};

#[derive(Clone, Copy, Debug, PartialEq)]
pub enum Counter {
    Missing,
    Value(i64),
    NotANumber,
}

enum Entry {
    Ready(Counter, Instant),
    Filling(Vec<oneshot::Sender<Result<Counter, Failed>>>),
}

pub struct Cache {
    ttl: Duration,
    entries: RefCell<AHashMap<Bytes, Entry>>,
    pub hits: Cell<u64>,
    pub misses: Cell<u64>,
    pub evicted: Cell<u64>,
}

/// Clears a fill that never finished because its request was dropped. The
/// waiters' channels close and one of them takes over.
struct Fill<'a>(&'a Cache, &'a Bytes);

impl Drop for Fill<'_> {
    fn drop(&mut self) {
        let mut entries = self.0.entries.borrow_mut();
        if matches!(entries.get(self.1), Some(Entry::Filling(_))) {
            entries.remove(self.1);
        }
    }
}

fn bump(counter: &Cell<u64>) {
    counter.set(counter.get() + 1);
}

impl Cache {
    pub fn new(ttl: Duration) -> Cache {
        Cache {
            ttl,
            entries: RefCell::default(),
            hits: Cell::default(),
            misses: Cell::default(),
            evicted: Cell::default(),
        }
    }

    pub fn len(&self) -> usize {
        self.entries.borrow().len()
    }

    pub async fn get(&self, key: &Bytes, redis: &Client, ttl_seconds: &str) -> Result<Counter, Failed> {
        // Reads through GETEX, so a counter that is still read never expires.
        let fetch = async || {
            bump(&self.misses);

            Ok(match redis.call(Command::GetEx, &[b"GETEX", key, b"EX", ttl_seconds.as_bytes()]).await? {
                Value::Nil => Counter::Missing,
                value => value.text().parse().map_or(Counter::NotANumber, Counter::Value),
            })
        };

        if self.ttl.is_zero() {
            return fetch().await;
        }

        loop {
            let waiting = match self.entries.borrow_mut().get_mut(key) {
                Some(Entry::Ready(value, expires)) if Instant::now() <= *expires => {
                    bump(&self.hits);
                    return Ok(*value);
                }
                Some(Entry::Filling(waiters)) => {
                    let (tx, rx) = oneshot::channel();
                    waiters.push(tx);

                    Some(rx)
                }
                _ => None,
            };

            if let Some(rx) = waiting {
                if let Ok(result) = rx.await {
                    bump(&self.hits);
                    return result;
                }

                continue;
            }

            self.entries.borrow_mut().insert(key.clone(), Entry::Filling(Vec::new()));

            let fill = Fill(self, key);
            let result = fetch().await;
            let done = match result {
                Ok(value) => self
                    .entries
                    .borrow_mut()
                    .insert(key.clone(), Entry::Ready(value, Instant::now() + self.ttl)),
                Err(_) => self.entries.borrow_mut().remove(key),
            };

            drop(fill);

            if let Some(Entry::Filling(waiters)) = done {
                for tx in waiters {
                    let _ = tx.send(result);
                }
            }

            return result;
        }
    }

    /// Drops expired entries, so memory follows the keys in use. The Go server
    /// only does this once it holds GET_CACHE_MAX_ENTRIES.
    pub fn sweep(&self) {
        let now = Instant::now();
        let mut entries = self.entries.borrow_mut();
        let before = entries.len();
        entries.retain(|_, e| match e {
            Entry::Ready(_, expires) => now <= *expires,
            Entry::Filling(_) => true,
        });

        self.evicted.set(self.evicted.get() + (before - entries.len()) as u64);
    }
}

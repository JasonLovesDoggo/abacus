//! 30 requests per 10 seconds per client, kept in memory.
//!
//! The policy is the one the Go server runs as a Lua script in Redis: the
//! window restarts 10 seconds after the last *allowed* request. Keeping it
//! here saves a round trip on every request, including rejected ones. The
//! cost is that each process counts alone, so a client gets a fresh allowance
//! from a new machine during a deploy.

use std::cell::RefCell;
use std::net::IpAddr;

use ahash::AHashMap;

pub const LIMIT: u32 = 30;
pub const WINDOW: i64 = 10;
/// Past this many live clients, unknown ones are let through uncounted.
const MAX_CLIENTS: usize = 200_000;

pub struct Decision {
    pub limited: bool,
    pub remaining: u32,
    /// Unix time at which the client's allowance resets.
    pub reset: i64,
}

#[derive(Default)]
pub struct Limiter {
    clients: RefCell<AHashMap<IpAddr, (i64, u32)>>,
}

impl Limiter {
    pub fn check(&self, ip: IpAddr, now: i64) -> Decision {
        let mut clients = self.clients.borrow_mut();
        if clients.len() >= MAX_CLIENTS && !clients.contains_key(&ip) {
            return Decision { limited: false, remaining: LIMIT, reset: now + WINDOW };
        }
        let (last, hits) = clients.entry(ip).or_insert((now, 0));
        let reset = *last + WINDOW;
        if reset <= now {
            *hits = 0;
        }
        if *hits >= LIMIT {
            return Decision { limited: true, remaining: 0, reset };
        }
        *hits += 1;
        *last = now;
        Decision { limited: false, remaining: LIMIT - *hits, reset }
    }

    /// Forgets clients whose window has passed. Call it every few seconds.
    pub fn sweep(&self, now: i64) {
        let mut clients = self.clients.borrow_mut();
        // Redis expired these after two windows, which showed in the reset
        // header of the next request.
        clients.retain(|_, (last, _)| *last + 2 * WINDOW > now);
        if clients.capacity() > 4 * clients.len().max(1024) {
            clients.shrink_to_fit();
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn window_restarts_after_the_last_allowed_request() {
        let limiter = Limiter::default();
        let ip: IpAddr = "192.0.2.1".parse().unwrap();
        for i in 0..LIMIT {
            let d = limiter.check(ip, 100 + i as i64 / 10);
            assert!(!d.limited);
            assert_eq!(d.remaining, LIMIT - 1 - i);
        }
        // The last allowed request was at 102, so it stays shut until 112.
        assert!(limiter.check(ip, 111).limited);
        assert_eq!(limiter.check(ip, 111).reset, 112);
        assert!(!limiter.check(ip, 112).limited);
        assert!(!limiter.check("192.0.2.2".parse().unwrap(), 111).limited);
    }

    #[test]
    fn idle_clients_are_forgotten() {
        let limiter = Limiter::default();
        for i in 0..1000u32 {
            limiter.check(IpAddr::from(i.to_be_bytes()), 100);
        }
        limiter.sweep(119);
        assert_eq!(limiter.clients.borrow().len(), 1000);
        limiter.sweep(120);
        assert_eq!(limiter.clients.borrow().len(), 0);
    }
}

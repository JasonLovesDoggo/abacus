//! Buffered stdout. Request handling appends to memory; a writer thread does
//! the blocking writes, and a stalled stdout drops lines instead of requests.

use std::cell::{Cell, RefCell};
use std::io::Write;
use std::net::IpAddr;
use std::sync::mpsc::{SyncSender, sync_channel};
use std::time::{Duration, SystemTime, UNIX_EPOCH};

use crate::gofmt;

pub struct Log {
    buffer: RefCell<Vec<u8>>,
    writer: SyncSender<Vec<u8>>,
    /// The current second and its rendered timestamp.
    clock: Cell<(i64, [u8; 19])>,
}

pub struct Access<'a> {
    pub status: u16,
    pub latency: Duration,
    pub ip: IpAddr,
    pub method: &'a str,
    pub path: &'a str,
}

impl Log {
    pub fn new() -> (Log, std::thread::JoinHandle<()>) {
        let (writer, chunks) = sync_channel::<Vec<u8>>(64);
        let thread = std::thread::spawn(move || {
            for chunk in chunks {
                let _ = std::io::stdout().write_all(&chunk);
            }
        });

        let log = Log { buffer: RefCell::default(), writer, clock: Cell::new((i64::MIN, [0; 19])) };

        (log, thread)
    }

    /// Hands buffered lines to the writer thread.
    pub fn flush(&self) {
        let mut buffer = self.buffer.borrow_mut();
        if !buffer.is_empty() {
            let _ = self.writer.try_send(std::mem::take(&mut buffer));
        }
    }

    pub fn line(&self, message: &str) {
        let stamp = self.stamp();
        let mut out = self.buffer.borrow_mut();
        out.extend_from_slice(&stamp);
        out.push(b' ');
        out.extend_from_slice(message.as_bytes());

        out.push(b'\n');
    }

    /// One line per request, in gin's format:
    /// `[GIN] 2026/12/25 - 19:32:01 | 200 |   7.44ms |  127.0.0.1 | GET  "/hit/a/b"`
    pub fn access(&self, a: &Access) {
        let stamp = self.stamp();

        // Gin rounds to 10µs above a millisecond and 10ms above a second.
        let ns = a.latency.as_nanos() as u64;
        let step = match ns {
            60_000_000_001.. => 10_000_000_000,
            1_000_000_001.. => 10_000_000,
            1_000_001.. => 10_000,
            _ => 1,
        };

        let latency = gofmt::duration(Duration::from_nanos(ns / step * step));
        let mut out = self.buffer.borrow_mut();
        out.extend_from_slice(b"[GIN] ");
        out.extend_from_slice(&stamp[..10]);
        out.extend_from_slice(b" - ");
        out.extend_from_slice(&stamp[11..]);

        let _ = write!(out, " | {:3} | {latency:>8} | {:>15} | {:<7}  ", a.status, a.ip, a.method);
        quote(&mut out, a.path);

        out.push(b'\n');
    }

    fn stamp(&self) -> [u8; 19] {
        let now = SystemTime::now().duration_since(UNIX_EPOCH).unwrap_or_default().as_secs() as i64;
        let (second, stamp) = self.clock.get();
        if second == now {
            return stamp;
        }

        // SAFETY: localtime_r only writes to the tm it is given, and an
        // all-zero tm is valid.
        let tm = unsafe {
            let mut tm: libc::tm = std::mem::zeroed();
            libc::localtime_r(&now, &mut tm);
            tm
        };

        let mut stamp = [0; 19];
        let _ = write!(
            &mut stamp[..],
            "{:04}/{:02}/{:02} {:02}:{:02}:{:02}",
            tm.tm_year + 1900,
            tm.tm_mon + 1,
            tm.tm_mday,
            tm.tm_hour,
            tm.tm_min,
            tm.tm_sec
        );
        self.clock.set((now, stamp));

        stamp
    }
}

/// Quotes a path so user input can't forge or break log lines.
fn quote(out: &mut Vec<u8>, s: &str) {
    out.push(b'"');

    if s.bytes().all(|b| (0x20..0x7f).contains(&b) && b != b'"' && b != b'\\') {
        out.extend_from_slice(s.as_bytes());
    } else {
        for c in s.chars() {
            match c {
                '"' => out.extend_from_slice(b"\\\""),
                '\\' => out.extend_from_slice(b"\\\\"),
                '\n' => out.extend_from_slice(b"\\n"),
                '\r' => out.extend_from_slice(b"\\r"),
                '\t' => out.extend_from_slice(b"\\t"),
                c if (c as u32) < 0x20 || c as u32 == 0x7f => {
                    let _ = write!(out, "\\x{:02x}", c as u32);
                }
                c if c.is_control() => {
                    let _ = write!(out, "\\u{:04x}", c as u32);
                }
                c => out.extend_from_slice(c.encode_utf8(&mut [0; 4]).as_bytes()),
            }
        }
    }

    out.push(b'"');
}

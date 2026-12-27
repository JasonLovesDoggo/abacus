//! Live counter streams.

use std::cell::{Cell, RefCell};
use std::collections::VecDeque;
use std::rc::Rc;
use std::task::{Context, Poll, Waker};

use ahash::AHashMap;
use bytes::{Bytes, BytesMut};

/// A subscriber this many updates behind skips ahead to the newest one.
const MAX_BEHIND: usize = 1000;

#[derive(Default)]
struct Queue {
    frames: VecDeque<Bytes>,
    waker: Option<Waker>,
    closed: bool,
}

impl Queue {
    fn wake(&mut self) {
        if let Some(waker) = self.waker.take() {
            waker.wake();
        }
    }
}

type Subscribers = AHashMap<u64, Rc<RefCell<Queue>>>;

#[derive(Default)]
pub struct Hub {
    keys: RefCell<AHashMap<Bytes, Subscribers>>,
    next_id: Cell<u64>,
    clients: Cell<usize>,
    skipped: Cell<u64>,
}

/// One subscriber. Dropping it unsubscribes.
pub struct Subscription {
    hub: Rc<Hub>,
    key: Bytes,
    id: u64,
    queue: Rc<RefCell<Queue>>,
}

pub fn frame(value: i64) -> Bytes {
    let mut out = BytesMut::with_capacity(40);
    out.extend_from_slice(b"data: {\"value\":");
    out.extend_from_slice(itoa::Buffer::new().format(value).as_bytes());
    out.extend_from_slice(b"}\n\n");

    out.freeze()
}

impl Hub {
    pub fn clients(&self) -> usize {
        self.clients.get()
    }

    pub fn keys(&self) -> usize {
        self.keys.borrow().len()
    }

    /// Updates that slow subscribers never got.
    pub fn skipped(&self) -> u64 {
        self.skipped.get()
    }

    pub fn subscribe(self: &Rc<Self>, key: Bytes) -> Subscription {
        let id = self.next_id.get();
        self.next_id.set(id + 1);
        self.clients.set(self.clients.get() + 1);

        let queue = Rc::new(RefCell::new(Queue::default()));
        self.keys.borrow_mut().entry(key.clone()).or_default().insert(id, queue.clone());

        Subscription { hub: self.clone(), key, id, queue }
    }

    pub fn publish(&self, key: &Bytes, value: i64) {
        if self.clients.get() == 0 {
            return;
        }

        let keys = self.keys.borrow();
        let Some(subscribers) = keys.get(key) else {
            return;
        };
        let frame = frame(value);

        for queue in subscribers.values() {
            let mut queue = queue.borrow_mut();
            if queue.frames.len() >= MAX_BEHIND {
                self.skipped.set(self.skipped.get() + queue.frames.len() as u64);
                queue.frames.clear();
            }

            queue.frames.push_back(frame.clone());

            queue.wake();
        }
    }

    /// Ends every stream for `key`, after what is already queued.
    pub fn close(&self, key: &Bytes) {
        if let Some(subscribers) = self.keys.borrow_mut().remove(key) {
            for queue in subscribers.values() {
                let mut queue = queue.borrow_mut();
                queue.closed = true;

                queue.wake();
            }
        }
    }

    pub fn close_all(&self) {
        let keys: Vec<Bytes> = self.keys.borrow().keys().cloned().collect();
        keys.iter().for_each(|key| self.close(key));
    }
}

impl Subscription {
    /// Sends the starting value, unless an update got here first. That one is
    /// at least as new, and following it with this would step backwards.
    pub fn start_with(&self, value: i64) {
        let mut queue = self.queue.borrow_mut();
        if queue.frames.is_empty() {
            queue.frames.push_back(frame(value));
        }
    }

    pub fn poll_next(&mut self, cx: &mut Context) -> Poll<Option<Bytes>> {
        let mut queue = self.queue.borrow_mut();
        match queue.frames.len() {
            0 if queue.closed => Poll::Ready(None),
            0 => {
                queue.waker = Some(cx.waker().clone());
                Poll::Pending
            }
            1 => Poll::Ready(queue.frames.pop_front()),
            _ => {
                let mut all = BytesMut::new();
                queue.frames.drain(..).for_each(|f| all.extend_from_slice(&f));

                Poll::Ready(Some(all.freeze()))
            }
        }
    }
}

impl Drop for Subscription {
    fn drop(&mut self) {
        self.hub.clients.set(self.hub.clients.get() - 1);
        let mut keys = self.hub.keys.borrow_mut();
        if let Some(subscribers) = keys.get_mut(&self.key) {
            subscribers.remove(&self.id);

            if subscribers.is_empty() {
                keys.remove(&self.key);
            }
        }
    }
}

//! queue.rs —— 有界优先队列：用户 Signal 永远先于自省/议程。
//!
//! LOOP_DESIGN.md §7。两条有界 channel 用 Mutex+Condvar 实现（纯 std），
//! 一个消费者先排空 hi 再取 lo。用户队列满时**阻塞等**（绝不丢用户的话），
//! 低优先队列满时**直接丢**（下个周期还会来）。

use std::collections::VecDeque;
use std::sync::{Condvar, Mutex};
use std::time::Duration;

#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Kind { User, SelfThink, Agenda }

#[derive(Clone, Debug)]
#[allow(dead_code)] // 字段是给未来 Step 引擎用的载荷，sidecar 目前只读 kind
pub struct Signal {
    pub kind: Kind,
    pub key: String,
    pub text: String,
    pub silent: bool,
    pub msgs: Vec<(String, String)>, // (role, content)
    pub agenda_id: String,
}

impl Signal {
    pub fn user(key: &str, text: &str) -> Self {
        Signal { kind: Kind::User, key: key.into(), text: text.into(), silent: false,
            msgs: vec![], agenda_id: String::new() }
    }
    pub fn reflective(kind: Kind, key: &str, msgs: Vec<(String, String)>, agenda_id: &str) -> Self {
        Signal { kind, key: key.into(), text: String::new(), silent: true,
            msgs, agenda_id: agenda_id.into() }
    }
}

struct Chan {
    q: VecDeque<Signal>,
    cap: usize,
    dropped: u64,
}

pub struct LoopQueue {
    hi: Mutex<Chan>,
    lo: Mutex<Chan>,
    cv: Condvar,
    closed: Mutex<bool>,
}

impl LoopQueue {
    pub fn new(hi_cap: usize, lo_cap: usize) -> Self {
        LoopQueue {
            hi: Mutex::new(Chan { q: VecDeque::new(), cap: hi_cap.max(1), dropped: 0 }),
            lo: Mutex::new(Chan { q: VecDeque::new(), cap: lo_cap.max(1), dropped: 0 }),
            cv: Condvar::new(),
            closed: Mutex::new(false),
        }
    }

    /// 用户入队：队列满时阻塞（在锁外等 cv，避免占着锁）。
    pub fn push_user(&self, s: Signal) {
        loop {
            let c = self.hi.lock().unwrap();
            if c.q.len() < c.cap {
                let mut c = c;
                c.q.push_back(s);
                drop(c);
                self.cv.notify_all();
                return;
            }
            // 满了：短暂让出，等消费者取走一个
            let (guard, _) = self.cv.wait_timeout(c, Duration::from_millis(20)).unwrap();
            drop(guard);
            if *self.closed.lock().unwrap() { return; }
        }
    }

    /// 低优先入队：满了就丢并计数。
    pub fn push_low(&self, s: Signal) -> bool {
        let mut c = self.lo.lock().unwrap();
        if c.q.len() >= c.cap {
            c.dropped += 1;
            return false;
        }
        c.q.push_back(s);
        self.cv.notify_all();
        true
    }

    /// 消费者取一条：先 hi 后 lo，都空时阻塞等。
    pub fn recv(&self) -> Option<Signal> {
        loop {
            if let Some(s) = self.hi.lock().unwrap().q.pop_front() { return Some(s); }
            if let Some(s) = self.lo.lock().unwrap().q.pop_front() { return Some(s); }
            if *self.closed.lock().unwrap() { return None; }
            // 等通知；用 hi 的锁做等待锚点（wait_timeout 会临时释放锁）。
            // 200ms 兜底轮询，顺便消除 check-then-wait 之间的丢唤醒窗口。
            let g = self.hi.lock().unwrap();
            let (guard, _) = self.cv.wait_timeout(g, Duration::from_millis(200)).unwrap();
            drop(guard);
        }
    }

    #[allow(dead_code)] // 供未来 Step 引擎收尾；release 构建里只有测试用到
    pub fn close(&self) {
        *self.closed.lock().unwrap() = true;
        self.cv.notify_all();
    }

    /// 注意：必须把两个 guard 分别绑定。写成一个元组表达式会让 `lo` 的
    /// 临时 guard 活到整条语句结束，第二次 `lo.lock()` 就自死锁。
    pub fn stats(&self) -> (usize, usize, u64) {
        let hi = self.hi.lock().unwrap();
        let lo = self.lo.lock().unwrap();
        (hi.q.len(), lo.q.len(), lo.dropped)
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::sync::Arc;

    #[test]
    fn user_always_first() {
        let q = LoopQueue::new(8, 8);
        assert!(q.push_low(Signal::reflective(Kind::SelfThink, "selfthink", vec![], "")));
        assert!(q.push_low(Signal::reflective(Kind::Agenda, "selfthink", vec![], "")));
        q.push_user(Signal::user("private:1", "在吗"));
        assert_eq!(q.recv().unwrap().kind, Kind::User);
        assert_eq!(q.recv().unwrap().kind, Kind::SelfThink);
        assert_eq!(q.recv().unwrap().kind, Kind::Agenda);
    }

    #[test]
    fn low_queue_bounded_and_drops() {
        let q = LoopQueue::new(2, 2);
        assert!(q.push_low(Signal::reflective(Kind::SelfThink, "k", vec![], "")));
        assert!(q.push_low(Signal::reflective(Kind::SelfThink, "k", vec![], "")));
        assert!(!q.push_low(Signal::reflective(Kind::SelfThink, "k", vec![], "")));
        assert_eq!(q.stats().2, 1);
    }

    #[test]
    fn producer_consumer_roundtrip() {
        let q = Arc::new(LoopQueue::new(4, 4));
        let q2 = q.clone();
        let h = std::thread::spawn(move || {
            for i in 0..10 { q2.push_user(Signal::user("k", &format!("m{i}"))); }
            q2.close();
        });
        let mut got = 0;
        while let Some(_s) = q.recv() { got += 1; }
        h.join().unwrap();
        assert_eq!(got, 10);
    }
}

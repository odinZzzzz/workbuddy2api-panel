//! state.rs —— ΔState 统一出口：append-only JSONL 的议程断点 + 每轮痕迹。
//!
//! 设计见 LOOP_DESIGN.md §5/§6。要点：只追加不重写（崩溃不丢已写部分）、
//! 坏行跳过、同 id 后写覆盖（state 变更）、落盘失败只记日志不影响调用方。

use crate::json::{self, Json};
use std::fs::{self, OpenOptions};
use std::io::{BufRead, BufReader, Write};
use std::path::{Path, PathBuf};
use std::sync::Mutex;

#[derive(Clone, Debug, PartialEq)]
pub struct AgendaItem {
    pub id: String,
    pub goal: String,
    pub tried: Vec<String>,
    pub blocker: String,
    pub next_hint: String,
    pub due: String,
    pub state: String, // open | done
    pub created_at: String,
}

impl AgendaItem {
    pub fn to_json(&self) -> Json {
        let mut o = Json::obj();
        o.set("id", Json::Str(self.id.clone()));
        o.set("goal", Json::Str(self.goal.clone()));
        let mut a = Json::arr();
        for t in &self.tried { a.push(Json::Str(t.clone())); }
        o.set("tried", a);
        o.set("blocker", Json::Str(self.blocker.clone()));
        o.set("next_hint", Json::Str(self.next_hint.clone()));
        o.set("due", Json::Str(self.due.clone()));
        o.set("state", Json::Str(self.state.clone()));
        o.set("created_at", Json::Str(self.created_at.clone()));
        o
    }
    pub fn from_json(v: &Json) -> Option<Self> {
        let g = |k: &str| v.get(k).and_then(Json::as_str).unwrap_or("").to_string();
        let id = g("id");
        if id.is_empty() { return None; }
        let mut tried = Vec::new();
        if let Some(a) = v.get("tried").and_then(Json::as_arr) {
            for x in a { if let Some(s) = x.as_str() { tried.push(s.to_string()); } }
        }
        Some(Self { id, goal: g("goal"), tried, blocker: g("blocker"),
            next_hint: g("next_hint"), due: g("due"), state: g("state"), created_at: g("created_at") })
    }
    /// 压成给模型看的续做指令。
    pub fn prompt(&self) -> String {
        let mut s = String::from("【上轮没做完，接着做】\n目标：");
        s.push_str(&self.goal);
        s.push('\n');
        if !self.tried.is_empty() {
            s.push_str("已经试过：\n");
            for t in &self.tried { s.push_str("- "); s.push_str(t); s.push('\n'); }
        }
        if !self.blocker.is_empty() { s.push_str("卡在："); s.push_str(&self.blocker); s.push('\n'); }
        if !self.next_hint.is_empty() { s.push_str("下一步线索："); s.push_str(&self.next_hint); s.push('\n'); }
        s.push_str("别重新找事。做成了存卡；走不通就写清为什么。");
        s
    }
}

pub struct State {
    inner: Mutex<Inner>,
    agenda_path: Option<PathBuf>,
    trace_path: Option<PathBuf>,
}

struct Inner {
    items: Vec<AgendaItem>,
    index: std::collections::HashMap<String, usize>,
    seq: u64,
    traces: Vec<Json>,
}

impl State {
    /// path=None → 纯内存（测试用）；Some → 落盘并从文件恢复索引。
    pub fn open(dir: Option<&Path>) -> Self {
        let (ap, tp) = match dir {
            Some(d) => {
                let _ = fs::create_dir_all(d);
                (Some(d.join("agenda.jsonl")), Some(d.join("trace.jsonl")))
            }
            None => (None, None),
        };
        let mut inner = Inner { items: vec![], index: Default::default(), seq: 0, traces: vec![] };
        if let Some(p) = &ap {
            if let Ok(f) = fs::File::open(p) {
                for line in BufReader::new(f).lines().flatten() {
                    let line = line.trim();
                    if line.is_empty() { continue; }
                    if let Ok(v) = json::parse(line) {
                        if let Some(it) = AgendaItem::from_json(&v) {
                            inner.upsert(it);
                        }
                    }
                }
            }
        }
        State { inner: Mutex::new(inner), agenda_path: ap, trace_path: tp }
    }

    /// 写一条 open 断点。同 goal 已 open 时不重复（防每轮撞顶堆垃圾）。
    pub fn add_agenda(&self, goal: &str, blocker: &str, hint: &str, tried: Vec<String>) -> String {
        let goal = goal.trim();
        if goal.is_empty() { return String::new(); }
        let mut inner = self.inner.lock().unwrap();
        if inner.items.iter().any(|i| i.state == "open" && i.goal == goal) {
            return String::new();
        }
        inner.seq += 1;
        let it = AgendaItem {
            id: format!("a-{}-{}", now_stamp(), inner.seq),
            goal: clip(goal, 200), tried, blocker: clip(blocker, 200),
            next_hint: clip(hint, 200), due: String::new(), state: "open".into(),
            created_at: now_stamp(),
        };
        let id = it.id.clone();
        self.persist_agenda(&it);
        inner.upsert(it);
        id
    }

    pub fn done(&self, id: &str) {
        let mut inner = self.inner.lock().unwrap();
        let Some(&pos) = inner.index.get(id) else { return; };
        if inner.items[pos].state == "done" { return; }
        let mut it = inner.items[pos].clone();
        it.state = "done".into();
        self.persist_agenda(&it);
        inner.upsert(it);
    }

    /// 最该先做的一条 open（due 早优先，其次先创建）。
    pub fn next_open(&self) -> Option<AgendaItem> {
        let inner = self.inner.lock().unwrap();
        let mut best: Option<&AgendaItem> = None;
        for it in inner.items.iter().filter(|i| i.state == "open") {
            if best.map_or(true, |b| agenda_less(it, b)) { best = Some(it); }
        }
        best.cloned()
    }

    pub fn all(&self) -> Vec<AgendaItem> {
        let inner = self.inner.lock().unwrap();
        let mut out = inner.items.clone();
        out.sort_by(|a, b| b.created_at.cmp(&a.created_at));
        out
    }

    /// 每轮至少一条痕迹（§6「没有白跑一轮」）。
    pub fn trace(&self, kind: &str, key: &str, why: &str, answer: &str, tried: Vec<String>) {
        let mut o = Json::obj();
        o.set("at", Json::Str(now_stamp()));
        o.set("kind", Json::Str(kind.into()));
        o.set("key", Json::Str(key.into()));
        o.set("why", Json::Str(clip(why, 200)));
        o.set("answer", Json::Str(clip(answer, 300)));
        let mut a = Json::arr();
        for t in tried { a.push(Json::Str(t)); }
        o.set("tried", a);
        {
            let mut inner = self.inner.lock().unwrap();
            inner.traces.push(o.clone());
            if inner.traces.len() > 512 { inner.traces.remove(0); }
        }
        if let Some(p) = &self.trace_path { append_line(p, &o.dump()); }
    }

    pub fn recent_traces(&self, n: usize) -> Vec<Json> {
        let inner = self.inner.lock().unwrap();
        let start = inner.traces.len().saturating_sub(n);
        inner.traces[start..].to_vec()
    }

    fn persist_agenda(&self, it: &AgendaItem) {
        if let Some(p) = &self.agenda_path { append_line(p, &it.to_json().dump()); }
    }
}

impl Inner {
    fn upsert(&mut self, it: AgendaItem) {
        if let Some(&pos) = self.index.get(&it.id) {
            self.items[pos] = it;
        } else {
            self.index.insert(it.id.clone(), self.items.len());
            self.items.push(it);
        }
    }
}

fn agenda_less(x: &AgendaItem, y: &AgendaItem) -> bool {
    match (x.due.as_str(), y.due.as_str()) {
        ("", "") => x.created_at < y.created_at,
        ("", _) => false,
        (_, "") => true,
        (a, b) => a < b,
    }
}

fn append_line(p: &Path, line: &str) {
    if let Some(d) = p.parent() { let _ = fs::create_dir_all(d); }
    match OpenOptions::new().create(true).append(true).open(p) {
        Ok(mut f) => { let _ = writeln!(f, "{}", line); }
        Err(e) => eprintln!("[state] append {} failed: {}", p.display(), e),
    }
}

fn clip(s: &str, n: usize) -> String { s.chars().take(n).collect() }
fn now_stamp() -> String {
    // 纯 std：用 SystemTime 秒数做一个稳定可排序的戳（无需 chrono）
    let secs = std::time::SystemTime::now()
        .duration_since(std::time::UNIX_EPOCH).unwrap_or_default().as_secs();
    format!("{secs}")
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::sync::Arc;

    #[test]
    fn add_dedup_and_next_open() {
        let s = State::open(None);
        let id = s.add_agenda("搞清空正文", "预算到点", "换短 system", vec!["probe xhigh".into()]);
        assert!(!id.is_empty());
        assert!(s.add_agenda("搞清空正文", "again", "", vec![]).is_empty()); // 去重
        let it = s.next_open().unwrap();
        assert_eq!(it.goal, "搞清空正文");
        assert!(it.prompt().contains("上轮没做完"));
        s.done(&id);
        assert!(s.next_open().is_none());
    }

    #[test]
    fn due_priority() {
        let s = State::open(None);
        s.add_agenda("A", "", "", vec![]);
        s.add_agenda("B", "", "", vec![]);
        // 手工给 B 设一个更早 due
        {
            let mut inner = s.inner.lock().unwrap();
            for it in inner.items.iter_mut() {
                if it.goal == "B" { it.due = "100".into(); }
                if it.goal == "A" { it.due = "200".into(); }
            }
        }
        assert_eq!(s.next_open().unwrap().goal, "B");
    }

    #[test]
    fn persists_and_reloads() {
        let d = test_dir("persists");
        {
            let s = State::open(Some(&d));
            s.add_agenda("跨重启的活", "卡住", "接着查", vec!["step1".into()]);
            s.trace("wrap_up", "selfthink", "到上限", "", vec![]);
        }
        {
            let s = State::open(Some(&d));
            assert_eq!(s.next_open().unwrap().goal, "跨重启的活");
            // trace 只落盘、重载不建索引，但文件确实存在且可解析
            let raw = fs::read_to_string(d.join("trace.jsonl")).unwrap();
            assert!(json::parse(raw.trim()).is_ok());
        }
    }

    #[test]
    fn broken_lines_are_skipped() {
        let d = test_dir("broken");
        fs::write(d.join("agenda.jsonl"), "not json\n{}\n").unwrap();
        let s = State::open(Some(&d));
        assert!(s.next_open().is_none()); // 坏行没挡住启动
    }

    /// 每个用例一个绝不会撞的目录，放在 workspace 的 target/ 下。
    /// 不放 %TEMP%：Windows 上并行测试对同一路径做 remove_dir_all + create_dir_all
    /// 会撞删除竞态（os error 5 / 3），而这里只需「目录唯一 + 只建不删」。
    fn test_dir(tag: &str) -> std::path::PathBuf {
        use std::sync::atomic::{AtomicU64, Ordering};
        static N: AtomicU64 = AtomicU64::new(0);
        let n = N.fetch_add(1, Ordering::Relaxed);
        let d = std::env::current_dir().unwrap()
            .join("target").join("test-data")
            .join(format!("{}-{}-{n}", std::process::id(), tag));
        fs::create_dir_all(&d).unwrap();
        d
    }

    #[test]
    fn concurrent_writes_are_safe() {
        let s = Arc::new(State::open(None));
        let mut hs = vec![];
        for i in 0..8 {
            let s = s.clone();
            hs.push(std::thread::spawn(move || {
                s.add_agenda(&format!("goal-{i}"), "", "", vec![]);
                s.trace("evolve", "k", "w", "a", vec![]);
            }));
        }
        for h in hs { h.join().unwrap(); }
        assert_eq!(s.all().len(), 8);
        assert_eq!(s.recent_traces(100).len(), 8);
    }
}

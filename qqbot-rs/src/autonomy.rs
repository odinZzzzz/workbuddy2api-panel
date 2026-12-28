//! autonomy.rs —— 无人值守自成长循环。
//!
//! 一个独立线程按间隔醒来，做一件完整的事：
//!   1. 有 open 议程 → 取最该做的那条（带 tried/blocker/hint 跨轮反思）
//!   2. 没议程 → 让 DeepSeek 自己立一个探索目标（ideate）
//!   3. 跑 evolve 闭环 → 成功结案 / 失败把原因写回新断点
//!   4. 写一条 autonomy 痕迹，保证「没有白跑一轮」
//!
//! 与 HTTP 请求完全解耦：serve() 每连接一个线程，ticker 自己一条线程。
//! 通过 Ctx.autonomy 的 AtomicBool 做单实例互斥，重复 /autonomy/start 不会双跑。

use crate::evolve;
use crate::httpc::Env;
use crate::json::Json;
use crate::sidecar::Ctx;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::Arc;
use std::time::Duration;

pub struct Autonomy {
    running: AtomicBool,
    pub interval: std::sync::Mutex<Duration>,
    pub rounds: std::sync::Mutex<usize>,
    pub last: std::sync::Mutex<String>,
    pub cycles: std::sync::atomic::AtomicU64,
}
impl Autonomy {
    pub fn new(interval_secs: u64, rounds: usize) -> Self {
        Autonomy {
            running: AtomicBool::new(false),
            interval: std::sync::Mutex::new(Duration::from_secs(interval_secs.clamp(10, 86400))),
            rounds: std::sync::Mutex::new(rounds.clamp(1, 8)),
            last: std::sync::Mutex::new(String::new()),
            cycles: std::sync::atomic::AtomicU64::new(0),
        }
    }
    pub fn is_running(&self) -> bool { self.running.load(Ordering::SeqCst) }
    pub fn interval_secs(&self) -> u64 { self.interval.lock().unwrap().as_secs() }
    pub fn rounds(&self) -> usize { *self.rounds.lock().unwrap() }
    pub fn set_interval(&self, secs: u64) { *self.interval.lock().unwrap() = Duration::from_secs(secs.clamp(10, 86400)); }
    pub fn set_rounds(&self, r: usize) { *self.rounds.lock().unwrap() = r.clamp(1, 8); }
    pub fn status(&self) -> Json {
        let mut o = Json::obj();
        o.set("running", Json::Bool(self.is_running()));
        o.set("interval_secs", Json::Num(self.interval_secs() as f64));
        o.set("rounds", Json::Num(self.rounds() as f64));
        o.set("cycles", Json::Num(self.cycles.load(Ordering::SeqCst) as f64));
        o.set("last", Json::Str(self.last.lock().unwrap().clone()));
        o
    }

    /// 起一条后台线程。返回 false 表示已经在跑（不重复起）。
    pub fn start(&self, ctx: Arc<Ctx>) -> bool {
        if self.running.compare_exchange(false, true, Ordering::SeqCst, Ordering::SeqCst).is_err() {
            return false;
        }
        std::thread::spawn(move || loop {
            let env = ctx.env.clone();
            let rounds = ctx.autonomy.rounds();
            let outcome = once(&env, &ctx, rounds);
            let msg = format!("{}", outcome.dump());
            *ctx.autonomy.last.lock().unwrap() = clip(&msg, 600);
            ctx.autonomy.cycles.fetch_add(1, Ordering::SeqCst);
            let secs = ctx.autonomy.interval_secs();
            std::thread::sleep(Duration::from_secs(secs));
        });
        true
    }
}

fn clip(s: &str, n: usize) -> String { s.chars().take(n).collect() }

/// 跑一轮自主循环。也直接被 `POST /autonomy/once` 复用（同步验证，不等 ticker）。
pub fn once(env: &Env, ctx: &Ctx, rounds: usize) -> Json {
    let mut o = Json::obj();
    let (source, goal): (String, Option<evolve::Goal>) = match evolve::next_goal_local(&ctx.state) {
        Some(g) => ("agenda".into(), Some(g)),
        None => {
            // 工具表防膨胀：自长插件数到顶就不再自己立项，只消化已有议程。
            // Go 侧 tool schema 预算 10000 字符，无限长插件迟早把它撑爆。
            let max: usize = std::env::var("RS_AUTONOMY_MAX_PLUGINS")
                .ok().and_then(|x| x.parse().ok()).unwrap_or(12);
            if crate::evolve::self_grown_count(env) >= max {
                ctx.state.trace("autonomy_cap", "autonomy",
                    &format!("自长插件已达 {} 上限，本轮不立项", max), "", vec![]);
                ("capped".into(), None)
            } else {
            match evolve::ideate_local(env, 60_000, &ctx.state) {
                Some(text) => {
                    // 自己立的目标先落成 agenda，这样失败也能留下断点、下轮接着改
                    let id = ctx.state.add_agenda(&text, "", "自己刚立的探索目标，直接按需求生成插件", vec![]);
                    ctx.state.trace("ideate", "autonomy", &format!("自己立项：{}", clip(&text, 120)), "", vec![]);
                    ("ideated".into(), Some(evolve::Goal { id, goal: text, tried: vec![], blocker: String::new(), hint: String::new() }))
                }
                None => ("idle".into(), None),
            }
            }
        }
    };
    o.set("source", Json::Str(source.clone()));
    let Some(g) = goal else {
        o.set("ok", Json::Bool(false));
        o.set("reason", Json::Str("ideate 没给出可执行目标，跳过本轮".into()));
        return o;
    };
    o.set("goal", Json::Str(clip(&g.goal, 200)));
    o.set("agenda_id", Json::Str(g.id.clone()));
    let out = evolve::evolve_local(env, &g, rounds, 90_000, &ctx.state);
    o.set("evolve", out.to_json());
    o.set("ok", Json::Bool(out.ok));
    ctx.state.trace(if out.ok { "autonomy_ok" } else { "autonomy_fail" }, "autonomy",
        &format!("source={} plugin={} rounds={} {}", source, out.plugin, out.rounds, out.reason),
        &clip(&out.invoke.clone().unwrap_or_default(), 200), vec![out.plugin.clone()]);
    o
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn status_shape() {
        let a = Autonomy::new(60, 3);
        let s = a.status();
        assert_eq!(s.get("running").unwrap().as_bool(), Some(false));
        assert_eq!(s.get("interval_secs").unwrap().as_f64(), Some(60.0));
        assert_eq!(s.get("rounds").unwrap().as_f64(), Some(3.0));
        assert_eq!(s.get("cycles").unwrap().as_f64(), Some(0.0));
    }
    #[test]
    fn clamps_and_setters() {
        let a = Autonomy::new(1, 99);
        assert_eq!(a.interval_secs(), 10);
        assert_eq!(a.rounds(), 8);
        a.set_interval(999999); assert_eq!(a.interval_secs(), 86400);
        a.set_rounds(0); assert_eq!(a.rounds(), 1);
    }
    #[test]
    fn once_with_unreachable_deps_is_graceful() {
        // agenda 里预置一条，三个依赖都不可达 → 应走 evolve 失败分支、写断点、不 panic
        let c = Ctx::test_ctx();
        c.state.add_agenda("报时工具 插件名:clock", "", "", vec![]);
        let o = once(&c.env, &c, 1);
        assert_eq!(o.get("source").unwrap().as_str(), Some("agenda"));
        assert_eq!(o.get("ok").unwrap().as_bool(), Some(false));
        assert!(o.get("goal").unwrap().as_str().unwrap().contains("clock"));
    }
}

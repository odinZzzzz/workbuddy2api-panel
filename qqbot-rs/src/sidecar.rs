//! sidecar.rs —— 纯 std HTTP sidecar：把 Rust 底层暴露成 Go bot 可直连的工具面。
//!
//! 端口默认 127.0.0.1:8093（不碰现有 8090 qqbot / 8091 cordis / 8092 onebot）。
//! 端点：
//!   GET  /healthz                 存活 + 能力清单
//!   GET  /tools                   OpenAI function schema（给 Go 注册成工具）
//!   POST /normalize               {content, tool_calls?} → 归一化正文 + 提升的调用
//!   POST /exec                    {program,args,timeout_ms?,max_bytes?} → 受控执行
//!   POST /state/agenda            {goal,blocker?,hint?,tried?} → 追加 ΔState 断点
//!   GET  /state/next              下一条待办（含 prompt）
//!   POST /state/done              {id} → 结案
//!   GET  /state/all               全部议程
//!   GET  /state/traces?n=20       最近痕迹
//!   POST /state/trace             {kind,key?,why?,answer?,tried?} → 写一条痕迹
//!   POST /queue/push              {priority:"user"|"low", ...} → 入队
//!   GET  /queue/stats             队列深度 / 丢弃数

use crate::autonomy::Autonomy;
use crate::exec;
use crate::evolve;
use crate::httpc::{self, Env};
use crate::json::{self, Json};
use crate::queue::{LoopQueue, Signal, Kind};
use crate::state::State;
use crate::toolcall::{self, ToolCall};
use std::io::{BufRead, BufReader, Read, Write};
use std::net::{TcpListener, TcpStream};
use std::path::PathBuf;
use std::sync::Arc;
use std::time::Duration;

pub struct Ctx {
    pub state: State,
    pub queue: LoopQueue,
    pub data_dir: Option<PathBuf>,
    pub env: Env,
    pub autonomy: Autonomy,
}

impl Ctx {
    pub fn new(data_dir: Option<PathBuf>) -> Self {
        let secs: u64 = std::env::var("RS_AUTONOMY_INTERVAL")
            .ok().and_then(|x| x.parse().ok()).unwrap_or(3600);
        let rounds: usize = std::env::var("RS_AUTONOMY_ROUNDS")
            .ok().and_then(|x| x.parse().ok()).unwrap_or(3);
        Ctx {
            state: State::open(data_dir.as_deref()),
            queue: LoopQueue::new(64, 16),
            data_dir,
            env: Env::from_env(),
            autonomy: Autonomy::new(secs, rounds),
        }
    }

    /// 不读任何外部环境变量，全部指向不可达但合法的回环端口。
    /// `--selftest` 也用它，保证自检与机器状态无关。
    pub fn test_ctx() -> Self {
        Ctx {
            state: State::open(None),
            queue: LoopQueue::new(4, 2),
            data_dir: None,
            env: Env {
                gateway: "http://127.0.0.1:1/v1".into(),
                gateway_key: String::new(),
                model: "test-model".into(),
                cordis: "http://127.0.0.1:1".into(),
                self_addr: "http://127.0.0.1:1".into(),
            },
            autonomy: Autonomy::new(3600, 3),
        }
    }
}

fn s(v: &Json, k: &str) -> String {
    v.get(k).and_then(Json::as_str).unwrap_or("").to_string()
}
fn arr_str(v: &Json, k: &str) -> Vec<String> {
    match v.get(k).and_then(Json::as_arr) {
        Some(a) => a.iter().filter_map(|x| x.as_str().map(String::from)).collect(),
        None => vec![],
    }
}

pub fn health(ctx: &Ctx) -> Json {
    let mut o = Json::obj();
    o.set("ok", Json::Bool(true));
    o.set("service", Json::Str("qqbot-rs".into()));
    o.set("port_note", Json::Str("8093 独立，不占用 8090/8091/8092".into()));
    let mut caps = Json::arr();
    for c in ["normalize", "exec", "agenda", "trace", "queue", "tools", "evolve", "autonomy"] {
        caps.push(Json::Str(c.into()));
    }
    o.set("capabilities", caps);
    o.set("persistent", Json::Bool(ctx.data_dir.is_some()));
    let (hi, lo, dropped) = ctx.queue.stats();
    let mut q = Json::obj();
    q.set("hi", Json::Num(hi as f64));
    q.set("lo", Json::Num(lo as f64));
    q.set("dropped", Json::Num(dropped as f64));
    o.set("queue", q);
    o
}

/// OpenAI 风格 function 定义。名字统一 `rs_` 前缀，避免与 Go/Cordis 已有工具撞名。
pub fn tools() -> Json {
    let mut a = Json::arr();
    let mut add = |name: &str, desc: &str, props: Json, required: &[&str]| {
        let mut f = Json::obj();
        f.set("name", Json::Str(name.into()));
        f.set("description", Json::Str(desc.into()));
        let mut p = Json::obj();
        p.set("type", Json::Str("object".into()));
        p.set("properties", props);
        let mut r = Json::arr();
        for x in required { r.push(Json::Str((*x).into())); }
        p.set("required", r);
        f.set("parameters", p);
        let mut t = Json::obj();
        t.set("type", Json::Str("function".into()));
        t.set("function", f);
        a.push(t);
    };
    let mut np = Json::obj();
    np.set("content", obj_str("模型原始 content，可能混有 DSML / <tool_call> 残留"));
    add("rs_normalize", "把泄漏进正文的 DSML / <tool_call> 归一化：剥标签、把合法工具调用提升成结构化调用。空正文+工具残留会标 saw_marker，别再回『……』", np, &["content"]);

    let mut ep = Json::obj();
    ep.set("program", obj_str("白名单程序名：echo/ls/cat/head/tail/grep/find/stat/df/free/uptime/date/uname/id/whoami/hostname/wc/sort/uniq/env/node/python3/git/curl/adb"));
    ep.set("args", Json::Obj({
        let mut m = std::collections::BTreeMap::new();
        let mut it = Json::obj();
        it.set("type", Json::Str("string".into()));
        m.insert("type".into(), Json::Str("array".into()));
        m.insert("items".into(), it);
        m
    }));
    ep.set("timeout_ms", obj_num("超时毫秒，默认 15000，上限 120000"));
    ep.set("max_bytes", obj_num("输出截断字节，默认 32000"));
    add("rs_exec", "受控执行：无 shell、程序白名单、危险参数拦截、超时 kill、输出截断。用于查文件/环境/本机接口", ep, &["program"]);

    let mut ap = Json::obj();
    ap.set("goal", obj_str("没做完的目标（一句话）"));
    ap.set("blocker", obj_str("卡在哪"));
    ap.set("hint", obj_str("下一步线索"));
    ap.set("tried", obj_arr_str("已试过的做法"));
    add("rs_agenda_add", "把没做完的事写进 ΔState 断点，下轮自省会优先接着做。同目标未结案不重复", ap, &["goal"]);

    add("rs_agenda_next", "取最该先做的一条待办（due 早优先），返回含续做 prompt 的完整条目", Json::obj(), &[]);

    let mut dp = Json::obj();
    dp.set("id", obj_str("议程 id"));
    add("rs_agenda_done", "把一条待办标为 done", dp, &["id"]);

    add("rs_agenda_all", "列出全部议程（含已结案），按创建时间倒序。用于自省时看自己都攒了些什么活", Json::obj(), &[]);

    let mut rp = Json::obj();
    rp.set("n", obj_num("取最近几条，默认 20，上限 512"));
    add("rs_trace_recent", "读最近几轮痕迹：撞顶/丢弃/空回复/进化有没有留下记录。用来判断『前几轮是不是白跑了』", rp, &[]);

    let mut tp = Json::obj();
    tp.set("kind", obj_str("痕迹类型：wrap_up/dropped/empty/evolve/evolve_fail/self_done"));
    tp.set("key", obj_str("会话 key"));
    tp.set("why", obj_str("为什么收尾"));
    tp.set("answer", obj_str("当时的答复"));
    tp.set("tried", obj_arr_str("本轮调用过的工具"));
    add("rs_trace", "写一轮痕迹：每轮至少一条，保证『没有白跑一轮』。append-only，坏行不挡启动", tp, &["kind"]);

    let mut gp = Json::obj();
    gp.set("goal", obj_str("要自己长出来的能力，例如『写个能报当前时间戳的工具 插件名:clock』"));
    gp.set("name", obj_str("可选：覆盖插件名（默认从 goal 提取或稳定哈希）"));
    gp.set("rounds", obj_num("最多自我纠错几轮，默认 3，上限 8"));
    add("rs_evolve", "自成长：让 DeepSeek 生成 Cordis 插件 → 装载 → 查工具表 → 实跑一次验证。失败把原因写回 ΔState，下一轮带着错误自己改", gp, &["goal"]);

    let mut ap = Json::obj();
    ap.set("rounds", obj_num("本次自我纠错轮数，默认取 ticker 配置"));
    add("rs_autonomy_once", "自己跑一轮：有未结案断点就接着改，没有就让 DeepSeek 自己立一个探索目标再长出来。同步返回结果，不等定时 ticker", ap, &[]);
    a
}

fn obj_str(desc: &str) -> Json {
    let mut o = Json::obj();
    o.set("type", Json::Str("string".into()));
    o.set("description", Json::Str(desc.into()));
    o
}
fn obj_num(desc: &str) -> Json {
    let mut o = Json::obj();
    o.set("type", Json::Str("number".into()));
    o.set("description", Json::Str(desc.into()));
    o
}
fn obj_arr_str(desc: &str) -> Json {
    let mut o = Json::obj();
    o.set("type", Json::Str("array".into()));
    let mut it = Json::obj();
    it.set("type", Json::Str("string".into()));
    o.set("items", it);
    o.set("description", Json::Str(desc.into()));
    o
}

fn ok(v: Json) -> Json {
    let mut o = Json::obj();
    o.set("ok", Json::Bool(true));
    o.set("result", v);
    o
}
fn bad(e: impl Into<String>) -> Json {
    let mut o = Json::obj();
    o.set("ok", Json::Bool(false));
    o.set("error", Json::Str(e.into()));
    o
}

/// 纯函数路由，方便单测，不依赖 socket。
pub fn route(method: &str, path: &str, body: &str, ctx: &Ctx) -> (u16, Json) {
    let path_only = path.split('?').next().unwrap_or(path);
    let query = path.split_once('?').map(|x| x.1).unwrap_or("");
    let parsed = if body.trim().is_empty() { Ok(Json::obj()) } else { json::parse(body) };
    let v = match parsed {
        Ok(x) => x,
        Err(e) => return (400, bad(format!("bad json: {}", e.0))),
    };
    match (method, path_only) {
        ("GET", "/healthz") => (200, health(ctx)),
        ("GET", "/tools") => (200, ok(tools())),

        ("POST", "/normalize") => {
            let content = s(&v, "content");
            let mut std: Vec<ToolCall> = vec![];
            if let Some(a) = v.get("tool_calls").and_then(Json::as_arr) {
                for (i, x) in a.iter().enumerate() {
                    let name = s(x, "name");
                    if name.is_empty() { continue; }
                    let args = x.get("arguments").map(Json::dump).unwrap_or_else(|| "{}".into());
                    std.push(ToolCall {
                        id: { let id = s(x, "id"); if id.is_empty() { format!("c-{i}") } else { id } },
                        name, arguments: args,
                    });
                }
            }
            let n = toolcall::normalize(&content, &std);
            let mut r = Json::obj();
            r.set("content", Json::Str(n.content));
            r.set("saw_marker", Json::Bool(n.saw_marker));
            let mut cs = Json::arr();
            for c in &n.calls {
                let mut o = Json::obj();
                o.set("id", Json::Str(c.id.clone()));
                o.set("name", Json::Str(c.name.clone()));
                // arguments 保持字符串（OpenAI tool_call 约定）
                o.set("arguments", Json::Str(c.arguments.clone()));
                cs.push(o);
            }
            r.set("tool_calls", cs);
            (200, ok(r))
        }

        ("POST", "/exec") => (200, ok(exec::run_json(&v).to_json())),

        ("POST", "/state/agenda") => {
            let id = ctx.state.add_agenda(&s(&v, "goal"), &s(&v, "blocker"), &s(&v, "hint"), arr_str(&v, "tried"));
            if id.is_empty() { (200, ok(Json::Str("duplicate-or-empty".into()))) }
            else { (200, ok(Json::Str(id))) }
        }
        ("GET", "/state/next") => match ctx.state.next_open() {
            Some(it) => {
                let mut r = it.to_json();
                r.set("prompt", Json::Str(it.prompt()));
                (200, ok(r))
            }
            None => (200, ok(Json::Null)),
        },
        ("POST", "/state/done") => {
            let id = s(&v, "id");
            if id.is_empty() { return (400, bad("missing id")); }
            ctx.state.done(&id);
            (200, ok(Json::Bool(true)))
        }
        ("GET", "/state/all") => {
            let mut a = Json::arr();
            for it in ctx.state.all() { a.push(it.to_json()); }
            (200, ok(a))
        }
        ("GET", "/state/traces") => {
            let n = query_param(query, "n").and_then(|x| x.parse::<usize>().ok()).unwrap_or(20).clamp(1, 512);
            let mut a = Json::arr();
            for t in ctx.state.recent_traces(n) { a.push(t); }
            (200, ok(a))
        }
        ("POST", "/state/trace") => {
            ctx.state.trace(&s(&v, "kind"), &s(&v, "key"), &s(&v, "why"), &s(&v, "answer"), arr_str(&v, "tried"));
            (200, ok(Json::Bool(true)))
        }

        ("POST", "/queue/push") => {
            let is_user = s(&v, "priority") != "low";
            let text = s(&v, "text");
            let key = { let k = s(&v, "key"); if k.is_empty() { "external".into() } else { k } };
            let msgs: Vec<(String, String)> = match v.get("msgs").and_then(Json::as_arr) {
                Some(a) => a.iter().filter_map(|m| {
                    Some((s(m, "role"), s(m, "content")))
                }).filter(|(r, _)| !r.is_empty()).collect(),
                None => vec![],
            };
            let sig = if is_user {
                Signal::user(&key, &text)
            } else {
                Signal::reflective(Kind::SelfThink, &key, msgs, &s(&v, "agenda_id"))
            };
            let accepted = if is_user { ctx.queue.push_user(sig); true } else { ctx.queue.push_low(sig) };
            (200, ok(Json::Bool(accepted)))
        }
        ("GET", "/queue/stats") => {
            let (hi, lo, dropped) = ctx.queue.stats();
            let mut r = Json::obj();
            r.set("hi", Json::Num(hi as f64));
            r.set("lo", Json::Num(lo as f64));
            r.set("dropped", Json::Num(dropped as f64));
            (200, ok(r))
        }

        // ---- 自成长链路 ----
        ("GET", "/evolve/health") => {
            // 三个依赖服务的真实存活状态，不猜
            let mut r = Json::obj();
            // 网关的 /healthz 在根，不在 /v1 下：把 base 的 path 去掉再拼
            let gw_base = ctx.env.gateway.split('/').take(3).collect::<Vec<_>>().join("/");
            let gw = httpc::get(&gw_base, "/healthz", 3_000);
            r.set("gateway", Json::Bool(gw.map(|x| x.status == 200).unwrap_or(false)));
            let cd = httpc::get(&ctx.env.cordis, "/health", 3_000);
            r.set("cordis", Json::Bool(cd.as_ref().map(|x| x.status == 200).unwrap_or(false)));
            let st = httpc::get(&ctx.env.self_addr, "/healthz", 3_000);
            r.set("state", Json::Bool(st.map(|x| x.status == 200).unwrap_or(false)));
            r.set("model", Json::Str(ctx.env.model.clone()));
            r.set("gateway_key_set", Json::Bool(!ctx.env.gateway_key.is_empty()));
            (200, ok(r))
        }
        ("POST", "/evolve") => {
            let goal_text = s(&v, "goal");
            if goal_text.trim().is_empty() { return (400, bad("missing goal")); }
            let mut goal_text = goal_text;
            if let Some(n) = v.get("name").and_then(Json::as_str) {
                if !n.is_empty() { goal_text = format!("{goal_text} 插件名:{n}"); }
            }
            let rounds = v.get("rounds").and_then(Json::as_f64).map(|x| x as usize).unwrap_or(3);
            let timeout = v.get("timeout_ms").and_then(Json::as_f64).map(|x| x as u64).unwrap_or(90_000);
            let g = evolve::Goal { id: s(&v, "agenda_id"), goal: goal_text,
                tried: arr_str(&v, "tried"), blocker: s(&v, "blocker"), hint: s(&v, "hint") };
            let out = evolve::evolve(&ctx.env, &g, rounds, timeout);
            (200, ok(out.to_json()))
        }
        ("POST", "/evolve/next") => {
            // 从 ΔState 取最该做的一条，直接跑成长循环
            let rounds = v.get("rounds").and_then(Json::as_f64).map(|x| x as usize).unwrap_or(3);
            match evolve::next_goal(&ctx.env) {
                None => (200, ok(Json::Str("no pending agenda".into()))),
                Some(g) => {
                    let out = evolve::evolve(&ctx.env, &g, rounds, 90_000);
                    (200, ok(out.to_json()))
                }
            }
        }

        // ---- 无人值守自主循环 ----
        ("GET", "/autonomy/status") => (200, ok(ctx.autonomy.status())),
        ("POST", "/autonomy/start") => {
            if let Some(s) = v.get("interval_secs").and_then(Json::as_f64) { ctx.autonomy.set_interval(s as u64); }
            if let Some(r) = v.get("rounds").and_then(Json::as_f64) { ctx.autonomy.set_rounds(r as usize); }
            // 需要一个 Arc<Ctx>：route() 只拿到 &Ctx，所以由 serve() 在启动时自动起；
            // 这里返回当前状态并提示。真正起线程在 serve()。
            let mut r = ctx.autonomy.status();
            r.set("hint", Json::Str("ticker 由进程启动时自动拉起；用 /autonomy/once 可同步跑一轮验证".into()));
            (200, ok(r))
        }
        ("POST", "/autonomy/once") => {
            let rounds = v.get("rounds").and_then(Json::as_f64).map(|x| x as usize).unwrap_or(ctx.autonomy.rounds());
            (200, ok(crate::autonomy::once(&ctx.env, ctx, rounds)))
        }

        _ => (404, bad(format!("no route: {method} {path_only}"))),
    }
}

fn query_param(q: &str, k: &str) -> Option<String> {
    for pair in q.split('&') {
        if let Some((a, b)) = pair.split_once('=') {
            if a == k { return Some(b.to_string()); }
        }
    }
    None
}

pub fn serve(ctx: Arc<Ctx>, addr: &str) -> std::io::Result<()> {
    let listener = TcpListener::bind(addr)?;
    println!("[qqbot-rs] sidecar listening on http://{addr}");
    // 无人值守自成长循环：进程一活就自己跑，不依赖任何外部请求。
    // RS_AUTONOMY_AUTO=0 可关（测试/临时用途）。
    if std::env::var("RS_AUTONOMY_AUTO").as_deref() != Ok("0") {
        let c = ctx.clone();
        let started = c.autonomy.start(c.clone());
        println!("[qqbot-rs] autonomy ticker started={started} interval={}s rounds={}",
            c.autonomy.interval_secs(), c.autonomy.rounds());
    }
    for stream in listener.incoming() {
        match stream {
            Ok(s) => {
                let c = ctx.clone();
                std::thread::spawn(move || { let _ = handle(s, &c); });
            }
            Err(e) => eprintln!("[qqbot-rs] accept: {e}"),
        }
    }
    Ok(())
}

fn handle(mut stream: TcpStream, ctx: &Ctx) -> std::io::Result<()> {
    let _ = stream.set_read_timeout(Some(Duration::from_secs(10)));
    let _ = stream.set_write_timeout(Some(Duration::from_secs(10)));
    let peer = stream.peer_addr().ok();
    let mut rd = BufReader::new(stream.try_clone()?);
    let mut line = String::new();
    if rd.read_line(&mut line)? == 0 { return Ok(()); }
    let mut parts = line.trim_end().split_whitespace();
    let method = parts.next().unwrap_or("").to_string();
    let path = parts.next().unwrap_or("/").to_string();
    let mut len = 0usize;
    loop {
        let mut h = String::new();
        if rd.read_line(&mut h)? == 0 { break; }
        if h == "\r\n" || h == "\n" || h.trim().is_empty() { break; }
        if let Some((k, v)) = h.split_once(':') {
            if k.trim().eq_ignore_ascii_case("content-length") {
                len = v.trim().parse().unwrap_or(0).min(1 << 20);
            }
        }
    }
    let mut buf = vec![0u8; len];
    if len > 0 { rd.read_exact(&mut buf)?; }
    let body = String::from_utf8_lossy(&buf).into_owned();
    let (status, payload) = route(&method, &path, &body, ctx);
    let out = payload.dump();
    let reason = match status { 200 => "OK", 400 => "Bad Request", 404 => "Not Found", _ => "Error" };
    let resp = format!(
        "HTTP/1.1 {status} {reason}\r\nContent-Type: application/json; charset=utf-8\r\nContent-Length: {}\r\nConnection: close\r\nAccess-Control-Allow-Origin: *\r\n\r\n{}",
        out.as_bytes().len(), out
    );
    stream.write_all(resp.as_bytes())?;
    if let Some(p) = peer { let _ = p; }
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;

    fn ctx() -> Ctx { Ctx::test_ctx() }

    #[test]
    fn health_ok() {
        let (st, v) = route("GET", "/healthz", "", &ctx());
        assert_eq!(st, 200);
        assert_eq!(v.get("ok").unwrap().as_bool(), Some(true));
    }

    #[test]
    fn tools_schema_shape() {
        let (st, v) = route("GET", "/tools", "", &ctx());
        assert_eq!(st, 200);
        let a = v.get("result").unwrap().as_arr().unwrap();
        assert!(a.len() >= 7);
        for t in a {
            assert_eq!(t.get("type").unwrap().as_str(), Some("function"));
            let f = t.get("function").unwrap();
            assert!(f.get("name").unwrap().as_str().unwrap().starts_with("rs_"));
            assert_eq!(f.get("parameters").unwrap().get("type").unwrap().as_str(), Some("object"));
        }
    }

    #[test]
    fn normalize_endpoint_repairs_dsml() {
        let body = r#"{"content":"查一下<tool_call>rs_exec\n{\"program\":\"uname\"}<｜｜DSML｜｜ parameter>"}"#;
        let (st, v) = route("POST", "/normalize", body, &ctx());
        assert_eq!(st, 200);
        let r = v.get("result").unwrap();
        assert_eq!(r.get("content").unwrap().as_str(), Some("查一下"));
        assert_eq!(r.get("tool_calls").unwrap().as_arr().unwrap().len(), 1);
    }

    #[test]
    fn normalize_endpoint_detects_empty_residue() {
        let body = r#"{"content":"<｜｜DSML｜｜ calls>"}"#;
        let (_, v) = route("POST", "/normalize", body, &ctx());
        let r = v.get("result").unwrap();
        assert_eq!(r.get("saw_marker").unwrap().as_bool(), Some(true));
        assert_eq!(r.get("content").unwrap().as_str(), Some(""));
    }

    #[test]
    fn standard_tool_calls_pass_through() {
        let body = r#"{"content":"<tool_call>x\n{}</tool_call>","tool_calls":[{"id":"c1","name":"plugin_list","arguments":{}}]}"#;
        let (_, v) = route("POST", "/normalize", body, &ctx());
        let r = v.get("result").unwrap();
        let cs = r.get("tool_calls").unwrap().as_arr().unwrap();
        assert_eq!(cs.len(), 1);
        assert_eq!(cs[0].get("id").unwrap().as_str(), Some("c1"));
    }

    #[test]
    fn exec_endpoint_blocks_bad_program() {
        let (st, v) = route("POST", "/exec", r#"{"program":"rm","args":["-rf","/"]}"#, &ctx());
        assert_eq!(st, 200);
        let r = v.get("result").unwrap();
        assert_eq!(r.get("ok").unwrap().as_bool(), Some(false));
        assert!(r.get("error").unwrap().as_str().unwrap().contains("whitelist"));
    }

    #[test]
    fn agenda_lifecycle() {
        let c = ctx();
        let (_, v) = route("POST", "/state/agenda", r#"{"goal":"搞清空正文","blocker":"预算","hint":"换短system"}"#, &c);
        let id = v.get("result").unwrap().as_str().unwrap().to_string();
        assert!(id.starts_with("a-"));
        let (_, v) = route("GET", "/state/next", "", &c);
        let r = v.get("result").unwrap();
        assert_eq!(r.get("goal").unwrap().as_str(), Some("搞清空正文"));
        assert!(r.get("prompt").unwrap().as_str().unwrap().contains("上轮没做完"));
        route("POST", "/state/done", &format!(r#"{{"id":"{id}"}}"#), &c);
        let (_, v) = route("GET", "/state/next", "", &c);
        assert_eq!(v.get("result").unwrap(), &Json::Null);
    }

    #[test]
    fn traces_endpoint_with_n() {
        let c = ctx();
        for i in 0..3 {
            route("POST", "/state/trace", &format!(r#"{{"kind":"evolve","why":"w{i}"}}"#), &c);
        }
        let (_, v) = route("GET", "/state/traces?n=2", "", &c);
        assert_eq!(v.get("result").unwrap().as_arr().unwrap().len(), 2);
    }

    #[test]
    fn queue_endpoints() {
        let c = ctx();
        route("POST", "/queue/push", r#"{"priority":"low","text":"自省"}"#, &c);
        route("POST", "/queue/push", r#"{"priority":"user","text":"在吗","key":"private:1"}"#, &c);
        let (_, v) = route("GET", "/queue/stats", "", &c);
        let r = v.get("result").unwrap();
        assert_eq!(r.get("hi").unwrap().as_f64(), Some(1.0));
        assert_eq!(r.get("lo").unwrap().as_f64(), Some(1.0));
        // 用户优先
        assert_eq!(c.queue.recv().unwrap().kind, Kind::User);
    }

    #[test]
    fn bad_json_and_unknown_route() {
        let c = ctx();
        let (st, _) = route("POST", "/normalize", "{oops", &c);
        assert_eq!(st, 400);
        let (st, _) = route("GET", "/nope", "", &c);
        assert_eq!(st, 404);
    }

    #[test]
    fn evolve_requires_goal() {
        let c = ctx();
        let (st, v) = route("POST", "/evolve", "{}", &c);
        assert_eq!(st, 400);
        assert!(v.get("error").unwrap().as_str().unwrap().contains("goal"));
    }

    #[test]
    fn evolve_health_shape() {
        // 三个依赖都指向不可达端口，应返回全 false 而不是 panic / 500
        let c = ctx();
        let (st, v) = route("GET", "/evolve/health", "", &c);
        assert_eq!(st, 200);
        let r = v.get("result").unwrap();
        assert_eq!(r.get("gateway").unwrap().as_bool(), Some(false));
        assert_eq!(r.get("cordis").unwrap().as_bool(), Some(false));
        assert_eq!(r.get("state").unwrap().as_bool(), Some(false));
        assert_eq!(r.get("gateway_key_set").unwrap().as_bool(), Some(false));
    }

    #[test]
    fn tools_include_rs_evolve() {
        let c = ctx();
        let (_, v) = route("GET", "/tools", "", &c);
        let names: Vec<&str> = v.get("result").unwrap().as_arr().unwrap()
            .iter().filter_map(|t| t.get("function").unwrap().get("name").unwrap().as_str()).collect();
        assert!(names.contains(&"rs_evolve"));
        assert!(names.contains(&"rs_autonomy_once"));
        assert!(names.len() >= 10);
    }

    #[test]
    fn autonomy_status_and_once() {
        let c = ctx();
        let (st, v) = route("GET", "/autonomy/status", "", &c);
        assert_eq!(st, 200);
        let r = v.get("result").unwrap();
        assert_eq!(r.get("running").unwrap().as_bool(), Some(false));
        assert_eq!(r.get("interval_secs").unwrap().as_f64(), Some(3600.0));
        // 空 agenda + 依赖不可达 → ideate 返回 None，应优雅 idle
        let (st, v) = route("POST", "/autonomy/once", "{}", &c);
        assert_eq!(st, 200);
        assert_eq!(v.get("result").unwrap().get("source").unwrap().as_str(), Some("idle"));
    }
}

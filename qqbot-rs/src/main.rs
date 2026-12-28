//! main.rs —— qqbot-rs 入口。
//!
//!   qqbot-rs --selftest            跑内置回归（不开端口）
//!   qqbot-rs --evolve "需求"       一次性跑自成长链路（连本机网关/Cordis）
//!   qqbot-rs --addr 127.0.0.1:8093 --data ./data
//!
//! 设计定位：**独立 sidecar，不替换、不回滚 Go bot**。Go 侧继续跑 8090 主链路，
//! 通过 8093 按需调用这里的底层能力（见 README.md 的接入段）。
//! 凭据从环境变量 RS_GATEWAY_KEY 读，不落盘、不进仓库。

mod json;
mod toolcall;
mod state;
mod queue;
mod exec;
mod httpc;
mod evolve;
mod autonomy;
mod sidecar;

use std::path::PathBuf;
use std::sync::Arc;

fn main() {
    let args: Vec<String> = std::env::args().skip(1).collect();

    if args.iter().any(|a| a == "--version" || a == "-V") {
        println!("qqbot-rs {} ({})", env!("CARGO_PKG_VERSION"), std::env::consts::ARCH);
        return;
    }
    if args.iter().any(|a| a == "--selftest") {
        selftest();
        return;
    }
    if let Some(goal_text) = arg_value(&args, "--evolve") {
        let env = httpc::Env::from_env();
        let goal = evolve::Goal { id: String::new(), goal: goal_text,
            tried: vec![], blocker: String::new(), hint: String::new() };
        let rounds = arg_value(&args, "--rounds").and_then(|x| x.parse().ok()).unwrap_or(3usize);
        let out = evolve::evolve(&env, &goal, rounds, 90_000);
        println!("{}", out.to_json().dump());
        if !out.ok { std::process::exit(1); }
        return;
    }

    let addr = arg_value(&args, "--addr").unwrap_or_else(|| "127.0.0.1:8093".into());
    let data = arg_value(&args, "--data");
    let dir: Option<PathBuf> = data.map(PathBuf::from);
    if let Some(d) = &dir {
        if let Err(e) = std::fs::create_dir_all(d) {
            eprintln!("[qqbot-rs] create data dir {}: {e}", d.display());
        }
    }
    let ctx = Arc::new(sidecar::Ctx::new(dir));
    if let Err(e) = sidecar::serve(ctx, &addr) {
        eprintln!("[qqbot-rs] serve failed: {e}");
        std::process::exit(1);
    }
}

fn arg_value(args: &[String], key: &str) -> Option<String> {
    let mut it = args.iter();
    while let Some(a) = it.next() {
        if a == key { return it.next().cloned(); }
        if let Some(v) = a.strip_prefix(&format!("{key}=")) { return Some(v.to_string()); }
    }
    None
}

/// 无测试框架依赖的自检：直接调纯函数，失败即退出码 1。
/// 交叉编译到手机后可以 `./qqbot-rs --selftest` 先验一遍再接 sidecar。
fn selftest() {
    let mut pass = 0;
    let mut fail = 0;
    macro_rules! check {
        ($name:expr, $cond:expr) => {{
            if $cond { pass += 1; println!("  ok   {}", $name); }
            else { fail += 1; println!("  FAIL {}", $name); }
        }};
    }

    println!("[qqbot-rs] selftest");

    // 1. JSON
    {
        let mut o = json::Json::obj();
        o.set("名字", json::Json::Str("法厄同".into()));
        o.set("n", json::Json::Num(42.0));
        let s = o.dump();
        check!("json roundtrip 中文/数字", json::parse(&s).unwrap() == o);
        check!("json 拒绝坏输入", json::parse("{").is_err());
        let v = json::parse(r#"{"s":"\u4f60\u597d"}"#).unwrap();
        check!("json unicode 转义", v.get("s").unwrap().as_str() == Some("你好"));
    }

    // 2. DSML / tool_call 归一化 —— Go 侧「……」的根因
    {
        let cases: &[(&str, &str, usize, &str)] = &[
            ("纯正文", "在 本王一直都在。", 0, "在 本王一直都在。"),
            ("标准 XML", "<tool_call>run_shell\n{\"command\":\"which adb\"}</tool_call>", 1, ""),
            ("DSML 尾巴", "先查一下<tool_call>rewrite_self\n{\"content\":\"我叫阿黑\"}<｜｜DSML｜｜ parameter>\n</｜｜DSML｜｜ invoke>", 1, "先查一下"),
            ("嵌套花括号", "<tool_call>plugin_write\n{\"name\":\"x\",\"code\":\"const o={a:1}; // }\"}</tool_call>", 1, ""),
            ("全残留空正文", "<｜｜DSML｜｜ calls>", 0, ""),
            ("坏参数剥标签", "<tool_call>x\n{not json}</tool_call>", 0, ""),
            ("多次调用", "好<tool_call>a\n{}</tool_call>中间<tool_call>b\n{\"n\":2}</tool_call>尾", 2, "好中间尾"),
        ];
        for (name, input, want_calls, want_content) in cases {
            let n = toolcall::parse_text(input);
            check!(&format!("normalize/{name}/calls"), n.calls.len() == *want_calls);
            check!(&format!("normalize/{name}/content"), n.content == *want_content);
            check!(&format!("normalize/{name}/no-leak"), !n.content.contains("tool_call") && !n.content.contains("DSML"));
        }
        let marker = toolcall::parse_text("<｜｜DSML｜｜ calls>");
        check!("normalize/saw_marker 可判空", marker.saw_marker && marker.content.is_empty());
    }

    // 3. 受控执行
    {
        let mut bad = json::Json::obj();
        bad.set("program", json::Json::Str("rm".into()));
        check!("exec/白名单拦截", !exec::run_json(&bad).ok);

        let mut good = json::Json::obj();
        good.set("program", json::Json::Str("echo".into()));
        good.set("args", json::Json::Arr(vec![json::Json::Str("法厄同".into())]));
        let r = exec::run_json(&good);
        check!("exec/echo 可执行", r.ok && r.stdout.contains("法厄同"));

        let mut inj = json::Json::obj();
        inj.set("program", json::Json::Str("echo".into()));
        inj.set("args", json::Json::Arr(vec![json::Json::Str("hi; rm -rf /".into())]));
        check!("exec/危险参数拦截", !exec::run_json(&inj).ok);
    }

    // 4. ΔState
    {
        let s = state::State::open(None);
        let id = s.add_agenda("搞清空正文", "预算到点", "换短 system", vec!["probe xhigh".into()]);
        check!("state/agenda 写入", !id.is_empty());
        check!("state/同目标去重", s.add_agenda("搞清空正文", "", "", vec![]).is_empty());
        let it = s.next_open().unwrap();
        check!("state/next_open", it.goal == "搞清空正文");
        check!("state/prompt 含续做", it.prompt().contains("上轮没做完"));
        s.done(&id);
        check!("state/done 后无待办", s.next_open().is_none());
        for i in 0..3 { s.trace("evolve", "k", &format!("w{i}"), "", vec![]); }
        check!("state/trace 有痕迹", s.recent_traces(10).len() == 3);
    }

    // 5. 优先队列
    {
        let q = queue::LoopQueue::new(4, 2);
        q.push_low(queue::Signal::reflective(queue::Kind::SelfThink, "k", vec![], ""));
        q.push_user(queue::Signal::user("private:1", "在吗"));
        check!("queue/用户优先", q.recv().unwrap().kind == queue::Kind::User);
        check!("queue/低优先仍在", q.recv().unwrap().kind == queue::Kind::SelfThink);
        let q2 = queue::LoopQueue::new(1, 1);
        q2.push_low(queue::Signal::reflective(queue::Kind::Agenda, "k", vec![], ""));
        check!("queue/低优先满则丢", !q2.push_low(queue::Signal::reflective(queue::Kind::Agenda, "k", vec![], "")));
    }

    // 6. sidecar 路由（test_ctx 不读环境变量，自检与机器状态无关）
    {
        let c = sidecar::Ctx::test_ctx();
        let (st, v) = sidecar::route("GET", "/healthz", "", &c);
        check!("route/healthz", st == 200 && v.get("ok").unwrap().as_bool() == Some(true));
        let (st, v) = sidecar::route("GET", "/tools", "", &c);
        check!("route/tools 暴露 rs_ 工具", st == 200 && v.get("result").unwrap().as_arr().unwrap().len() >= 10);
        let (st, v) = sidecar::route("POST", "/normalize", r#"{"content":"查一下<tool_call>rs_exec\n{\"program\":\"uname\"}<｜｜DSML｜｜ parameter>"}"#, &c);
        let r = v.get("result").unwrap();
        check!("route/normalize 修 DSML", st == 200 && r.get("content").unwrap().as_str() == Some("查一下") && r.get("tool_calls").unwrap().as_arr().unwrap().len() == 1);
        let (st, _) = sidecar::route("POST", "/normalize", "{oops", &c);
        check!("route/坏 JSON 400", st == 400);
        let (st, _) = sidecar::route("GET", "/nope", "", &c);
        check!("route/未知 404", st == 404);
        let (st, _) = sidecar::route("POST", "/evolve", "{}", &c);
        check!("route/evolve 缺 goal 400", st == 400);
        let (st, v) = sidecar::route("GET", "/evolve/health", "", &c);
        check!("route/evolve/health 不 panic", st == 200 && v.get("result").unwrap().get("cordis").unwrap().as_bool() == Some(false));
        let (st, v) = sidecar::route("GET", "/autonomy/status", "", &c);
        check!("route/autonomy/status", st == 200 && v.get("result").unwrap().get("running").unwrap().as_bool() == Some(false));
        let (st, v) = sidecar::route("POST", "/autonomy/once", "{}", &c);
        check!("route/autonomy/once 空议程优雅跳过", st == 200 && v.get("result").unwrap().get("source").unwrap().as_str() == Some("idle"));
    }

    // 7. 自成长纯函数：代码提取 / 插件命名
    {
        check!("evolve/围栏提取", evolve::extract_code("说明\n```js\nexport const meta = { name: 'x' }\n```\n完") == "export const meta = { name: 'x' }");
        check!("evolve/裸代码提取", evolve::extract_code("export function apply(){}") == "export function apply(){}");
        let g = evolve::Goal { id: "a-1".into(), goal: "报时工具 插件名:clock".into(), tried: vec![], blocker: "".into(), hint: "".into() };
        let e = evolve::evolve(&httpc::Env {
            gateway: "http://127.0.0.1:1/v1".into(), gateway_key: String::new(),
            model: "t".into(), cordis: "http://127.0.0.1:1".into(), self_addr: "http://127.0.0.1:1".into(),
        }, &g, 1, 1000);
        check!("evolve/依赖不可达时优雅失败", !e.ok && e.rounds == 1 && e.reason.contains("没跑通"));
    }

    println!("[qqbot-rs] selftest: {pass} passed, {fail} failed");
    if fail > 0 { std::process::exit(1); }
}

#[cfg(test)]
mod tests {
    use super::*;
    #[test]
    fn arg_value_forms() {
        let a = vec!["--addr".into(), "0.0.0.0:9000".into()];
        assert_eq!(arg_value(&a, "--addr"), Some("0.0.0.0:9000".into()));
        let b = vec!["--addr=127.0.0.1:1".into()];
        assert_eq!(arg_value(&b, "--addr"), Some("127.0.0.1:1".into()));
        assert_eq!(arg_value(&a, "--data"), None);
    }
}

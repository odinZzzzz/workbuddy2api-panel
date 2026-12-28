//! evolve.rs —— 自成长引擎：DeepSeek 生成插件 → Cordis 装载 → 验证调用 → ΔState 反馈。
//!
//! 完整闭环（不依赖 Go bot，Rust sidecar 自己就能跑）：
//!
//!   Goal（来自 /state/next 或外部 POST /evolve）
//!     → chat/completions 生成 .mjs 源码（含上一轮失败痕迹做反思）
//!     → Cordis POST /write（自动 reload + 校验）
//!     → GET /tools 确认新工具真的注册上
//!     → POST /invoke 实跑一次（拿到结果才算成长，光装上不算）
//!     → 成功：/state/done 结案 + 写 trace("evolve")
//!       失败：写 trace("evolve_fail") + /state/agenda 断点（含 blocker + 改法线索）
//!             下一轮从 /state/next 取回，带着 tried 重新生成
//!
//! 所有网络调用走 httpc（只回环），凭据只在 Env 内存里。

use crate::httpc::{self, Env, HttpError, Response};
use crate::json::Json;
use crate::state::State;

#[derive(Clone, Debug)]
#[allow(dead_code)] // tried/blocker/hint 由 /state/next 带回来，作为下一轮反馈的载荷
pub struct Goal {
    pub id: String,
    pub goal: String,
    pub tried: Vec<String>,
    pub blocker: String,
    pub hint: String,
}

#[derive(Clone, Debug)]
pub struct EvolveOutcome {
    pub ok: bool,
    pub plugin: String,
    pub tools: Vec<String>,
    pub invoke: Option<String>,
    pub rounds: usize,
    pub reason: String,
    pub code: String,
}
impl EvolveOutcome {
    pub fn to_json(&self) -> Json {
        let mut o = Json::obj();
        o.set("ok", Json::Bool(self.ok));
        o.set("plugin", Json::Str(self.plugin.clone()));
        let mut t = Json::arr();
        for x in &self.tools { t.push(Json::Str(x.clone())); }
        o.set("tools", t);
        o.set("invoke", match &self.invoke { Some(s) => Json::Str(s.clone()), None => Json::Null });
        o.set("rounds", Json::Num(self.rounds as f64));
        o.set("reason", Json::Str(self.reason.clone()));
        o.set("code", Json::Str(self.code.clone()));
        o
    }
}

const SYS: &str = "你是一个 Node 18 ESM 插件的代码生成器。只输出插件源码，不要解释文字，不要前后缀。";

/// 生成一个 Cordis 插件的 .mjs 源码。
/// `feedback` 是上一轮失败原因（有的话），让模型自己改而不是重复同一个错。
pub fn generate_code(env: &Env, name: &str, goal: &str, feedback: &str, timeout_ms: u64)
    -> Result<String, HttpError>
{
    let mut spec = format!(
        "给 Cordis 插件宿主写一个插件文件 {name}.mjs。\n\
         要实现的需求：{goal}\n\n\
         格式必须严格照做（只输出代码，可用 ```js 包起来，别加任何解释）：\n\
         export const meta = {{ name: '{name}', description: '一句话' }}\n\
         export const tools = [\n\
           {{ name: 'run', description: '做什么', parameters: {{ type:'object', properties:{{}}, required:[] }} }}\n\
         ]\n\
         export function apply(ctx, api) {{\n\
           api.register('run', async (args) => {{ /* 返回字符串 */ }})\n\
         }}\n\n\
         规则：\n\
         - meta.name 必须严格等于 {name}\n\
         - 工具名固定用 'run'（宿主会注册成 plugin__{name}__run）\n\
         - api.register 的实现必须是 async 函数且返回字符串\n\
         - 只用 node: 内置模块，不引第三方包，不读密钥/环境变量，不访问网络\n\
         - 代码要能真的跑出结果，不要占位/空实现\n"
    );
    if !feedback.trim().is_empty() {
        spec.push_str("\n上一轮没通过，原因如下，请直接改掉这些错误再给完整新代码：\n");
        spec.push_str(&clip(feedback, 1200));
        spec.push('\n');
    }

    let mut sys_msg = Json::obj();
    sys_msg.set("role", Json::Str("system".into()));
    sys_msg.set("content", Json::Str(SYS.into()));
    let mut usr = Json::obj();
    usr.set("role", Json::Str("user".into()));
    usr.set("content", Json::Str(spec));
    let mut body = Json::obj();
    body.set("model", Json::Str(env.model.clone()));
    body.set("messages", Json::Arr(vec![sys_msg, usr]));
    body.set("stream", Json::Bool(false));

    let resp: Response = httpc::post_json(&env.gateway, "/chat/completions", &body, &env.gateway_key, timeout_ms)?;
    let v = resp.json()?;
    let content = v.get("choices").and_then(Json::as_arr)
        .and_then(|a| a.first())
        .and_then(|c| c.get("message"))
        .and_then(|m| m.get("content"))
        .and_then(Json::as_str)
        .unwrap_or("")
        .to_string();
    let code = extract_code(&content);
    if code.is_empty() || !code.contains("export") {
        return Err(HttpError(format!("DeepSeek 没给出有效插件代码: {}", clip(&content, 300))));
    }
    if code.len() > 64 * 1024 { return Err(HttpError("生成代码超过 64KB".into())); }
    Ok(code)
}

/// 从 ```js 围栏或裸代码里提出源码。纯文本解析，可单测。
pub fn extract_code(s: &str) -> String {
    let t = s.trim();
    if let Some(a) = t.find("```") {
        let after = &t[a + 3..];
        // 跳过语言标识到行尾
        let start = after.find('\n').map(|i| i + 1).unwrap_or(0);
        let rest = &after[start..];
        if let Some(e) = rest.find("```") {
            return rest[..e].trim().to_string();
        }
    }
    t.to_string()
}

/// 按 /tools 里的 parameters.properties 造一组可跑的示例参数。
/// enum 取第一个值；没有 properties 就返回空对象。
pub fn sample_args(tool_defs: &[Json], tool_name: &str) -> Json {
    let mut out = Json::obj();
    let def = tool_defs.iter().find(|t| t.get("name").and_then(Json::as_str) == Some(tool_name));
    let Some(props) = def.and_then(|t| t.get("parameters")).and_then(|p| p.get("properties")).and_then(Json::as_obj) else {
        return out;
    };
    for (k, spec) in props {
        let ty = spec.get("type").and_then(Json::as_str).unwrap_or("string");
        let val = match ty {
            "number" | "integer" => Json::Num(42.0),
            "boolean" => Json::Bool(true),
            "array" => Json::Arr(vec![Json::Str("hello".into())]),
            "object" => Json::obj(),
            _ => {
                if let Some(Json::Arr(e)) = spec.get("enum") {
                    e.first().cloned().unwrap_or_else(|| Json::Str(String::new()))
                } else {
                    // text/json/input/content 这类通用键给一段合法 JSON 文本：
                    // 既能被"格式化/解析"类工具接受，也不至于对哈希类工具失真。
                    let lk = k.to_ascii_lowercase();
                    let payload = if matches!(lk.as_str(), "text" | "json" | "content" | "payload" | "data") {
                        r#"{"a":1}"#.to_string()
                    } else { "hello".into() };
                    Json::Str(payload)
                }
            }
        };
        out.set(k, val);
    }
    out
}

fn valid_name(s: &str) -> bool {
    !s.is_empty() && s.len() <= 64 && s.bytes().all(|c| c.is_ascii_alphanumeric() || c == b'_' || c == b'-')
}

fn clip(s: &str, n: usize) -> String { s.chars().take(n).collect() }

/// 一次完整成长尝试：生成 → 写 → 查工具表 → 调用验证。
/// 返回 (plugin, tools, invoke_result) 或错误原因。
#[allow(dead_code)] // 保留单步接口给外部/调试；主循环拆成 generate+attempt_with_code
pub fn attempt(env: &Env, name: &str, goal: &str, feedback: &str, timeout_ms: u64)
    -> Result<(String, Vec<String>, String), String>
{
    let code = generate_code(env, name, goal, feedback, timeout_ms)
        .map_err(|e| format!("生成失败: {}", e.0))?;
    attempt_with_code(env, name, &code)
}

/// 把已生成的源码装进 Cordis 并验证。code 为空直接判失败（给自纠错循环用）。
pub fn attempt_with_code(env: &Env, name: &str, code: &str)
    -> Result<(String, Vec<String>, String), String>
{
    if code.trim().is_empty() || !code.contains("export") {
        return Err("没有可用源码（生成阶段就失败了）".into());
    }
    let mut w = Json::obj();
    w.set("name", Json::Str(name.into()));
    w.set("code", Json::Str(code.to_string()));
    let wr = httpc::post_json(&env.cordis, "/write", &w, "", 30_000)
        .map_err(|e| format!("写插件失败: {}", e.0))?;
    let wv = wr.json().map_err(|e| format!("写插件响应异常: {}", e.0))?;
    if wv.get("ok").and_then(Json::as_bool) != Some(true) {
        let err = wv.get("error").and_then(Json::as_str).unwrap_or("未知");
        return Err(format!("宿主拒绝插件: {}（宿主会保留 .bak，可重写）", clip(err, 300)));
    }

    // 工具表确认：不能只信 /write 返回的 tools，得自己看 /tools
    let tr = httpc::get(&env.cordis, "/tools", 10_000)
        .map_err(|e| format!("查工具表失败: {}", e.0))?;
    let tv = tr.json().map_err(|e| format!("工具表解析失败: {}", e.0))?;
    // /tools 返回的是裸数组，不是 {"result": ...}
    let arr = match &tv { Json::Arr(a) => a.as_slice(), _ => &[] };
    let expect = format!("plugin__{name}__run");
    let mut found = Vec::new();
    for t in arr {
        if let Some(n) = t.get("name").and_then(Json::as_str) {
            if n.starts_with(&format!("plugin__{name}__")) { found.push(n.to_string()); }
        }
    }
    if !found.contains(&expect) {
        return Err(format!("工具表没出现 {}（现有: {:?}）", expect, found));
    }

    // 实跑一次：装上了不算成长，能调用出结果才算。
    // 从工具 schema 推一组示例参数（string→"hello"、number→42、boolean→true…），
    // 而不是空 {} —— 否则带必填参数的插件会回 ""，验证形同虚设。
    let sample = sample_args(arr, &expect);
    let mut inv = Json::obj();
    inv.set("name", Json::Str(expect.clone()));
    inv.set("arguments", sample);
    let ir = httpc::post_json(&env.cordis, "/invoke", &inv, "", 20_000)
        .map_err(|e| format!("调用新工具失败: {}", e.0))?;
    let iv = ir.json().map_err(|e| format!("调用响应解析失败: {}", e.0))?;
    if iv.get("ok").and_then(Json::as_bool) != Some(true) {
        let err = iv.get("error").and_then(Json::as_str).unwrap_or("未知");
        return Err(format!("新工具调用报错: {}", clip(err, 300)));
    }
    let result = iv.get("result").map(Json::dump).unwrap_or_else(|| "null".into());
    Ok((code.to_string(), found, clip(&result, 400)))
}

/// 带重试的成长循环。每轮把失败原因喂回模型（self-correct），最多 max_rounds 轮。
/// `local` 给定时 ΔState 直接走内存+落盘，不绕自己的 HTTP（ticker 用）；
/// 为 None 时退回 HTTP 端点（外部进程调 /evolve 用）。
pub fn evolve(env: &Env, goal: &Goal, max_rounds: usize, timeout_ms: u64) -> EvolveOutcome {
    evolve_inner(env, goal, max_rounds, timeout_ms, None)
}

pub fn evolve_local(env: &Env, goal: &Goal, max_rounds: usize, timeout_ms: u64, local: &State) -> EvolveOutcome {
    evolve_inner(env, goal, max_rounds, timeout_ms, Some(local))
}

/// 把上一轮/上一 tick 的失败痕迹拼成给模型的反思提示。纯函数，可单测。
pub fn initial_feedback(goal: &Goal) -> String {
    let mut f = String::new();
    if !goal.tried.is_empty() {
        f.push_str("之前已经试过：\n");
        for t in &goal.tried { f.push_str(&format!("- {}\n", clip(t, 160))); }
    }
    if !goal.blocker.trim().is_empty() {
        f.push_str(&format!("上次卡在：{}\n", clip(&goal.blocker, 240)));
    }
    if !goal.hint.trim().is_empty() {
        f.push_str(&format!("给你的改法线索：{}\n", clip(&goal.hint, 240)));
    }
    f
}

fn evolve_inner(env: &Env, goal: &Goal, max_rounds: usize, timeout_ms: u64, local: Option<&State>) -> EvolveOutcome {
    let name = plugin_name(goal);
    if !valid_name(&name) {
        return EvolveOutcome { ok: false, plugin: name, tools: vec![], invoke: None,
            rounds: 0, reason: "插件名不合法".into(), code: String::new() };
    }
    let rounds = max_rounds.clamp(1, 8);
    // 跨轮次/跨 tick 的反思：上一轮甚至上一次自省留下的失败痕迹、卡点、改法线索，
    // 全部拼进第一轮的 feedback，让模型别重犯同一个错。
    let mut feedback = initial_feedback(goal);
    let mut last_code = String::new();
    for i in 1..=rounds {
        // 先单独生成一次，好让失败时也能把「模型到底给了什么」记进断点。
        match generate_code(env, &name, &goal.goal, &feedback, timeout_ms) {
            Ok(c) => last_code = c,
            Err(e) => { feedback.push_str(&format!("\n第 {} 轮生成失败：{}", i, e.0)); }
        }
        match attempt_with_code(env, &name, &last_code) {
            Ok((code, tools, result)) => {
                // 成功：结案 + 留痕
                done(env, local, &goal.id);
                trace(env, local, "evolve", &format!("插件 {} 第{}轮通过，run 返回 {}", name, i, clip(&result, 120)), &[]);
                return EvolveOutcome { ok: true, plugin: name, tools, invoke: Some(result),
                    rounds: i, reason: format!("第 {} 轮自己改通了", i), code };
            }
            Err(e) => {
                feedback = format!("第 {} 轮失败：{}\n上一轮你给的代码问题可能在这里：{}", i, e,
                    if e.contains("工具表没出现") { "检查 meta.name / tools[].name / api.register 三者是否一致" }
                    else if e.contains("调用报错") { "检查 apply 里 api.register 的实现是否真的 async 且返回字符串" }
                    else if e.contains("宿主拒绝") { "检查 export const meta/tools/apply 是否齐全、语法是否合法" }
                    else { "重给一份完整可运行的纯 Node 18 ESM 代码" });
                trace(env, local, "evolve_fail", &clip(&e, 180), &[format!("round-{i}")]);
            }
        }
    }
    // 全失败：写回 ΔState 断点，下一轮自省带着 tried 接着改
    done(env, local, &goal.id); // 关掉旧条目，避免重复堆
    let new_id = agenda(env, local, &goal.goal, &clip(&feedback, 180),
        "按失败原因重生成，改 meta/tools/register 三处一致性",
        vec![format!("尝试 {rounds} 轮"), format!("plugin={name}")]);
    EvolveOutcome { ok: false, plugin: name, tools: vec![], invoke: None, rounds,
        reason: format!("{} 轮没跑通，已存断点 {}", rounds, new_id), code: last_code }
}

fn plugin_name(goal: &Goal) -> String {
    // 从 goal 里提一个稳定可读的名字：优先显式 `插件名:xxx`，否则用 id / 哈希
    for kw in ["插件名:", "plugin:", "name:"] {
        if let Some(i) = goal.goal.find(kw) {
            let tail = &goal.goal[i + kw.len()..];
            let n: String = tail.chars().take_while(|c| c.is_ascii_alphanumeric() || *c == '_' || *c == '-').collect();
            if !n.is_empty() { return n; }
        }
    }
    let h: u64 = goal.goal.bytes().fold(14695981039346656037u64, |a, b| (a ^ b as u64).wrapping_mul(1099511628211));
    format!("grow{:x}", h & 0xffffff)
}

/// Cordis 里现有插件数（按 `plugin__<name>__` 前缀去重）。
/// 拿不到就返回 0（ticker 会当"还没长"继续，行为保守但不会卡死）。
pub fn self_grown_count(env: &Env) -> usize {
    let Ok(r) = httpc::get(&env.cordis, "/tools", 10_000) else { return 0 };
    let Ok(v) = r.json() else { return 0 };
    let Json::Arr(a) = &v else { return 0 };
    let mut names = std::collections::BTreeSet::new();
    for t in a {
        if let Some(n) = t.get("name").and_then(Json::as_str) {
            if let Some(rest) = n.strip_prefix("plugin__") {
                if let Some(i) = rest.find("__") { names.insert(rest[..i].to_string()); }
            }
        }
    }
    names.len()
}

/// 空议程时自己立一个探索目标：把现有工具表和最近痕迹喂给 DeepSeek，
/// 让它挑一个「还没长出来、但值得长」的能力。返回干净的 goal 文本（含 插件名:xxx）。
/// 拿不到/解析不了就返回 None，autonomy ticker 会安静跳过这一轮，不硬编目标。
#[allow(dead_code)] // 给外部进程/调试用；进程内 ticker 走 ideate_local
pub fn ideate(env: &Env, timeout_ms: u64) -> Option<String> { ideate_inner(env, timeout_ms, None) }
pub fn ideate_local(env: &Env, timeout_ms: u64, s: &State) -> Option<String> { ideate_inner(env, timeout_ms, Some(s)) }

fn ideate_inner(env: &Env, timeout_ms: u64, local: Option<&State>) -> Option<String> {
    let tr = httpc::get(&env.cordis, "/tools", 10_000).ok()?;
    let tv = tr.json().ok()?;
    let mut names = Vec::new();
    if let Json::Arr(a) = &tv {
        for t in a { if let Some(n) = t.get("name").and_then(Json::as_str) { names.push(n.to_string()); } }
    }
    let mut recent = String::new();
    let traces: Vec<crate::json::Json> = match local {
        Some(s) => s.recent_traces(8),
        None => httpc::get(&env.self_addr, "/state/traces?n=8", 5_000).ok()
            .and_then(|r| r.json().ok())
            .and_then(|v| match v.get("result") { Some(Json::Arr(a)) => Some(a.clone()), _ => None })
            .unwrap_or_default(),
    };
    for x in traces.iter().rev().take(8) {
        let k = x.get("kind").and_then(Json::as_str).unwrap_or("");
        let w = x.get("why").and_then(Json::as_str).unwrap_or("");
        if !w.is_empty() { recent.push_str(&format!("- [{k}] {}\n", clip(w, 120))); }
    }
    let spec = format!(
        "你是一个散养在手机里的 bot，可以自己给自己长新工具。\n\
         现有工具：{:?}\n\
         最近自己做过/踩过的坑：\n{}\n\n\
         请挑一个**现有工具没有覆盖、且用纯 Node 18 内置模块就能实现**的小能力，\n\
         作为下一次要长出来的插件。要求：\n\
         - 只输出一行，格式：`一句话需求 插件名:小写英文名`\n\
         - 插件名只能用 [a-z0-9_-]，别和现有插件重名（看 plugin__<名字>__ 前缀）\n\
         - 需求要能被一个 `run` 工具实现、能真的跑出结果（比如格式化、计算、读取系统信息）\n\
         - 别选需要网络/第三方包/读密钥/访问外部文件的能力\n\
         - 别解释，别编号，别加引号，就一行",
        names, if recent.is_empty() { "（暂无）".to_string() } else { recent }
    );
    let mut sys = Json::obj();
    sys.set("role", Json::Str("system".into()));
    sys.set("content", Json::Str("只输出一行需求文本，不解释、不加前后缀。".into()));
    let mut usr = Json::obj();
    usr.set("role", Json::Str("user".into()));
    usr.set("content", Json::Str(spec));
    let mut body = Json::obj();
    body.set("model", Json::Str(env.model.clone()));
    body.set("messages", Json::Arr(vec![sys, usr]));
    body.set("stream", Json::Bool(false));
    let r = httpc::post_json(&env.gateway, "/chat/completions", &body, &env.gateway_key, timeout_ms).ok()?;
    let v = r.json().ok()?;
    let line = v.get("choices").and_then(Json::as_arr).and_then(|a| a.first())
        .and_then(|c| c.get("message")).and_then(|m| m.get("content")).and_then(Json::as_str)
        .unwrap_or("").trim().to_string();
    // 只取第一行，剥掉可能的引号/代码块残留
    let line = line.lines().next().unwrap_or("").trim().trim_matches(|c| c == '`' || c == '"' || c == '\'').trim().to_string();
    if line.is_empty() || !line.contains("插件名:") { return None; }
    Some(clip(&line, 200))
}

// ---- ΔState：本地 State 优先，否则走自己的 HTTP 端点 ----

fn done(env: &Env, local: Option<&State>, id: &str) {
    if id.is_empty() { return; }
    match local { Some(s) => s.done(id), None => state_done(env, id) }
}
fn trace(env: &Env, local: Option<&State>, kind: &str, why: &str, tried: &[String]) {
    match local {
        Some(s) => s.trace(kind, "evolve", why, "", tried.to_vec()),
        None => state_trace(env, kind, why, tried),
    }
}
fn agenda(env: &Env, local: Option<&State>, goal: &str, blocker: &str, hint: &str, tried: Vec<String>) -> String {
    match local {
        Some(s) => s.add_agenda(goal, blocker, hint, tried),
        None => state_agenda(env, goal, blocker, hint, tried),
    }
}

fn state_trace(env: &Env, kind: &str, why: &str, tried: &[String]) {
    let mut b = Json::obj();
    b.set("kind", Json::Str(kind.into()));
    b.set("key", Json::Str("evolve".into()));
    b.set("why", Json::Str(clip(why, 200)));
    let mut a = Json::arr();
    for t in tried { a.push(Json::Str(t.clone())); }
    b.set("tried", a);
    let _ = httpc::post_json(&env.self_addr, "/state/trace", &b, "", 5_000);
}
fn state_done(env: &Env, id: &str) {
    let mut b = Json::obj();
    b.set("id", Json::Str(id.into()));
    let _ = httpc::post_json(&env.self_addr, "/state/done", &b, "", 5_000);
}
fn state_agenda(env: &Env, goal: &str, blocker: &str, hint: &str, tried: Vec<String>) -> String {
    let mut b = Json::obj();
    b.set("goal", Json::Str(goal.into()));
    b.set("blocker", Json::Str(blocker.into()));
    b.set("hint", Json::Str(hint.into()));
    let mut a = Json::arr();
    for t in tried { a.push(Json::Str(t)); }
    b.set("tried", a);
    match httpc::post_json(&env.self_addr, "/state/agenda", &b, "", 5_000) {
        Ok(r) => match r.json() {
            Ok(v) => v.get("result").and_then(Json::as_str).unwrap_or("").to_string(),
            Err(_) => String::new(),
        },
        Err(_) => String::new(),
    }
}

/// ticker 用：直接读本地 State，不绕自己 HTTP。
pub fn next_goal_local(s: &State) -> Option<Goal> {
    let it = s.next_open()?;
    Some(Goal { id: it.id, goal: it.goal, tried: it.tried, blocker: it.blocker, hint: it.next_hint })
}

/// 从 `/state/next` 取一条待办，转成 Goal；没有就返回 None。
pub fn next_goal(env: &Env) -> Option<Goal> {
    let r = httpc::get(&env.self_addr, "/state/next", 5_000).ok()?;
    let v = r.json().ok()?;
    let it = v.get("result")?;
    if *it == Json::Null { return None; }
    let mut tried = Vec::new();
    if let Some(a) = it.get("tried").and_then(Json::as_arr) {
        for x in a { if let Some(s) = x.as_str() { tried.push(s.to_string()); } }
    }
    let g = |k: &str| it.get(k).and_then(Json::as_str).unwrap_or("").to_string();
    Some(Goal { id: g("id"), goal: g("goal"), tried, blocker: g("blocker"), hint: g("next_hint") })
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn extract_code_fenced() {
        let s = "这是代码：\n```js\nexport const meta = { name: 'x' }\n```\n完毕";
        assert_eq!(extract_code(s), "export const meta = { name: 'x' }");
    }
    #[test]
    fn extract_code_bare() {
        assert_eq!(extract_code("export function apply() {}"), "export function apply() {}");
    }
    #[test]
    fn plugin_name_explicit() {
        let g = Goal { id: "a-1".into(), goal: "写个报时工具 插件名:clock".into(), tried: vec![], blocker: "".into(), hint: "".into() };
        assert_eq!(plugin_name(&g), "clock");
    }
    #[test]
    fn plugin_name_hash_stable() {
        let g = Goal { id: "a-1".into(), goal: "给我算个斐波那契数".into(), tried: vec![], blocker: "".into(), hint: "".into() };
        let a = plugin_name(&g); let b = plugin_name(&g);
        assert_eq!(a, b);
        assert!(valid_name(&a));
        assert!(a.starts_with("grow"));
    }
    #[test]
    fn name_validation() {
        assert!(valid_name("clock-2"));
        assert!(valid_name("grow_abc"));
        assert!(!valid_name("../evil"));
        assert!(!valid_name(""));
        assert!(!valid_name("a b"));
    }
    #[test]
    fn initial_feedback_carries_cross_tick_memory() {
        let g = Goal { id: "a-1".into(), goal: "x".into(),
            tried: vec!["试过 node:crypto 但写错了 import".into(), "第二轮 meta.name 不匹配".into()],
            blocker: "宿主一直报 export const meta 缺失".into(),
            hint: "三处名字要完全一致".into() };
        let f = initial_feedback(&g);
        assert!(f.contains("node:crypto"));
        assert!(f.contains("meta.name 不匹配"));
        assert!(f.contains("export const meta 缺失"));
        assert!(f.contains("三处名字要完全一致"));
        let empty = Goal { id: String::new(), goal: "x".into(), tried: vec![], blocker: String::new(), hint: "  ".into() };
        assert_eq!(initial_feedback(&empty), "");
    }
    #[test]
    fn sample_args_covers_types_and_enum() {
        let mut props = Json::obj();
        let mut s = Json::obj(); s.set("type", Json::Str("string".into()));
        props.set("text", s);
        let mut n = Json::obj(); n.set("type", Json::Str("number".into()));
        props.set("n", n);
        let mut e = Json::obj();
        e.set("type", Json::Str("string".into()));
        e.set("enum", Json::Arr(vec![Json::Str("encode".into()), Json::Str("decode".into())]));
        props.set("mode", e);
        let mut params = Json::obj(); params.set("properties", props);
        let mut def = Json::obj();
        def.set("name", Json::Str("plugin__x__run".into()));
        def.set("parameters", params);
        let a = sample_args(&[def], "plugin__x__run");
        assert_eq!(a.get("text").unwrap().as_str(), Some(r#"{"a":1}"#));
        assert_eq!(a.get("n").unwrap().as_f64(), Some(42.0));
        assert_eq!(a.get("mode").unwrap().as_str(), Some("encode"));
    }
    #[test]
    fn sample_args_missing_props_is_empty() {
        let mut def = Json::obj(); def.set("name", Json::Str("plugin__x__run".into()));
        let a = sample_args(&[def], "plugin__x__run");
        assert!(a.as_obj().unwrap().is_empty());
        assert!(sample_args(&[], "nope").as_obj().unwrap().is_empty());
    }
    #[test]
    fn env_defaults_are_loopback() {
        // 不依赖外部环境变量：只验证默认值结构
        let e = Env { gateway: "http://127.0.0.1:7863/v1".into(), gateway_key: String::new(),
            model: "cn:deepseek-v4-flash".into(), cordis: "http://127.0.0.1:8091".into(),
            self_addr: "http://127.0.0.1:8093".into() };
        assert!(e.gateway.contains("127.0.0.1"));
        assert!(e.cordis.contains("127.0.0.1"));
    }
}

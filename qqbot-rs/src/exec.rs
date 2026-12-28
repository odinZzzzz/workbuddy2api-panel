//! exec.rs —— 受控工具执行：白名单程序、无 shell、超时、输出截断。
//!
//! Go 侧 run_shell 走的是 `sh -c` 字符串，模型一漏 DSML 就容易把整段垃圾
//! 当命令跑。Rust 这层改成 **program + args 数组**（永不经过 shell），
//! 程序名必须命中白名单，输出按字节截断，超时 kill。

use crate::json::{self, Json};
use std::process::{Command, Stdio};
use std::sync::mpsc;
use std::time::{Duration, Instant};

pub const DEFAULT_TIMEOUT_MS: u64 = 15_000;
pub const DEFAULT_MAX_BYTES: usize = 32_000;

#[derive(Clone, Debug)]
pub struct ExecResult {
    pub ok: bool,
    pub code: i32,
    pub stdout: String,
    pub stderr: String,
    pub elapsed_ms: u64,
    pub timed_out: bool,
    pub truncated: bool,
    pub error: String,
}

impl ExecResult {
    pub fn to_json(&self) -> Json {
        let mut o = Json::obj();
        o.set("ok", Json::Bool(self.ok));
        o.set("code", Json::Num(self.code as f64));
        o.set("stdout", Json::Str(self.stdout.clone()));
        o.set("stderr", Json::Str(self.stderr.clone()));
        o.set("elapsed_ms", Json::Num(self.elapsed_ms as f64));
        o.set("timed_out", Json::Bool(self.timed_out));
        o.set("truncated", Json::Bool(self.truncated));
        o.set("error", Json::Str(self.error.clone()));
        o
    }
}

/// 白名单：只放行读多写少的诊断/文件工具。写动作用 sidecar 的专用端点。
pub fn is_allowed(program: &str) -> bool {
    matches!(program,
        "echo" | "pwd" | "ls" | "cat" | "head" | "tail" | "wc" | "date" |
        "uname" | "id" | "whoami" | "hostname" | "df" | "free" | "uptime" |
        "stat" | "find" | "grep" | "sed" | "sort" | "uniq" | "env" |
        "node" | "python3" | "git" | "curl" | "adb")
}

/// 危险参数：即便程序在白名单里，也挡掉明显会改系统/起 shell 的组合。
fn args_safe(program: &str, args: &[String]) -> Result<(), String> {
    for a in args {
        let low = a.to_ascii_lowercase();
        if low.contains(";") || low.contains("&&") || low.contains("||") || low.contains("`") {
            return Err(format!("arg contains shell metachar: {a}"));
        }
        if low.contains("$(") || low.contains("\n") || low.contains("\r") {
            return Err(format!("arg contains substitution/newline: {a}"));
        }
    }
    // git 只读子命令
    if program == "git" {
        let sub = args.first().map(String::as_str).unwrap_or("");
        if !matches!(sub, "status" | "log" | "diff" | "show" | "branch" | "remote" | "rev-parse" | "ls-files") {
            return Err(format!("git subcommand not allowed: {sub}"));
        }
    }
    // curl 只放行本机回环（sidecar 自己调 Cordis / gateway）
    if program == "curl" {
        let has_loopback = args.iter().any(|a| a.contains("127.0.0.1") || a.contains("localhost"));
        if !has_loopback { return Err("curl only allowed to loopback".into()); }
    }
    Ok(())
}

/// 从 JSON 对象里取 `{"program":"...","args":[...],"timeout_ms":...,"max_bytes":...}`。
pub fn run_json(req: &Json) -> ExecResult {
    let program = req.get("program").and_then(Json::as_str).unwrap_or("").to_string();
    let mut args: Vec<String> = Vec::new();
    if let Some(a) = req.get("args").and_then(Json::as_arr) {
        for x in a {
            args.push(match x {
                Json::Str(s) => s.clone(),
                other => other.dump(),
            });
        }
    }
    let timeout = req.get("timeout_ms").and_then(Json::as_f64)
        .map(|v| (v as u64).clamp(100, 120_000)).unwrap_or(DEFAULT_TIMEOUT_MS);
    let max_bytes = req.get("max_bytes").and_then(Json::as_f64)
        .map(|v| (v as usize).clamp(256, 256_000)).unwrap_or(DEFAULT_MAX_BYTES);
    run(&program, &args, timeout, max_bytes)
}

pub fn run(program: &str, args: &[String], timeout_ms: u64, max_bytes: usize) -> ExecResult {
    let started = Instant::now();
    let mut r = ExecResult {
        ok: false, code: -1, stdout: String::new(), stderr: String::new(),
        elapsed_ms: 0, timed_out: false, truncated: false, error: String::new(),
    };
    if !is_allowed(program) {
        r.error = format!("program not in whitelist: {program}");
        return r;
    }
    if let Err(e) = args_safe(program, args) { r.error = e; return r; }

    // echo 是 shell 内建，Windows 上没有 echo.exe；做成进程内 builtin，
    // 也让手机端不依赖 coreutils。截断语义与真实子进程一致。
    if program == "echo" {
        let line = format!("{}\n", args.join(" "));
        let bytes = line.as_bytes();
        // 按字节截断，但退到 UTF-8 字符边界，别切出半个中文
        let mut take = bytes.len().min(max_bytes);
        while take > 0 && !line.is_char_boundary(take) { take -= 1; }
        r.stdout = lossy(&bytes[..take]);
        r.truncated = bytes.len() > max_bytes;
        r.ok = true;
        r.code = 0;
        r.elapsed_ms = started.elapsed().as_millis() as u64;
        return r;
    }

    let child = Command::new(program)
        .args(args)
        .stdin(Stdio::null())
        .stdout(Stdio::piped())
        .stderr(Stdio::piped())
        .env_clear()
        .env("PATH", safe_path())
        .env("LANG", "C.UTF-8")
        .spawn();
    let mut child = match child {
        Ok(c) => c,
        Err(e) => { r.error = format!("spawn failed: {e}"); return r; }
    };

    // 用线程读 pipe，避免子进程写满管道卡死；主线程管超时。
    let (tx, rx) = mpsc::channel();
    let tx2 = tx.clone();
    let out = child.stdout.take().unwrap();
    let err = child.stderr.take().unwrap();
    let mb = max_bytes;
    std::thread::spawn(move || { let _ = tx.send((1u8, read_capped(out, mb))); });
    std::thread::spawn(move || { let _ = tx2.send((2u8, read_capped(err, mb))); });

    let mut got = 0;
    let deadline = Instant::now() + Duration::from_millis(timeout_ms);
    while got < 2 {
        let left = deadline.saturating_duration_since(Instant::now());
        if left.is_zero() { break; }
        match rx.recv_timeout(left) {
            Ok((tag, (s, trunc))) => {
                got += 1;
                if trunc { r.truncated = true; }
                if tag == 1 { r.stdout = s; } else { r.stderr = s; }
            }
            Err(_) => break,
        }
    }
    if got < 2 {
        r.timed_out = true;
        let _ = child.kill();
        r.error = format!("timeout after {timeout_ms}ms");
    }
    match child.wait() {
        Ok(st) => {
            r.code = st.code().unwrap_or(-1);
            r.ok = !r.timed_out && st.success();
        }
        Err(e) => r.error = format!("wait failed: {e}"),
    }
    r.elapsed_ms = started.elapsed().as_millis() as u64;
    r
}

fn read_capped<R: std::io::Read>(mut rd: R, cap: usize) -> (String, bool) {
    let mut buf = Vec::with_capacity(cap.min(4096));
    let mut tmp = [0u8; 4096];
    loop {
        match rd.read(&mut tmp) {
            Ok(0) => break,
            Ok(n) => {
                let room = cap.saturating_sub(buf.len());
                if n <= room { buf.extend_from_slice(&tmp[..n]); }
                else { buf.extend_from_slice(&tmp[..room]); return (lossy(&buf), true); }
            }
            Err(_) => break,
        }
    }
    (lossy(&buf), false)
}

fn lossy(b: &[u8]) -> String { String::from_utf8_lossy(b).into_owned() }

fn safe_path() -> String {
    #[cfg(windows)]
    { std::env::var("SystemRoot").unwrap_or_else(|_| "C:\\Windows".into()) + "\\System32" }
    #[cfg(not(windows))]
    { "/usr/bin:/bin:/system/bin:/data/data/com.termux/files/usr/bin".into() }
}

/// 解析工具调用参数 → 执行结果。给 sidecar / invoke 用。
#[allow(dead_code)]
pub fn from_tool_call(args_json: &str) -> Result<Json, String> {
    let v = json::parse(args_json).map_err(|e| e.to_string())?;
    if v.get("program").is_none() { return Err("missing program".into()); }
    Ok(run_json(&v).to_json())
}

#[cfg(test)]
mod tests {
    use super::*;

    fn req(program: &str, args: &[&str]) -> Json {
        let mut o = Json::obj();
        o.set("program", Json::Str(program.into()));
        let mut a = Json::arr();
        for x in args { a.push(Json::Str((*x).into())); }
        o.set("args", a);
        o
    }

    #[test]
    fn whitelist_blocks_unknown() {
        let r = run_json(&req("rm", &["-rf", "/"]));
        assert!(!r.ok);
        assert!(r.error.contains("whitelist"));
    }

    #[test]
    fn shell_metachars_blocked() {
        let r = run_json(&req("echo", &["hi; rm -rf /"]));
        assert!(!r.ok);
        assert!(r.error.contains("metachar"));
    }

    #[test]
    fn echo_works() {
        let r = run_json(&req("echo", &["法厄同"]));
        assert!(r.ok, "{:?}", r);
        assert!(r.stdout.contains("法厄同"));
        assert_eq!(r.code, 0);
    }

    #[test]
    fn git_write_subcommand_blocked() {
        let r = run_json(&req("git", &["push", "origin", "main"]));
        assert!(!r.ok);
        assert!(r.error.contains("subcommand"));
    }

    #[test]
    fn curl_non_loopback_blocked() {
        let r = run_json(&req("curl", &["https://example.com"]));
        assert!(!r.ok);
        assert!(r.error.contains("loopback"));
    }

    #[test]
    fn output_is_capped() {
        let mut o = req("echo", &[]);
        let long = "x".repeat(5000);
        o.set("args", Json::Arr(vec![Json::Str(long)]));
        // max_bytes 的合法下限是 256；给 1024 验证确实按字节截断
        o.set("max_bytes", Json::Num(1024.0));
        let r = run_json(&o);
        assert!(r.truncated, "should be truncated: {:?}", r);
        assert!(r.stdout.as_bytes().len() <= 1024, "len={}", r.stdout.len());
        assert_eq!(r.stdout.as_bytes().len(), 1024);
    }

    #[test]
    fn timeout_kills() {
        #[cfg(not(windows))]
        {
            let mut o = req("cat", &[]); // stdin=null 实际会立刻 EOF，改用 python3 sleep
            o.set("program", Json::Str("python3".into()));
            o.set("args", Json::Arr(vec![Json::Str("-c".into()), Json::Str("import time; time.sleep(5)".into())]));
            o.set("timeout_ms", Json::Num(300.0));
            let r = run_json(&o);
            assert!(r.timed_out, "{:?}", r);
            assert!(!r.ok);
        }
    }
}

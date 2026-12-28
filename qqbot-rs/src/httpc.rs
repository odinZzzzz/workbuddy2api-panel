//! httpc.rs —— 纯 std 的最小 HTTP/1.1 客户端（只跑回环 IPv4）。
//!
//! 自成长链路要同时打三个本机服务：
//!   7863 网关 /v1/chat/completions（DeepSeek 生成插件源码）
//!   8091 Cordis /write /reload /tools /invoke /health
//!   8093 自己（可选，用来写 ΔState）
//! 不引 reqwest/hyper：交叉到 musl 要零依赖，凭据从环境变量读、绝不落盘。

use crate::json::{self, Json};
use std::io::{Read, Write};
use std::net::TcpStream;
use std::time::Duration;

#[derive(Debug)]
pub struct HttpError(pub String);
impl std::fmt::Display for HttpError {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result { write!(f, "{}", self.0) }
}

#[derive(Debug)]
pub struct Response {
    pub status: u16,
    pub body: String,
}

impl Response {
    pub fn json(&self) -> Result<Json, HttpError> {
        if self.status < 200 || self.status >= 300 {
            return Err(HttpError(format!("HTTP {} body={}", self.status, clip(&self.body, 300))));
        }
        json::parse(&self.body).map_err(|e| HttpError(format!("bad json: {} body={}", e.0, clip(&self.body, 300))))
    }
    #[allow(dead_code)] // 供 /evolve/next 等路径复用；当前链路用 json() 后自行判 ok
    pub fn ok(&self) -> Result<Json, HttpError> {
        let v = self.json()?;
        if v.get("ok").and_then(Json::as_bool) == Some(false) {
            return Err(HttpError(format!("service returned ok=false: {}", clip(&self.body, 300))));
        }
        Ok(v)
    }
}

fn clip(s: &str, n: usize) -> String { s.chars().take(n).collect() }

/// 只解析 `host:port`（host 必须是 127.0.0.1 / localhost），不给外部地址开口子。
fn parse_addr(base: &str) -> Result<(String, u16, String), HttpError> {
    let s = base.trim().trim_end_matches('/');
    let s = s.strip_prefix("http://").unwrap_or(s);
    let (hostport, base_path) = match s.find('/') {
        Some(i) => (&s[..i], s[i..].to_string()),
        None => (s, String::new()),
    };
    let (host, port) = match hostport.rsplit_once(':') {
        Some((h, p)) => (h.to_string(), p.parse::<u16>().map_err(|_| HttpError(format!("bad port in {base}")))?),
        None => (hostport.to_string(), 80u16),
    };
    if host != "127.0.0.1" && host != "localhost" {
        return Err(HttpError(format!("refusing non-loopback host: {host}")));
    }
    Ok((host, port, base_path.trim_end_matches('/').to_string()))
}

/// POST JSON。base 形如 `http://127.0.0.1:7863/v1`，path 形如 `/chat/completions`。
/// bearer 为空时不发 Authorization 头。
pub fn post_json(base: &str, path: &str, body: &Json, bearer: &str, timeout_ms: u64) -> Result<Response, HttpError> {
    request("POST", base, path, Some(&body.dump()), bearer, timeout_ms)
}

pub fn get(base: &str, path: &str, timeout_ms: u64) -> Result<Response, HttpError> {
    request("GET", base, path, None, "", timeout_ms)
}

pub fn request(
    method: &str,
    base: &str,
    path: &str,
    body: Option<&str>,
    bearer: &str,
    timeout_ms: u64,
) -> Result<Response, HttpError> {
    let (host, port, prefix) = parse_addr(base)?;
    let full_path = format!("{}{}", prefix, if path.starts_with('/') { path.to_string() } else { format!("/{path}") });
    let addr = format!("{host}:{port}");
    let mut stream = TcpStream::connect(&addr)
        .map_err(|e| HttpError(format!("connect {addr}: {e}")))?;
    let t = Duration::from_millis(timeout_ms.max(1000));
    let _ = stream.set_read_timeout(Some(t));
    let _ = stream.set_write_timeout(Some(t));

    let payload = body.unwrap_or("");
    let mut req = format!(
        "{method} {full_path} HTTP/1.1\r\nHost: {host}:{port}\r\nConnection: close\r\nAccept: application/json\r\n"
    );
    if !payload.is_empty() {
        req.push_str("Content-Type: application/json\r\n");
        req.push_str(&format!("Content-Length: {}\r\n", payload.as_bytes().len()));
    }
    if !bearer.is_empty() {
        req.push_str(&format!("Authorization: Bearer {bearer}\r\n"));
    }
    req.push_str("\r\n");
    req.push_str(payload);
    stream.write_all(req.as_bytes()).map_err(|e| HttpError(format!("write: {e}")))?;

    let mut raw = Vec::new();
    stream.read_to_end(&mut raw).map_err(|e| HttpError(format!("read: {e}")))?;
    parse_response(&raw)
}

fn parse_response(raw: &[u8]) -> Result<Response, HttpError> {
    // 头按 Latin-1 逐字节找 \r\n\r\n；body 按 UTF-8 解
    let split = raw.windows(4).position(|w| w == b"\r\n\r\n")
        .ok_or_else(|| HttpError("malformed HTTP response (no header terminator)".into()))?;
    let head = String::from_utf8_lossy(&raw[..split]);
    let mut lines = head.split("\r\n");
    let status_line = lines.next().unwrap_or("");
    let status = status_line.split_whitespace().nth(1)
        .and_then(|s| s.parse::<u16>().ok())
        .ok_or_else(|| HttpError(format!("bad status line: {status_line}")))?;
    let mut chunked = false;
    let mut content_len: Option<usize> = None;
    for l in lines {
        if let Some((k, v)) = l.split_once(':') {
            match k.trim().to_ascii_lowercase().as_str() {
                "transfer-encoding" if v.to_ascii_lowercase().contains("chunked") => chunked = true,
                "content-length" => content_len = v.trim().parse().ok(),
                _ => {}
            }
        }
    }
    let mut data = raw[split + 4..].to_vec();
    if chunked { data = dechunk(&data)?; }
    else if let Some(n) = content_len { data.truncate(n.min(data.len())); }
    Ok(Response { status, body: String::from_utf8_lossy(&data).into_owned() })
}

fn dechunk(b: &[u8]) -> Result<Vec<u8>, HttpError> {
    let mut out = Vec::new();
    let mut i = 0usize;
    loop {
        let eol = b[i..].windows(2).position(|w| w == b"\r\n")
            .ok_or_else(|| HttpError("bad chunk header".into()))? + i;
        let size_hex = std::str::from_utf8(&b[i..eol]).unwrap_or("").split(';').next().unwrap_or("");
        let n = usize::from_str_radix(size_hex.trim(), 16)
            .map_err(|_| HttpError(format!("bad chunk size {size_hex}")))?;
        i = eol + 2;
        if n == 0 { break; }
        if i + n > b.len() { return Err(HttpError("truncated chunk".into())); }
        out.extend_from_slice(&b[i..i + n]);
        i += n + 2; // 吃掉块尾 CRLF
    }
    Ok(out)
}

/// 从环境变量读配置，缺项给默认值。凭据只在进程内存里。
#[derive(Clone, Debug)]
pub struct Env {
    pub gateway: String,
    pub gateway_key: String,
    pub model: String,
    pub cordis: String,
    pub self_addr: String,
}
impl Env {
    pub fn from_env() -> Self {
        let g = |k: &str, d: &str| std::env::var(k).unwrap_or_else(|_| d.to_string());
        Env {
            gateway: g("RS_GATEWAY", "http://127.0.0.1:7863/v1"),
            gateway_key: g("RS_GATEWAY_KEY", ""),
            model: g("RS_MODEL", "cn:deepseek-v4-flash"),
            cordis: g("RS_CORDIS", "http://127.0.0.1:8091"),
            self_addr: g("RS_SELF", "http://127.0.0.1:8093"),
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::net::TcpListener;
    use std::thread;

    #[test]
    fn parse_addr_ok() {
        let (h, p, pre) = parse_addr("http://127.0.0.1:7863/v1").unwrap();
        assert_eq!(h, "127.0.0.1"); assert_eq!(p, 7863); assert_eq!(pre, "/v1");
        let (_, p2, pre2) = parse_addr("http://localhost:8091/").unwrap();
        assert_eq!(p2, 8091); assert_eq!(pre2, "");
    }
    #[test]
    fn rejects_external_host() {
        assert!(parse_addr("http://example.com:80").is_err());
        assert!(parse_addr("http://192.168.1.5:8091").is_err());
    }
    #[test]
    fn dechunk_works() {
        let b = b"4\r\nWiki\r\n5\r\npedia\r\n0\r\n\r\n";
        assert_eq!(dechunk(b).unwrap(), b"Wikipedia");
    }
    #[test]
    fn real_http_roundtrip() {
        // 起一个一次性本地服务，验证请求行/头/体/响应解析
        let l = TcpListener::bind("127.0.0.1:0").unwrap();
        let port = l.local_addr().unwrap().port();
        let h = thread::spawn(move || {
            let (mut s, _) = l.accept().unwrap();
            let mut buf = [0u8; 2048];
            let n = s.read(&mut buf).unwrap();
            let req = String::from_utf8_lossy(&buf[..n]).to_string();
            let body = format!("{{\"ok\":true,\"saw_auth\":{}}}", req.contains("Authorization: Bearer k"));
            let resp = format!("HTTP/1.1 200 OK\r\nContent-Length: {}\r\nConnection: close\r\n\r\n{}", body.len(), body);
            s.write_all(resp.as_bytes()).unwrap();
        });
        let mut b = Json::obj();
        b.set("x", Json::Num(1.0));
        let r = post_json(&format!("http://127.0.0.1:{port}"), "/p", &b, "k", 3000).unwrap();
        h.join().unwrap();
        assert_eq!(r.status, 200);
        let v = r.ok().unwrap();
        assert_eq!(v.get("saw_auth").unwrap().as_bool(), Some(true));
    }
    #[test]
    fn non_2xx_becomes_error() {
        let l = TcpListener::bind("127.0.0.1:0").unwrap();
        let port = l.local_addr().unwrap().port();
        thread::spawn(move || {
            let (mut s, _) = l.accept().unwrap();
            let mut buf = [0u8; 1024]; let _ = s.read(&mut buf).unwrap();
            s.write_all(b"HTTP/1.1 500 Nope\r\nContent-Length: 5\r\n\r\noh-no").unwrap();
        });
        let b = Json::obj();
        let r = post_json(&format!("http://127.0.0.1:{port}"), "/p", &b, "", 3000).unwrap();
        assert!(r.json().is_err());
        assert!(r.json().unwrap_err().0.contains("500"));
    }
}

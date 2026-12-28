//! toolcall.rs —— 把「模型把工具调用写进正文」归一化。
//!
//! Go 侧反复出 bug 的就是这一层：模型偶尔不返回标准 tool_calls，而是把
//! `<tool_call>name\n{...}</tool_call>` 或 DeepSeek 的 DSML 特殊 token
//! （`<｜｜DSML｜｜ invoke>` / `parameter`）塞进 content。旧正则漏匹配 →
//! 整段 XML 发给用户；或剥过头 → 正文空 → 兜底「……」。
//!
//! 这里用**括号深度扫描**提 JSON，不依赖任何结束标签；残留标签统一清掉。
//! 纯函数、零依赖、可穷举测试。

use crate::json;

pub const OPEN: &str = "<tool_call>";

#[derive(Clone, Debug, PartialEq)]
pub struct ToolCall {
    pub id: String,
    pub name: String,
    pub arguments: String, // 合法 JSON 对象文本
}

#[derive(Clone, Debug, PartialEq)]
pub struct Normalized {
    /// 剥掉工具调用/残留标签后的正文。
    pub content: String,
    /// 从正文里提升出来的调用（标准 tool_calls 为空时才用得上）。
    pub calls: Vec<ToolCall>,
    /// 正文里出现过工具标记（哪怕没解析出合法调用）。
    pub saw_marker: bool,
}

/// 归一化一条模型回复。`standard` 是网关已给的 tool_calls（有就原样保留，
/// 只清正文里的残留标签，不再从正文里提调用）。
pub fn normalize(content: &str, standard: &[ToolCall]) -> Normalized {
    if !standard.is_empty() {
        return Normalized {
            content: clean(content),
            calls: standard.to_vec(),
            saw_marker: has_marker(content),
        };
    }
    parse_text(content)
}

pub fn has_marker(s: &str) -> bool {
    s.contains(OPEN) || s.contains("DSML") || s.contains("tool_call")
}

/// 从正文里提取工具调用，返回「剩余正文 + 调用列表」。
pub fn parse_text(content: &str) -> Normalized {
    let saw = has_marker(content);
    if !saw {
        return Normalized { content: content.trim().to_string(), calls: vec![], saw_marker: false };
    }
    let mut calls = Vec::new();
    let mut clean = String::new();
    let mut rest = content;

    loop {
        let Some(idx) = rest.find(OPEN) else { clean.push_str(rest); break; };
        clean.push_str(&rest[..idx]);
        let after = rest[idx + OPEN.len()..].trim_start();

        // 函数名：字母数字 _ - .
        let mut n = 0;
        for c in after.bytes() {
            if c.is_ascii_alphanumeric() || matches!(c, b'_' | b'-' | b'.') { n += 1; } else { break; }
        }
        let name = &after[..n];
        let after_name = after[n..].trim_start();

        let (args, consumed) = extract_object(after_name);
        if !name.is_empty() && !args.is_empty() && json::parse(&args).is_ok() {
            calls.push(ToolCall {
                id: format!("txt-{}", calls.len() + 1),
                name: name.to_string(),
                arguments: args,
            });
        }
        if consumed == 0 {
            // 没找到 JSON：跳过这个标签，防死循环
            let skip = idx + OPEN.len();
            rest = &rest[skip..];
            if rest.find(OPEN).is_none() { break; }
            continue;
        }
        rest = skip_tail(&after_name[consumed..]);
    }

    Normalized { content: clean_parts(&clean), calls, saw_marker: saw }
}

/// 从 s 开头找第一个 '{'，按括号深度 + 字符串状态取完整 JSON 对象。
/// 返回（对象文本, 消耗的字节数）。
pub fn extract_object(s: &str) -> (String, usize) {
    let b = s.as_bytes();
    let mut start = None;
    for (i, &c) in b.iter().enumerate() {
        if c == b'{' { start = Some(i); break; }
        if c == b'\n' || c == b'>' || c == b'<' { /* 允许跨行继续找 */ }
    }
    let Some(st) = start else { return (String::new(), 0); };
    let mut depth = 0i32;
    let mut in_str = false;
    let mut esc = false;
    for i in st..b.len() {
        let c = b[i];
        if in_str {
            if esc { esc = false; continue; }
            if c == b'\\' { esc = true; continue; }
            if c == b'"' { in_str = false; }
            continue;
        }
        match c {
            b'"' => in_str = true,
            b'{' => depth += 1,
            b'}' => {
                depth -= 1;
                if depth == 0 {
                    let end = i + 1;
                    return (String::from_utf8_lossy(&b[st..end]).into_owned(), end);
                }
            }
            _ => {}
        }
    }
    (String::new(), 0)
}

/// 吃掉 JSON 之后的 DSML 尾巴（invoke / parameter / 结束标签 / 空围栏）。
fn skip_tail(s: &str) -> &str {
    let mut r = s;
    loop {
        let t = r.trim_start_matches(|c: char| c.is_whitespace() || c == '`' || c == '\n' || c == '\r');
        let lowered = t.to_ascii_lowercase();
        let tag = if lowered.starts_with("</") || lowered.starts_with("<｜") || lowered.starts_with("<|") || t.starts_with('<') {
            // 只吃「标签形态」，不能把用户正文里的 '<' 当标签吞掉
            t.find('>').map(|e| &t[..=e])
        } else { None };
        match tag {
            Some(g) if g.contains("dsml") || g.contains("tool_call") || g.contains("invoke") || g.contains("parameter") || g == "```" => {
                r = &t[g.len()..];
            }
            _ => return r,
        }
    }
}

/// 清残留标签 + 空代码围栏，压缩空白。
fn clean_parts(s: &str) -> String { clean(s) }

pub fn clean(s: &str) -> String {
    let mut out = String::with_capacity(s.len());
    let mut r = s;
    while let Some(i) = r.find('<') {
        out.push_str(&r[..i]);
        let t = &r[i..];
        let Some(e) = t.find('>') else { out.push_str(t); return finish(&out); };
        let tag = &t[..=e];
        let low = tag.to_ascii_lowercase();
        if low.contains("dsml") || low.contains("tool_call") || low.contains("invoke") || low.contains("parameter") {
            r = &t[e + 1..];
        } else {
            out.push_str(&t[..=e]);
            r = &t[e + 1..];
        }
    }
    out.push_str(r);
    finish(&out)
}

fn finish(s: &str) -> String {
    // 空围栏 ```lang\n``` → 删掉
    let mut out = s.to_string();
    loop {
        let Some(a) = out.find("```") else { break; };
        let Some(rel) = out[a + 3..].find("```") else { break; };
        let e = a + 3 + rel + 3;
        let inside = &out[a + 3..a + 3 + rel];
        if inside.trim().is_empty() || inside.chars().all(|c| c.is_ascii_alphanumeric() || c.is_whitespace()) {
            if inside.lines().count() <= 2 {
                out.replace_range(a..e, "");
                continue;
            }
        }
        break;
    }
    out.trim().to_string()
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn plain_text_unchanged() {
        let n = normalize("在 本王一直都在。", &[]);
        assert_eq!(n.content, "在 本王一直都在。");
        assert!(n.calls.is_empty());
        assert!(!n.saw_marker);
    }

    #[test]
    fn xml_tool_call() {
        let s = "<tool_call>run_shell\n{\"command\":\"which adb\"}</tool_call>";
        let n = parse_text(s);
        assert_eq!(n.calls.len(), 1);
        assert_eq!(n.calls[0].name, "run_shell");
        assert_eq!(json::parse(&n.calls[0].arguments).unwrap()
            .get("command").unwrap().as_str().unwrap(), "which adb");
        assert_eq!(n.content, "");
    }

    #[test]
    fn dsml_special_tokens() {
        // 实测泄漏形态：结尾不是 </tool_call>，是 DSML 特殊 token
        let s = "先查一下<tool_call>rewrite_self\n{\"content\":\"我叫阿黑\"}<｜｜DSML｜｜ parameter>\n</｜｜DSML｜｜ invoke>";
        let n = parse_text(s);
        assert_eq!(n.calls.len(), 1);
        assert_eq!(n.calls[0].name, "rewrite_self");
        assert_eq!(n.content, "先查一下");
    }

    #[test]
    fn nested_json_and_braces_in_string() {
        let s = "<tool_call>plugin_write\n{\"name\":\"x\",\"code\":\"const o={a:1}; // }\"}</tool_call>";
        let n = parse_text(s);
        assert_eq!(n.calls.len(), 1);
        let v = json::parse(&n.calls[0].arguments).unwrap();
        assert_eq!(v.get("code").unwrap().as_str().unwrap(), "const o={a:1}; // }");
    }

    #[test]
    fn empty_content_with_marker_is_detected() {
        // 这是「……」bug 的根因形态：全是工具标记，正文被剥空
        let s = "<｜｜DSML｜｜ calls>";
        let n = parse_text(s);
        assert!(n.saw_marker);
        assert!(n.calls.is_empty());
        assert_eq!(n.content, "");
    }

    #[test]
    fn standard_calls_win() {
        let std = vec![ToolCall { id: "c1".into(), name: "plugin_list".into(), arguments: "{}".into() }];
        let n = normalize("<tool_call>x\n{}</tool_call>", &std);
        assert_eq!(n.calls.len(), 1);
        assert_eq!(n.calls[0].id, "c1");
    }

    #[test]
    fn broken_args_do_not_execute_but_get_cleaned() {
        let s = "<tool_call>x\n{not json}</tool_call>";
        let n = parse_text(s);
        assert!(n.calls.is_empty()); // 坏参数宁可不执行
        assert!(!n.content.contains("tool_call")); // 但要剥干净，别发给用户
    }

    #[test]
    fn multiple_calls() {
        let s = "好<tool_call>a\n{}</tool_call>中间<tool_call>b\n{\"n\":2}</tool_call>尾";
        let n = parse_text(s);
        assert_eq!(n.calls.len(), 2);
        assert_eq!(n.content, "好中间尾");
    }
}

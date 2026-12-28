//! json.rs —— 零依赖 JSON 值 / 解析 / 序列化。
//!
//! 为什么不引 serde_json：sidecar 要能离线 `cargo build --offline` 并交叉到
//! aarch64-unknown-linux-musl，纯 std 最稳。这里只实现 bot 需要的子集：
//! object / array / string / number / bool / null，含转义与 Unicode。

use std::collections::BTreeMap;
use std::fmt;

#[derive(Clone, Debug, PartialEq)]
pub enum Json {
    Null,
    Bool(bool),
    Num(f64),
    Str(String),
    Arr(Vec<Json>),
    Obj(BTreeMap<String, Json>),
}

impl Json {
    pub fn as_str(&self) -> Option<&str> {
        if let Json::Str(s) = self { Some(s) } else { None }
    }
    pub fn as_f64(&self) -> Option<f64> {
        if let Json::Num(n) = self { Some(*n) } else { None }
    }
    pub fn as_bool(&self) -> Option<bool> {
        if let Json::Bool(b) = self { Some(*b) } else { None }
    }
    pub fn get(&self, k: &str) -> Option<&Json> {
        if let Json::Obj(m) = self { m.get(k) } else { None }
    }
    pub fn as_arr(&self) -> Option<&[Json]> {
        if let Json::Arr(a) = self { Some(a) } else { None }
    }
    pub fn as_obj(&self) -> Option<&BTreeMap<String, Json>> {
        if let Json::Obj(m) = self { Some(m) } else { None }
    }
    pub fn obj() -> Json { Json::Obj(BTreeMap::new()) }
    pub fn arr() -> Json { Json::Arr(Vec::new()) }

    pub fn set(&mut self, k: impl Into<String>, v: Json) {
        if let Json::Obj(m) = self { m.insert(k.into(), v); }
    }
    pub fn push(&mut self, v: Json) {
        if let Json::Arr(a) = self { a.push(v); }
    }

    /// 紧凑序列化（键按 BTreeMap 有序，便于测试断言）。
    pub fn dump(&self) -> String {
        let mut s = String::new();
        self.write(&mut s);
        s
    }
    fn write(&self, out: &mut String) {
        match self {
            Json::Null => out.push_str("null"),
            Json::Bool(b) => out.push_str(if *b { "true" } else { "false" }),
            Json::Num(n) => {
                if n.fract() == 0.0 && n.is_finite() {
                    out.push_str(&format!("{}", *n as i64));
                } else {
                    out.push_str(&format!("{}", n));
                }
            }
            Json::Str(s) => write_str(out, s),
            Json::Arr(a) => {
                out.push('[');
                for (i, v) in a.iter().enumerate() {
                    if i > 0 { out.push(','); }
                    v.write(out);
                }
                out.push(']');
            }
            Json::Obj(m) => {
                out.push('{');
                for (i, (k, v)) in m.iter().enumerate() {
                    if i > 0 { out.push(','); }
                    write_str(out, k);
                    out.push(':');
                    v.write(out);
                }
                out.push('}');
            }
        }
    }
}

fn write_str(out: &mut String, s: &str) {
    out.push('"');
    for c in s.chars() {
        match c {
            '"' => out.push_str("\\\""),
            '\\' => out.push_str("\\\\"),
            '\n' => out.push_str("\\n"),
            '\r' => out.push_str("\\r"),
            '\t' => out.push_str("\\t"),
            c if (c as u32) < 0x20 => out.push_str(&format!("\\u{:04x}", c as u32)),
            c => out.push(c),
        }
    }
    out.push('"');
}

#[derive(Debug, Clone)]
pub struct ParseError(pub String);
impl fmt::Display for ParseError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result { write!(f, "{}", self.0) }
}

pub fn parse(s: &str) -> Result<Json, ParseError> {
    let mut p = Parser { b: s.as_bytes(), i: 0 };
    p.ws();
    let v = p.value()?;
    p.ws();
    if p.i != p.b.len() {
        return Err(ParseError(format!("trailing data at {}", p.i)));
    }
    Ok(v)
}

struct Parser<'a> { b: &'a [u8], i: usize }
impl<'a> Parser<'a> {
    fn ws(&mut self) {
        while self.i < self.b.len() && matches!(self.b[self.i], b' ' | b'\t' | b'\r' | b'\n') {
            self.i += 1;
        }
    }
    fn value(&mut self) -> Result<Json, ParseError> {
        self.ws();
        let c = *self.b.get(self.i).ok_or_else(|| ParseError("unexpected eof".into()))?;
        match c {
            b'{' => self.object(),
            b'[' => self.array(),
            b'"' => Ok(Json::Str(self.string()?)),
            b't' => { self.lit(b"true")?; Ok(Json::Bool(true)) }
            b'f' => { self.lit(b"false")?; Ok(Json::Bool(false)) }
            b'n' => { self.lit(b"null")?; Ok(Json::Null) }
            b'-' | b'0'..=b'9' => self.number(),
            _ => Err(ParseError(format!("unexpected byte {} at {}", c, self.i))),
        }
    }
    fn lit(&mut self, want: &[u8]) -> Result<(), ParseError> {
        if self.b.get(self.i..self.i + want.len()) == Some(want) {
            self.i += want.len();
            Ok(())
        } else {
            Err(ParseError(format!("bad literal at {}", self.i)))
        }
    }
    fn object(&mut self) -> Result<Json, ParseError> {
        self.i += 1;
        let mut m = BTreeMap::new();
        self.ws();
        if self.b.get(self.i) == Some(&b'}') { self.i += 1; return Ok(Json::Obj(m)); }
        loop {
            self.ws();
            if self.b.get(self.i) != Some(&b'"') {
                return Err(ParseError(format!("expected key string at {}", self.i)));
            }
            let k = self.string()?;
            self.ws();
            if self.b.get(self.i) != Some(&b':') {
                return Err(ParseError(format!("expected ':' at {}", self.i)));
            }
            self.i += 1;
            let v = self.value()?;
            m.insert(k, v);
            self.ws();
            match self.b.get(self.i) {
                Some(b',') => self.i += 1,
                Some(b'}') => { self.i += 1; break; }
                _ => return Err(ParseError(format!("expected ',' or '}}' at {}", self.i))),
            }
        }
        Ok(Json::Obj(m))
    }
    fn array(&mut self) -> Result<Json, ParseError> {
        self.i += 1;
        let mut a = Vec::new();
        self.ws();
        if self.b.get(self.i) == Some(&b']') { self.i += 1; return Ok(Json::Arr(a)); }
        loop {
            a.push(self.value()?);
            self.ws();
            match self.b.get(self.i) {
                Some(b',') => self.i += 1,
                Some(b']') => { self.i += 1; break; }
                _ => return Err(ParseError(format!("expected ',' or ']' at {}", self.i))),
            }
        }
        Ok(Json::Arr(a))
    }
    fn string(&mut self) -> Result<String, ParseError> {
        self.i += 1; // 吃掉开引号
        let mut s = String::new();
        while self.i < self.b.len() {
            let c = self.b[self.i];
            self.i += 1;
            match c {
                b'"' => return Ok(s),
                b'\\' => {
                    let e = *self.b.get(self.i).ok_or_else(|| ParseError("bad escape".into()))?;
                    self.i += 1;
                    match e {
                        b'"' => s.push('"'), b'\\' => s.push('\\'), b'/' => s.push('/'),
                        b'n' => s.push('\n'), b'r' => s.push('\r'), b't' => s.push('\t'),
                        b'b' => s.push('\u{8}'), b'f' => s.push('\u{c}'),
                        b'u' => {
                            let cp = self.hex4()?;
                            if (0xD800..=0xDBFF).contains(&cp) && self.b.get(self.i..self.i + 2) == Some(b"\\u") {
                                self.i += 2;
                                let lo = self.hex4()?;
                                let full = 0x10000 + ((cp - 0xD800) << 10) + (lo - 0xDC00);
                                if let Some(ch) = char::from_u32(full) { s.push(ch); }
                            } else if let Some(ch) = char::from_u32(cp) { s.push(ch); }
                        }
                        _ => return Err(ParseError(format!("bad escape \\{} at {}", e as char, self.i))),
                    }
                }
                _ => {
                    // 多字节 UTF-8：按字符边界回退一个字节再切片
                    self.i -= 1;
                    let rest = std::str::from_utf8(&self.b[self.i..])
                        .map_err(|_| ParseError("invalid utf8".into()))?;
                    let ch = rest.chars().next().ok_or_else(|| ParseError("eof".into()))?;
                    s.push(ch);
                    self.i += ch.len_utf8();
                }
            }
        }
        Err(ParseError("unterminated string".into()))
    }
    fn hex4(&mut self) -> Result<u32, ParseError> {
        if self.i + 4 > self.b.len() { return Err(ParseError("short \\u".into())); }
        let mut v = 0u32;
        for _ in 0..4 {
            let c = self.b[self.i]; self.i += 1;
            v = v * 16 + match c {
                b'0'..=b'9' => (c - b'0') as u32,
                b'a'..=b'f' => (c - b'a' + 10) as u32,
                b'A'..=b'F' => (c - b'A' + 10) as u32,
                _ => return Err(ParseError("bad hex".into())),
            };
        }
        Ok(v)
    }
    fn number(&mut self) -> Result<Json, ParseError> {
        let start = self.i;
        if self.b.get(self.i) == Some(&b'-') { self.i += 1; }
        while matches!(self.b.get(self.i), Some(b'0'..=b'9')) { self.i += 1; }
        if self.b.get(self.i) == Some(&b'.') {
            self.i += 1;
            while matches!(self.b.get(self.i), Some(b'0'..=b'9')) { self.i += 1; }
        }
        if matches!(self.b.get(self.i), Some(b'e') | Some(b'E')) {
            self.i += 1;
            if matches!(self.b.get(self.i), Some(b'+') | Some(b'-')) { self.i += 1; }
            while matches!(self.b.get(self.i), Some(b'0'..=b'9')) { self.i += 1; }
        }
        let t = std::str::from_utf8(&self.b[start..self.i]).unwrap();
        t.parse::<f64>().map(Json::Num).map_err(|_| ParseError(format!("bad number {t}")))
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    #[test]
    fn roundtrip() {
        let mut o = Json::obj();
        o.set("name", Json::Str("法厄同".into()));
        o.set("n", Json::Num(42.0));
        o.set("ok", Json::Bool(true));
        o.set("empty", Json::Arr(vec![]));
        let mut inner = Json::arr();
        inner.push(Json::Null);
        inner.push(Json::Str("a\"b\n".into()));
        o.set("list", inner);
        let s = o.dump();
        assert_eq!(parse(&s).unwrap(), o);
    }
    #[test]
    fn escapes_and_unicode() {
        let v = parse(r#"{"s":"\u4f60\u597d\t\"q\""}"#).unwrap();
        assert_eq!(v.get("s").unwrap().as_str().unwrap(), "你好\t\"q\"");
    }
    #[test]
    fn bad_input_is_error() {
        assert!(parse("{").is_err());
        assert!(parse("[1,]").is_err());
        assert!(parse("1 2").is_err());
    }
}

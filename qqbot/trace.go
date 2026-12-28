// trace.go —— ΔState 的统一出口：每一次 Step 结束至少留一条痕迹。
//
// 设计见 LOOP_DESIGN.md §6。之前只有 history（成功对话）和 KB 卡（做法），
// 撞硬顶、recheck 丢弃、自省空转都只在日志里过一遍，重启即丢。
// 这里落盘成 JSONL，给下一轮判定 / 面板复盘用，不做任何业务决策。
package qqbot

import (
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// TraceKind 一条痕迹的类型。
type TraceKind string

const (
	TraceWrapUp   TraceKind = "wrap_up"   // 撞上限/判定停，强制收尾
	TraceDropped  TraceKind = "dropped"   // recheck 判不合时宜，丢弃
	TraceEmpty    TraceKind = "empty"     // 空正文 / DSML 残渣，没成文
	TraceEvolve   TraceKind = "evolve"    // 写了插件 / 重载 / 自测
	TraceSelfDone TraceKind = "self_done" // 自省跑完
)

// TraceRecord 一条 ΔState 痕迹。
type TraceRecord struct {
	At     string    `json:"at"`
	Kind   TraceKind `json:"kind"`
	Key    string    `json:"key,omitempty"`
	UserID int64     `json:"user_id,omitempty"`
	Why    string    `json:"why,omitempty"`
	Answer string    `json:"answer,omitempty"`
	Tried  []string  `json:"tried,omitempty"`
}

// Trace 追加写痕迹库。path 为空 = 纯内存（测试用）。
type Trace struct {
	mu   sync.Mutex
	path string
	recs []TraceRecord
}

// OpenTrace 打开痕迹库。
func OpenTrace(path string) *Trace {
	return &Trace{path: path}
}

// Write 追加一条。失败只记日志，绝不影响主链路。
func (t *Trace) Write(kind TraceKind, key string, uid int64, why, answer string, tried []string) {
	if t == nil {
		return
	}
	r := TraceRecord{
		At: time.Now().Format(time.RFC3339), Kind: kind, Key: key, UserID: uid,
		Why: truncateRunes(why, 200), Answer: truncateRunes(answer, 300), Tried: tried,
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.recs = append(t.recs, r)
	if t.path == "" {
		return
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(t.path), 0o755); err != nil {
		log.Printf("[qqbot] [trace] 建目录失败: %v", err)
		return
	}
	f, err := os.OpenFile(t.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		log.Printf("[qqbot] [trace] 追加失败: %v", err)
		return
	}
	_, _ = f.Write(append(raw, '\n'))
	_ = f.Close()
}

// Recent 返回最近 n 条（面板/测试用）。
func (t *Trace) Recent(n int) []TraceRecord {
	if t == nil || n <= 0 {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.recs) > n {
		return append([]TraceRecord(nil), t.recs[len(t.recs)-n:]...)
	}
	return append([]TraceRecord(nil), t.recs...)
}

// toolSnippets 从 msgs 里抽最近几条工具结果，当「试过什么」。
func toolSnippets(msgs []chatMsg, n int) []string {
	var out []string
	for i := len(msgs) - 1; i >= 0 && len(out) < n; i-- {
		if msgs[i].Role != "tool" {
			continue
		}
		s := strings.TrimSpace(strings.Join(strings.Fields(strings.ReplaceAll(msgs[i].Content, "\n", " ")), " "))
		if s != "" {
			out = append(out, truncateRunes(s, 120))
		}
	}
	return out
}

func tracePath(cfg Config) string {
	return strings.TrimSuffix(agendaPath(cfg), ".jsonl") + "-trace.jsonl"
}

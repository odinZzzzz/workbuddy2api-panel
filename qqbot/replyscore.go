package qqbot

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// 自动判分：把真实回复按固定评分规则交给同一个模型打分，落成 JSONL，
// 这样"有没有吸引注意力"从主观印象变成每天可比的数字。
// 判分不参与回复链路（不增加用户等待），也不往群里发任何东西。

type replyPair struct {
	Conversation string `json:"conversation"`
	MessageID    int64  `json:"message_id"` // incoming OneBot ID, may be negative
	User         string `json:"user"`
	In           string `json:"in"`
	Out          string `json:"out"`
}

// Separate JSONL, never parse multiline human-facing logs as evidence.
func (b *Bridge) turnFile() string { return b.cfg().ScoreLogFile + ".accepted.jsonl" }
func (b *Bridge) recordAccepted(ev *Event, input, output string) error {
	if ev.MessageID == 0 {
		return nil
	} // cannot identify this sample, no guessing
	p := replyPair{chatKey(ev, false), ev.MessageID, strconv.FormatInt(ev.UserID, 10), truncateRunes(input, 200), truncateRunes(output, 300)}
	line, err := json.Marshal(p)
	if err != nil {
		return err
	}
	path := b.turnFile()
	if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(append(line, '\n'))
	return err
}

type scoreRow struct {
	Conversation string `json:"conversation,omitempty"`
	MessageID    int64  `json:"message_id,omitempty"`
	Date         string `json:"date"`
	At           string `json:"at"`
	User         string `json:"user"`
	In           string `json:"in"`
	Out          string `json:"out"`
	H            int    `json:"h"`
	R            int    `json:"r"`
	P            int    `json:"p"`
	V            int    `json:"v"`
	C            int    `json:"c"`
	Total        int    `json:"total"`
	Note         string `json:"note,omitempty"`
	Hash         string `json:"hash"`
}

// Every record was emitted after the accepted send, from that turn's own data.
func collectReplyPairs(lines []string, limit int) []replyPair {
	var pairs []replyPair
	seen := map[string]bool{}
	for _, l := range lines {
		var p replyPair
		if json.Unmarshal([]byte(l), &p) != nil || p.MessageID == 0 || p.Conversation == "" || p.User == "" || strings.TrimSpace(p.Out) == "" || isScoringNoise(p.In) {
			continue
		}
		id := scorePairHash(p)
		if seen[id] {
			continue
		}
		seen[id] = true
		pairs = append(pairs, p)
	}
	if limit > 0 && len(pairs) > limit {
		pairs = pairs[len(pairs)-limit:]
	}
	return pairs
}

func scorePairHash(p replyPair) string {
	sum := sha256.Sum256([]byte(p.Conversation + "\x00" + strconv.FormatInt(p.MessageID, 10)))
	return "turn:" + hex.EncodeToString(sum[:])
}

const scoreJudgePrompt = `你是 QQ 群聊回复的评分员。按下面五维各打 0-5 整数分，只输出 JSON，不要解释性文字。
先判断类型：闲聊（chat）还是数据清单（data，如密码/改枪码/行情/热榜/任务列表）。
- chat：五维都按下面定义评。
- data：不按钩子评——h 与 c 固定给 3（中性），重点看 v（信息是否准确完整）；
  r 看是否答对了问题。数据类被扣"没钩子"分是评错的。
H 钩子：前 8 字有没有反话/点名/反问，让人想回嘴。
R 相关性：是否正面接住这条消息的具体内容（跑题或引用对方没说过的话给 1 分以下）。
P 人设：是否阴阳、说半句、不超过三句（助手腔/长篇解释给低分）。
V 信息：数字/结论是否准确可执行（数据类没有真实数据支撑给低分）。
  数据类额外看「有没有一句话点明出处」（如 今日密码卡/改枪码库/官网行情/热榜接口）；
  只给数字不给出处的，v 最高 3 分。
C 接话：结尾是否留了钩子（提问/半句/挑衅）；一句封死给低分。
输出格式：{"kind":"chat","h":0,"r":0,"p":0,"v":0,"c":0,"note":"不超过20字的理由"}`

func clamp5(v int) int {
	if v < 0 {
		return 0
	}
	if v > 5 {
		return 5
	}
	return v
}

func scoreTotal(h, r, p, v, c int) int {
	weighted := 0.25*float64(h) + 0.25*float64(r) + 0.15*float64(p) + 0.20*float64(v) + 0.15*float64(c)
	return int(weighted*20 + 0.5)
}

// judgeReply 用同一个网关模型打分；解析失败就跳过这一条，绝不写脏数据。
func (b *Bridge) judgeReply(p replyPair) (scoreRow, error) {
	userMsg := fmt.Sprintf("%s\n\n【用户消息】\n%s\n\n【bot 回复】\n%s", scoreJudgePrompt, p.In, p.Out)
	msg, err := b.doChatTimeout([]chatMsg{{Role: "user", Content: userMsg}}, nil, 30*time.Second)
	if err != nil {
		return scoreRow{}, err
	}
	content := strings.TrimSpace(msg.Content)
	start, end := strings.Index(content, "{"), strings.LastIndex(content, "}")
	if start < 0 || end <= start {
		return scoreRow{}, fmt.Errorf("判分响应不是 JSON: %s", truncateRunes(content, 80))
	}
	var raw struct {
		Kind string `json:"kind"`
		H    int    `json:"h"`
		R    int    `json:"r"`
		P    int    `json:"p"`
		V    int    `json:"v"`
		C    int    `json:"c"`
		Note string `json:"note"`
	}
	if err := json.Unmarshal([]byte(content[start:end+1]), &raw); err != nil {
		return scoreRow{}, err
	}
	note := raw.Note
	if strings.EqualFold(strings.TrimSpace(raw.Kind), "data") && !strings.Contains(note, "data") {
		note = "data " + note
	}
	row := scoreRow{
		Date: time.Now().Format("2006-01-02"), At: time.Now().Format(time.RFC3339),
		Conversation: p.Conversation, MessageID: p.MessageID, User: p.User, In: p.In, Out: p.Out,
		H: clamp5(raw.H), R: clamp5(raw.R), P: clamp5(raw.P), V: clamp5(raw.V), C: clamp5(raw.C),
		Note: truncateRunes(note, 40), Hash: scorePairHash(p),
	}
	row.Total = scoreTotal(row.H, row.R, row.P, row.V, row.C)
	return row, nil
}

// isScoringNoise 排除自测消息：用户明说"只回复 XX"时，回复必然没有钩子也没有接话口，
// 拿它算文风分只会把基线拖低（实测 10 条自测把均分从 73 拉到 41）。
func isScoringNoise(userText string) bool {
	for _, marker := range []string{"只回复", "只回答", "不用解释", "严格输出", "回归测试", "部署后测试", "切换测试", "识别测试"} {
		if strings.Contains(userText, marker) {
			return true
		}
	}
	return false
}

func (b *Bridge) loadScoredHashes() map[string]bool {
	seen := map[string]bool{}
	f, err := os.Open(b.cfg().ScoreOutput)
	if err != nil {
		return seen
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		var r scoreRow
		if json.Unmarshal(sc.Bytes(), &r) == nil && r.Hash != "" {
			seen[r.Hash] = true
		}
	}
	return seen
}

// RunReplyScoring 给最近 limit 条回复判分并追加落盘；已评过的不重复花钱。
func (b *Bridge) RunReplyScoring(limit int) (map[string]any, error) {
	if limit <= 0 {
		limit = b.cfg().ScoreBatch
	}
	if !b.scoreRunMu.TryLock() {
		return nil, fmt.Errorf("已有判分批次正在运行")
	}
	defer b.scoreRunMu.Unlock()
	f, err := os.Open(b.turnFile())
	if os.IsNotExist(err) {
		return map[string]any{"ok": true, "candidates": 0, "scored": 0, "skipped": 0, "failed": 0, "avg": 0}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("读日志失败: %w", err)
	}
	defer f.Close()
	if st, e := f.Stat(); e == nil && st.Size() > 2<<20 {
		if _, e := f.Seek(st.Size()-2<<20, 0); e != nil {
			return nil, e
		}
	}
	var lines []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		lines = append(lines, sc.Text())
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	pairs := collectReplyPairs(lines, limit)
	seen := b.loadScoredHashes()

	out, err := os.OpenFile(b.cfg().ScoreOutput, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, fmt.Errorf("打开评分文件失败: %w", err)
	}
	defer out.Close()

	scored, skipped, failed := 0, 0, 0
	var sum int
	for _, p := range pairs {
		if seen[scorePairHash(p)] {
			skipped++
			continue
		}
		row, err := b.judgeReply(p)
		if err != nil {
			failed++
			log.Printf("[qqbot] [score] 判分失败 user=%s: %v", p.User, err)
			continue
		}
		raw, _ := json.Marshal(row)
		if _, err := out.Write(append(raw, '\n')); err != nil {
			return nil, err
		}
		scored++
		sum += row.Total
	}
	avg := 0
	if scored > 0 {
		avg = sum / scored
	}
	log.Printf("[qqbot] [score] done scored=%d skipped=%d failed=%d avg=%d", scored, skipped, failed, avg)
	return map[string]any{"ok": true, "candidates": len(pairs), "scored": scored, "skipped": skipped, "failed": failed, "avg": avg}, nil
}

// scoringTrend 按天聚合，给出每日均分与各维度均分——用于看"是不是在变好"。
func (b *Bridge) scoringTrend(days int) map[string]any {
	f, err := os.Open(b.cfg().ScoreOutput)
	if err != nil {
		return map[string]any{"ok": true, "days": []any{}, "note": "还没有评分数据"}
	}
	defer f.Close()
	type agg struct {
		n             int
		sum           int
		h, r, p, v, c int
	}
	byDay := map[string]*agg{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		var row scoreRow
		if json.Unmarshal(sc.Bytes(), &row) != nil || row.Date == "" {
			continue
		}
		a := byDay[row.Date]
		if a == nil {
			a = &agg{}
			byDay[row.Date] = a
		}
		a.n++
		a.sum += row.Total
		a.h += row.H
		a.r += row.R
		a.p += row.P
		a.v += row.V
		a.c += row.C
	}
	dates := make([]string, 0, len(byDay))
	for d := range byDay {
		dates = append(dates, d)
	}
	sort.Strings(dates)
	if days > 0 && len(dates) > days {
		dates = dates[len(dates)-days:]
	}
	out := make([]map[string]any, 0, len(dates))
	for _, d := range dates {
		a := byDay[d]
		if a.n == 0 {
			continue
		}
		out = append(out, map[string]any{
			"date": d, "count": a.n, "avg": a.sum / a.n,
			"h": a.h / a.n, "r": a.r / a.n, "p": a.p / a.n, "v": a.v / a.n, "c": a.c / a.n,
		})
	}
	return map[string]any{"ok": true, "days": out}
}

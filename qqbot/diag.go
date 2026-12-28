package qqbot

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log"
	"strconv"
	"strings"
	"time"
)

// deadlineOr 取 ctx 截止时间；没有截止时间时退回给定时间（避免记出天文数字）。
func deadlineOr(ctx context.Context, fallback time.Time) time.Time {
	if d, ok := ctx.Deadline(); ok {
		return d
	}
	return fallback
}

// 失败诊断：目标是"看日志就能复现"，所以记录请求构成 + 上游原始错误体 + 内容指纹。
// 硬边界：不写密钥、不写图片 base64 正文、不写完整对话内容（只留最后一句用户话，截断）。
const diagBodyLimit = 2000

// diagCollapse 把多行/HTML 压成一行，避免一条错误在日志里铺几十行。
func diagCollapse(s string) string {
	s = strings.NewReplacer("\r", " ", "\n", " ", "\t", " ").Replace(s)
	return strings.Join(strings.Fields(s), " ")
}

// diagMsgShape 消息构成（角色:字数），用来判断是 system 太长、历史太多还是本轮异常。
func diagMsgShape(msgs []chatMsg) string {
	parts := make([]string, 0, len(msgs))
	for _, m := range msgs {
		parts = append(parts, m.Role+":"+strconv.Itoa(len([]rune(m.Content))))
	}
	return strings.Join(parts, ",")
}

// diagDigest 内容指纹：同一份请求复现时应得到同一个 digest，便于比对"是不是同一条又失败了"。
func diagDigest(msgs []chatMsg) string {
	h := sha256.New()
	for _, m := range msgs {
		h.Write([]byte(m.Role))
		h.Write([]byte{0})
		h.Write([]byte(m.Content))
		h.Write([]byte{1})
	}
	return hex.EncodeToString(h.Sum(nil))[:12]
}

// diagImages 图片来源摘要（只记类型和长度，不记 base64）。
func diagImages(imgs []string) string {
	if len(imgs) == 0 {
		return "0"
	}
	kinds := make([]string, 0, len(imgs))
	for _, u := range imgs {
		switch {
		case strings.HasPrefix(u, "data:image/"):
			kinds = append(kinds, "inline:"+strconv.Itoa(len(u)))
		case strings.HasPrefix(u, "https://"):
			kinds = append(kinds, "https")
		default:
			kinds = append(kinds, "other")
		}
	}
	return strconv.Itoa(len(imgs)) + "[" + strings.Join(kinds, ",") + "]"
}

func diagImagesOf(msgs []chatMsg) []string {
	var out []string
	for _, m := range msgs {
		out = append(out, m.ImageURLs...)
	}
	return out
}

func diagOrNone(s string) string {
	if strings.TrimSpace(s) == "" {
		return "-"
	}
	return s
}

// logChatRequestDiag 记录一次推理请求的完整可复现上下文。
func logChatRequestDiag(model, eff string, timeout time.Duration, msgs []chatMsg, toolCount int, extra string) {
	last := ""
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == "user" {
			last = truncateRunes(diagCollapse(msgs[i].Content), 120)
			break
		}
	}
	log.Printf("[diag] chat_request model=%s effort=%s timeout_ms=%d msgs=%d shape=%s tools=%d images=%s digest=%s%s last_user=%q",
		model, diagOrNone(eff), timeout.Milliseconds(), len(msgs), diagMsgShape(msgs),
		toolCount, diagImages(diagImagesOf(msgs)), diagDigest(msgs), extra, last)
}

// logChatBodyDiag 记录上游原始错误体——这是"复现"最关键的一块，之前只留了 code。
func logChatBodyDiag(status int, body []byte) {
	log.Printf("[diag] chat_error_body status=%d len=%d body=%q", status, len(body), truncateRunes(diagCollapse(string(body)), diagBodyLimit))
}

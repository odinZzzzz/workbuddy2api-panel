package qqbot

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"time"
)

// sendPrivateText 直接往指定 QQ 发一条私聊文本（不经过会话/闸门/recheck）。
// 用于告警：模型挂了恰恰最需要一条不依赖模型的通道。
func (b *Bridge) sendPrivateText(uid int64, text string) error {
	if uid == 0 || strings.TrimSpace(text) == "" {
		return nil
	}
	payload := map[string]any{
		"user_id": uid,
		"message": []map[string]any{{"type": "text", "data": map[string]string{"text": text}}},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.cfg().OneBotAPI+"/send_private_msg", bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if b.cfg().OneBotToken != "" {
		req.Header.Set("Authorization", "Bearer "+b.cfg().OneBotToken)
	}
	resp, err := b.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 32<<10))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("onebot %d: %s", resp.StatusCode, truncateRunes(string(body), 120))
	}
	var r struct {
		RetCode int    `json:"retcode"`
		Msg     string `json:"message"`
	}
	if json.Unmarshal(body, &r) == nil && r.RetCode != 0 {
		return fmt.Errorf("onebot retcode=%d msg=%s", r.RetCode, r.Msg)
	}
	return nil
}

// alertFailure 生成失败时私聊告警主人；同一类失败按 fail_alert_cooldown_seconds 限流。
// 告警正文只放定位所需信息（位置、原因分类、上游错误摘要），不搬用户聊天内容。
func (b *Bridge) alertFailure(reason, key, name string, ev *Event, cause error) {
	uid := b.cfg().FailAlertUser
	if uid == 0 {
		return
	}
	bucket := reason + "|" + errorBucket(cause)
	if !b.allowFailAlert(bucket) {
		log.Printf("[qqbot] fail_alert suppressed bucket=%s key=%s", bucket, key)
		return
	}
	where := "私聊"
	if ev != nil && ev.MessageType == "group" {
		where = fmt.Sprintf("群%d", ev.GroupID)
	}
	var b2 strings.Builder
	fmt.Fprintf(&b2, "【生成失败】%s %s(%d)", where, name, userOf(ev))
	fmt.Fprintf(&b2, "\n原因=%s | %s", reason, errorBucket(cause))
	if advice := alertAdvice(cause); advice != "" {
		fmt.Fprintf(&b2, "\n处置=%s", advice)
	}
	if cause != nil {
		fmt.Fprintf(&b2, "\n上游=%s", truncateRunes(strings.ReplaceAll(cause.Error(), "\n", " "), 220))
	}
	if ev != nil && ev.MessageID != 0 {
		fmt.Fprintf(&b2, "\n消息ID=%d", ev.MessageID)
	}
	b2.WriteString("\n（这条没回给会话；详情见 qqbot.log 的 [diag]）")
	if err := b.sendPrivateText(uid, b2.String()); err != nil {
		log.Printf("[qqbot] fail_alert send failed: %v", err)
	}
}

func userOf(ev *Event) int64 {
	if ev == nil {
		return 0
	}
	return ev.UserID
}

// alertAdvice 把失败归类成"下一步该干什么"，省得每次告警都要回头翻日志判断。
// 只给动作建议，不代替排查：日志里仍有完整上游原文。
func alertAdvice(err error) string {
	if err == nil {
		return "模型只产出了思考没有正文；可观察是否集中在高思考档"
	}
	if ge, ok := err.(*gatewayHTTPError); ok {
		switch {
		case ge.Status == 401 || ge.Status == 403:
			return "账号鉴权失效，需要重新登录该 realm 的账号"
		case ge.Status == 429:
			return "上游限流，通常自愈；持续出现再看账号额度"
		case ge.Status == 503 || ge.Status == 502 || ge.Status == 504:
			return "上游全局不可用，检查网关账号池健康（healthz 的 realm_servable）"
		case ge.Status == 400 && ge.Code == "image_invalid":
			return "图片被上游判无效，多为会话残留或图片源失效"
		case ge.Status == 400:
			return "请求被上游拒绝，看 chat_error_body 的 code"
		}
		return "网关返回非 200，看 chat_error_body"
	}
	switch errorBucket(err) {
	case "timeout":
		return "模型超时；可考虑降档或延长 chat_timeout_seconds"
	case "transport":
		return "连不上网关；先查网关是否存活与网络"
	case "empty_retry":
		return "降档重试也失败，多半是上游异常"
	case "too_large":
		return "响应体超限，检查网关是否返回了异常大内容"
	}
	return ""
}

// allowFailAlert 同一 bucket 在冷却窗口内只放一条。
func (b *Bridge) allowFailAlert(bucket string) bool {
	cd := time.Duration(b.cfg().FailAlertCooldownSeconds) * time.Second
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.failAlerts == nil {
		b.failAlerts = map[string]time.Time{}
	}
	now := time.Now()
	if t, ok := b.failAlerts[bucket]; ok && cd > 0 && now.Sub(t) < cd {
		return false
	}
	for k, t := range b.failAlerts {
		if cd > 0 && now.Sub(t) >= cd {
			delete(b.failAlerts, k)
		}
	}
	b.failAlerts[bucket] = now
	return true
}

// errorBucket 把错误压成稳定分类，用于告警限流与日志聚合。
func errorBucket(err error) string {
	if err == nil {
		return "none"
	}
	if ge, ok := err.(*gatewayHTTPError); ok {
		return fmt.Sprintf("gateway_%d_%s", ge.Status, ge.Code)
	}
	msg := err.Error()
	switch {
	case strings.Contains(msg, "empty_retry"):
		return "empty_retry"
	case strings.Contains(msg, "context deadline") || strings.Contains(msg, "timeout"):
		return "timeout"
	case strings.Contains(msg, "gateway transport"):
		return "transport"
	case strings.Contains(msg, "response_too_large"):
		return "too_large"
	}
	return "other"
}

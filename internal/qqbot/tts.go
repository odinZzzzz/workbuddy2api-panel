package qqbot

// tts.go 语音回复：调本地 TTS 网关（ComfyUI + Breeze TTS 2，御姐音）发 QQ 语音。
//
// 为什么只支持"口头禅库"而不是任意文本：
//   本机 RTX 5060 8GB，Breeze TTS 2 要 4.86GB 权重，显存装不下 → 每帧从 CPU 换权重，
//   实测单句要 ~90 秒（长句 270 秒）。所以只预生成一批高频台词存缓存，命中秒回；
//   没预录的句子直接失败——宁可不说，也不让用户干等一分半。
//
// 链路：bot(ct-game) → frp 20432 → 本地 8199 TTS 网关 → ComfyUI 8188 → mp3 缓存

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// ttsMaxBytes 语音内联上限（mp3 64kbps，10 秒约 80KB，8MB 足够）。
const ttsMaxBytes = 8 << 20

// ttsTimeout 单次请求超时。命中缓存是毫秒级；未命中会返回 202（立即返回，不等生成）。
const ttsTimeout = 20 * time.Second

// ttsFetch 调 TTS 网关取语音。
//
// 返回 (音频字节, 是否命中缓存, 已预录台词清单, error)：
//   - 命中 → (data, true, nil, nil)
//   - 未预录 → (nil, false, available, nil)（网关回 202，available 让模型自我纠正）
//   - 出错 → (nil, false, nil, err)
func (b *Bridge) ttsFetch(text string) ([]byte, bool, []string, error) {
	base := strings.TrimRight(strings.TrimSpace(b.cfg().TTSURL), "/")
	if base == "" {
		return nil, false, nil, errors.New("语音未启用（tts_url 为空）")
	}
	body, err := json.Marshal(map[string]string{"text": text})
	if err != nil {
		return nil, false, nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), ttsTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/tts", bytes.NewReader(body))
	if err != nil {
		return nil, false, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if tok := strings.TrimSpace(b.cfg().TTSToken); tok != "" {
		req.Header.Set("X-TTS-Token", tok)
	}
	resp, err := b.client.Do(req)
	if err != nil {
		return nil, false, nil, fmt.Errorf("TTS 请求失败: %w", err)
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusOK:
		data, err := io.ReadAll(io.LimitReader(resp.Body, ttsMaxBytes+1))
		if err != nil {
			return nil, false, nil, err
		}
		if len(data) > ttsMaxBytes {
			return nil, false, nil, errors.New("语音过大")
		}
		if len(data) == 0 {
			return nil, false, nil, errors.New("语音为空")
		}
		return data, true, nil, nil
	case http.StatusAccepted:
		// 202 = 未预录，已入队。bot 不等（生成要 90 秒），把已预录的清单回给模型，
		// 让它换一句能说的——否则它会一直重复同一个错句子。
		var body2 struct {
			Available []string `json:"available"`
		}
		_ = json.NewDecoder(io.LimitReader(resp.Body, 8<<10)).Decode(&body2)
		return nil, false, body2.Available, nil
	case http.StatusUnauthorized:
		return nil, false, nil, errors.New("TTS 鉴权失败（token 不对）")
	default:
		b2, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, false, nil, fmt.Errorf("TTS 返回 %d: %s", resp.StatusCode, strings.TrimSpace(string(b2)))
	}
}

// sendVoice 发 QQ 语音（record 段，base64 内联）。
//
// 为什么内联：和发图同一个坑——NapCat 走文件路径发媒体常 10s 不回调
// （`Timeout: NTEvent ... sendMsg`），base64 稳定。
func (b *Bridge) sendVoice(ev *Event, mp3 []byte) error {
	if len(mp3) == 0 {
		return errors.New("空语音")
	}
	ref := "base64://" + base64.StdEncoding.EncodeToString(mp3)
	action := "send_private_msg"
	payload := map[string]any{"message": []map[string]any{
		{"type": "record", "data": map[string]string{"file": ref}},
	}}
	if ev.MessageType == "group" {
		action = "send_group_msg"
		payload["group_id"] = ev.GroupID
	} else {
		payload["user_id"] = ev.UserID
	}
	return b.callAction(action, payload)
}

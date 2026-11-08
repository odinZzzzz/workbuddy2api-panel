package qqbot

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// douyin_read.go —— 读抖音视频（走本机 ego 浏览器服务）。
//
// 为什么不在 bot 里直接抓：抖音搜索接口要登录（status_code 2483），
// 页面正文是 SPA（fetch 回来是空壳）。本机 ego 浏览器有登录态，能真实渲染，
// 所以把"读抖音"做成一个本地服务（scripts/douyin_reader_server.py），
// bot 通过 frp 隧道调它。架构和 TTS 服务一致。
//
// 服务接口：POST /read {"url":"..."} → {"ok":true,"title":...,"core":...,"comments":[...]}

// douyinReadResp 服务返回的结构（只取 bot 用得到的字段）。
type douyinReadResp struct {
	OK          bool     `json:"ok"`
	Error       string   `json:"error"`
	VideoID     string   `json:"videoId"`
	URL         string   `json:"url"`
	Title       string   `json:"title"`
	PublishTime string   `json:"publishTime"`
	Stats       []string `json:"stats"`
	AIGenerated bool     `json:"aiGenerated"`
	Comments    []string `json:"comments"`
	Core        string   `json:"core"`
	Elapsed     float64  `json:"elapsed"`
	Raw         string   `json:"raw"`
}

// douyinReaderRequest 调一次 reader 服务。
func (b *Bridge) douyinReaderRequest(path string, payload map[string]any) (*douyinReadResp, error) {
	cfg := b.cfg()
	base := strings.TrimRight(strings.TrimSpace(cfg.DouyinReaderURL), "/")
	if base == "" {
		return nil, fmt.Errorf("抖音读取服务未配置（douyin_reader_url 为空）")
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+path, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if tok := strings.TrimSpace(cfg.DouyinReaderToken); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := b.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("抖音读取服务不可达: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return nil, fmt.Errorf("抖音读取服务鉴权失败（token 不对）")
	}
	var out douyinReadResp
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("抖音读取服务返回无法解析: %w", err)
	}
	return &out, nil
}

// renderDouyinRead 把结构化结果渲染成模型可读的文本。
func renderDouyinRead(r *douyinReadResp) string {
	var b strings.Builder
	b.WriteString("抖音视频：")
	b.WriteString(strings.TrimSpace(r.Title))
	b.WriteString("\n")
	if r.PublishTime != "" {
		b.WriteString("发布时间：")
		b.WriteString(r.PublishTime)
		b.WriteString("\n")
	}
	if len(r.Stats) >= 4 {
		// 抖音页面固定顺序：点赞 / 评论 / 收藏 / 分享
		fmt.Fprintf(&b, "数据：点赞 %s｜评论 %s｜收藏 %s｜分享 %s\n",
			r.Stats[0], r.Stats[1], r.Stats[2], r.Stats[3])
	}
	if r.AIGenerated {
		b.WriteString("（作者声明：内容由 AI 生成）\n")
	}
	if c := strings.TrimSpace(r.Core); c != "" {
		b.WriteString("正文与评论：\n")
		b.WriteString(truncateRunes(c, 1200))
	}
	return strings.TrimRight(b.String(), "\n")
}

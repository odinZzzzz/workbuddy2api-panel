package qqbot

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func imagesRecoverableWithoutRefetch(msgs []chatMsg) bool {
	for _, m := range msgs {
		for _, ref := range m.ImageURLs {
			if !strings.HasPrefix(ref, "data:image/") {
				return false
			}
		}
	}
	return true
}

// isBareImageName 判断是否为"只有文件名、没有 scheme/路径"的图片引用（NapCat file 字段形态）。
func isBareImageName(ref string) bool {
	if ref == "" || strings.Contains(ref, "://") || strings.ContainsAny(ref, `/\`) || strings.HasPrefix(ref, "data:") {
		return false
	}
	switch strings.ToLower(filepath.Ext(ref)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".bmp":
		return true
	}
	return false
}

// Resolve only QQ image references via the configured loopback OneBot service.
// Never read arbitrary local paths supplied by chat messages.
func (b *Bridge) recoverQQImages(ev *Event, images []string) []string {
	out := append([]string(nil), images...)
	if ev == nil {
		return out
	}
	var segs []segment
	if json.Unmarshal(ev.Message, &segs) != nil {
		return out
	}
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	for i, ref := range out {
		file := ""
		if isBareImageName(ref) {
			// 只有 file 没有 url 的图片段（实测常见）：直接按文件名走 NapCat get_image。
			file = ref
		} else {
			u, e := url.Parse(ref)
			if e != nil || u.Scheme != "https" || !(u.Hostname() == "multimedia.nt.qq.com.cn" || u.Hostname() == "gchat.qpic.cn" || u.Hostname() == "c2cpicdw.qpic.cn") {
				continue
			}
			for _, s := range segs {
				if s.Type == "image" && s.Data.URL == ref {
					file = s.Data.File
					break
				}
			}
		}
		if file == "" {
			continue
		}
		base, e := url.Parse(b.cfg().OneBotAPI)
		if e != nil || base.Hostname() != "127.0.0.1" {
			continue
		}
		payload, _ := json.Marshal(map[string]string{"file": file})
		req, e := http.NewRequestWithContext(ctx, "POST", strings.TrimRight(b.cfg().OneBotAPI, "/")+"/get_image", bytes.NewReader(payload))
		if e != nil {
			continue
		}
		req.Header.Set("Content-Type", "application/json")
		if tok := b.cfg().OneBotToken; tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		resp, e := client.Do(req)
		if e != nil {
			continue
		}
		raw, e := io.ReadAll(io.LimitReader(resp.Body, 65536))
		resp.Body.Close()
		if e != nil || resp.StatusCode != 200 {
			continue
		}
		var result struct {
			Status  string `json:"status"`
			Retcode int    `json:"retcode"`
			Data    struct {
				File string `json:"file"`
			} `json:"data"`
		}
		if json.Unmarshal(raw, &result) != nil || result.Status != "ok" || result.Retcode != 0 {
			continue
		}
		if data := qqCachedImage(result.Data.File, "/root/.config/QQ"); data != "" {
			out[i] = data
		}
	}
	return out
}

func qqCachedImage(candidate, root string) string {
	root, e := filepath.EvalSymlinks(root)
	if e != nil {
		return ""
	}
	p, e := filepath.EvalSymlinks(candidate)
	if e != nil {
		return ""
	}
	rel, e := filepath.Rel(root, p)
	if e != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) || filepath.IsAbs(rel) {
		return ""
	}
	f, e := os.Open(p)
	if e != nil {
		return ""
	}
	defer f.Close()
	st, e := f.Stat()
	if e != nil || !st.Mode().IsRegular() || st.Size() > 8<<20 {
		return ""
	}
	data, e := io.ReadAll(io.LimitReader(f, (8<<20)+1))
	if e != nil || len(data) > 8<<20 {
		return ""
	}
	mime := http.DetectContentType(data)
	switch mime {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
	default:
		return ""
	}
	return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data)
}

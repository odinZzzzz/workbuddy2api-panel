package qqbot

import (
	"context"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// web_search.go —— 让 bot 能自己上网查。
//
// 为什么用 Bing：实测手机容器里 bing/google 都回 200，DuckDuckGo 回 202（反爬挑战页）。
// Google 抓 HTML 会被 consent 墙拦，Bing 的结果结构最稳（ul#b_results > li.b_algo）。
//
// 不引入搜索 API key：这个能力是给"探索"用的，偶尔查一下，
// 不值得为它维护一份付费 key，也不需要高并发。

const (
	searchUA      = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36"
	searchMaxHits = 6
)

var (
	// Bing 的结果块：li class="b_algo" 里包着 h2>a 和摘要
	reBingBlock = regexp.MustCompile(`(?is)<li class="b_algo".*?</li>`)
	reBingLink  = regexp.MustCompile(`(?is)<h2[^>]*>\s*<a[^>]+href="([^"]+)"[^>]*>(.*?)</a>`)
	reBingSnip  = regexp.MustCompile(`(?is)<p[^>]*>(.*?)</p>`)
	reTag       = regexp.MustCompile(`(?is)<[^>]+>`)
	reSpace     = regexp.MustCompile(`\s+`)
)

// stripHTML 去标签 + 解实体 + 压空白。
func stripHTML(s string) string {
	s = reTag.ReplaceAllString(s, "")
	s = html.UnescapeString(s)
	s = reSpace.ReplaceAllString(s, " ")
	return strings.TrimSpace(s)
}

// searchWeb 查 Bing，返回「标题 / 链接 / 摘要」的纯文本列表。
func searchWeb(query string, limit int) (string, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return "", fmt.Errorf("需要 query")
	}
	if limit <= 0 || limit > searchMaxHits {
		limit = searchMaxHits
	}

	u := "https://www.bing.com/search?q=" + url.QueryEscape(query) + "&setlang=zh-CN&count=12"
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", searchUA)
	req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9,en;q=0.8")
	req.Header.Set("Accept", "text/html,application/xhtml+xml")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("搜索请求失败: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("搜索返回 HTTP %d", resp.StatusCode)
	}

	blocks := reBingBlock.FindAllString(string(body), -1)
	if len(blocks) == 0 {
		return "（没搜到结果，换个关键词或换英文再试）", nil
	}

	var sb strings.Builder
	n := 0
	for _, blk := range blocks {
		m := reBingLink.FindStringSubmatch(blk)
		if m == nil {
			continue
		}
		link := html.UnescapeString(m[1])
		title := stripHTML(m[2])
		if title == "" || strings.HasPrefix(link, "https://www.bing.com") {
			continue
		}
		snip := ""
		if sm := reBingSnip.FindStringSubmatch(blk); sm != nil {
			snip = stripHTML(sm[1])
		}
		n++
		fmt.Fprintf(&sb, "%d. %s\n   %s\n", n, title, link)
		if snip != "" {
			fmt.Fprintf(&sb, "   %s\n", truncateRunes(snip, 180))
		}
		if n >= limit {
			break
		}
	}
	if n == 0 {
		return "（没解析到结果，换个关键词再试）", nil
	}
	return strings.TrimRight(sb.String(), "\n"), nil
}

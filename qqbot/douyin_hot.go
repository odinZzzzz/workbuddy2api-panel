package qqbot

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// douyin_hot.go —— 抖音热榜。
//
// 实测（2026-11-08）：
//   - 热榜接口**免登可用**：https://www.iesdouyin.com/web/api/v2/hotsearch/billboard/word/
//     返回 {"word_list":[{"word":"成都蓉城致歉","hot_value":11904903,"label":3}, ...]}
//   - 搜索接口**需要登录**：douyin.com/aweme/v1/web/general/search/single/
//     回 {"status_code":2483,"status_msg":"请先登录，再继续搜索吧"}
//   - 页面正文是 SPA，直接 fetch 拿不到内容
//
// 所以这里只做热榜（能白嫖的那部分）。搜索要另想办法（cookie 或本地浏览器服务）。

// douyinHotURL 独立成变量（不是 const）是为了让单测能指向 httptest 服务。
var douyinHotURL = "https://www.iesdouyin.com/web/api/v2/hotsearch/billboard/word/"

// douyinHotTTL 热榜缓存时长。榜单变化不快，10 分钟足够，也免得群里连问几次就打几次。
var douyinHotTTL = 10 * time.Minute

// douyinHotItem 一条热榜。
type douyinHotItem struct {
	Word     string `json:"word"`
	HotValue int64  `json:"hot_value"`
	Label    int    `json:"label"`
}

// douyinHotCache 全局缓存（进程内单例）。
var douyinHotCache struct {
	mu   sync.Mutex
	at   time.Time
	list []douyinHotItem
	err  error
}

// fetchDouyinHot 取热榜（带缓存）。force=true 时忽略缓存。
func fetchDouyinHot(force bool) ([]douyinHotItem, error) {
	douyinHotCache.mu.Lock()
	defer douyinHotCache.mu.Unlock()

	if !force && !douyinHotCache.at.IsZero() && time.Since(douyinHotCache.at) < douyinHotTTL {
		return douyinHotCache.list, douyinHotCache.err
	}

	req, err := http.NewRequest(http.MethodGet, douyinHotURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/120.0 Safari/537.36")
	req.Header.Set("Referer", "https://www.douyin.com/")

	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		douyinHotCache.at = time.Now()
		douyinHotCache.err = fmt.Errorf("抖音热榜请求失败: %w", err)
		return nil, douyinHotCache.err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}

	var env struct {
		WordList   []douyinHotItem `json:"word_list"`
		StatusCode int             `json:"status_code"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return nil, fmt.Errorf("抖音热榜解析失败: %w", err)
	}
	if len(env.WordList) == 0 {
		return nil, fmt.Errorf("抖音热榜暂无数据（status_code=%d）", env.StatusCode)
	}

	douyinHotCache.at = time.Now()
	douyinHotCache.list = env.WordList
	douyinHotCache.err = nil
	return env.WordList, nil
}

// formatHotValue 热度换算成"1234.5万"这种可读形式。
func formatHotValue(v int64) string {
	if v >= 100000000 {
		return fmt.Sprintf("%.1f亿", float64(v)/100000000)
	}
	if v >= 10000 {
		return fmt.Sprintf("%.1f万", float64(v)/10000)
	}
	return fmt.Sprintf("%d", v)
}

// renderDouyinHot 把热榜渲染成每行一条（符合"列表每行一条"的排版要求）。
func renderDouyinHot(items []douyinHotItem, limit int) string {
	if limit <= 0 {
		limit = 10
	}
	if limit > 20 {
		limit = 20
	}
	if len(items) < limit {
		limit = len(items)
	}
	var b strings.Builder
	b.WriteString("抖音热榜（实时）：\n")
	for i := 0; i < limit; i++ {
		fmt.Fprintf(&b, "%d. %s（%s）\n", i+1, items[i].Word, formatHotValue(items[i].HotValue))
	}
	return strings.TrimRight(b.String(), "\n")
}

// resetDouyinHotCache 清缓存（仅测试用：全局缓存会跨用例串数据）。
func resetDouyinHotCache() {
	douyinHotCache.mu.Lock()
	defer douyinHotCache.mu.Unlock()
	douyinHotCache.at = time.Time{}
	douyinHotCache.list = nil
	douyinHotCache.err = nil
}

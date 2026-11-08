package qqbot

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
)

// kb.go —— 三角洲行动知识库（预设，可扩展）。
//
// 定位：群友问游戏相关问题时，给模型一份**短小的事实底稿**，避免它凭印象编
// （地图名、密码规则、工具在哪查）。条目刻意短：KB 是"事实卡"，不是攻略书。
//
// 结构：每条有 关键词（命中就注入） + 正文。命中方式是最朴素的子串匹配——够用、
// 可预测、零依赖；比向量检索更适合这种几十条的小库。
//
// 数据来源：kkrb.net（三角洲行动一图流）实测抓取 + 公开资料；每日密码是实时接口
// （见 kkrb.go），不写死在 KB 里。

// KBEntry 一条知识。
type KBEntry struct {
	Keys []string `json:"keys"`
	Text string   `json:"text"`
}

// kbEntries 内置知识库。
var kbEntries = []KBEntry{
	{
		Keys: []string{"每日密码", "密码门", "今天密码", "密码是多少", "地图密码"},
		Text: "每日地图密码：每张图有一处密码门/保险箱，密码每天 0 点刷新，六张图各不相同。\n" +
			"数据源是 kkrb.net 的实时接口，直接问「今日密码」我就去查（有 10 分钟缓存）。\n" +
			"地图代号：零号大坝 / 长弓溪谷 / 巴克什 / 航天基地 / 潮汐监狱 / AZ3。",
	},
	{
		Keys: []string{"烽火地带", "撤离模式", "撤离", "摸金"},
		Text: "烽火地带（撤离玩法）：带装备进图搜刮，撤出才算收益，死了全丢。\n" +
			"核心是路线规划与风险控制：撤离点位置、卡战备（装备价值门槛）、钥匙房收益、容器刷新点。\n" +
			"新手建议先跑熟一张图（零号大坝最好上手），别一上来堆贵装备。",
	},
	{
		Keys: []string{"全面战场", "大战场", "攻防", "64人"},
		Text: "全面战场（大战场）：大规模攻防对抗，含载具与固定点位争夺。\n" +
			"和烽火地带是两套玩法：大战场拼团队与兵种配合，烽火地带拼搜刮与撤离。",
	},
	{
		Keys: []string{"卡战备", "战备值", "装备门槛"},
		Text: "卡战备：按对局要求的装备价值下限凑够装备分（不是越贵越好，够线即可）。\n" +
			"省钱的常见做法是低价枪械+高价值配件/弹药凑线；kkrb 有「自动搭配卡战备」工具可以直接抄。",
	},
	{
		Keys: []string{"钥匙房", "钥匙", "门卡"},
		Text: "钥匙房：用钥匙/门卡开的高价值房间，出货看脸但期望收益通常高于普通容器。\n" +
			"注意钥匙有耐久/次数，别在低价值局里浪费。",
	},
	{
		Keys: []string{"特勤处", "制造", "工作台", "制药台", "防具台"},
		Text: "特勤处：用材料制造物品再卖，赚差价。四类台子（技术中心/工作台/制药台/防具台）产物利润差异大。\n" +
			"kkrb 首页每天给「制造产物推荐」：当前利润、理想售价、建议卖出时段（价格随时段波动）。",
	},
	{
		Keys: []string{"交易行", "物价", "利润", "倒卖"},
		Text: "交易行：玩家间买卖，价格随时段波动（凌晨/上午/中午差异明显）。\n" +
			"kkrb 提供「高价格浮动制造材料」「兑换子弹利润」等榜单，适合抄作业。",
	},
	{
		Keys: []string{"工具", "在哪查", "网站", "一图流", "kkrb", "kkrb.net"},
		Text: "三角洲常用工具站：kkrb.net（三角洲行动一图流，作者 @Key725）。\n" +
			"首页 https://www.kkrb.net/?viewpage=overview 汇总每日密码、制造利润、子弹热度、材料浮动价。\n" +
			"常用子工具：密码门密码、制造产物利润、热门查询子弹前十、自动搭配卡战备、综合点位地图工具、\n" +
			"钥匙房信息、武器/防具基础数据一览、瞄具开镜样式、NPC血量护甲数据、胸挂背包内部样式、\n" +
			"特勤处升级花销、扩容箱兑换价格、模拟容器搜索、活动日历、新手攻略、三角洲小知识。\n" +
			"官方 Q 群 1035748373（站长的群，不是我们的）。",
	},
	{
		Keys: []string{"官网", "最新资讯", "更新公告", "公告", "新闻", "赛季", "联动", "活动"},
		Text: "官网资讯（df.qq.com）：公告/新闻/赛事/视频都在「媒体中心」和「活动中心」。\n" +
			"首页 https://df.qq.com/cp/a20240906main/index.html ；活动中心 https://df.qq.com/cp/a20240906main/actlist.html 。\n" +
			"官网最新内容流（视频/赛事/干员档案）我直接查（official_news），给标题+日期+详情链接；\n" +
			"注意：官网「公告/新闻」列表的接口取不到（需要页面侧参数），别硬编公告内容，给链接让用户自己看；\n" +
			"要「日历式」看活动时间就用 chart_events（数据来自 kkrb 活动表）。",
	},
	{
		Keys: []string{"地图", "零号大坝", "长弓溪谷", "巴克什", "航天基地", "潮汐监狱", "az3"},
		Text: "当前六张图：零号大坝（新手友好、结构简单）、长弓溪谷（开阔、狙击多）、巴克什（城区巷战）、\n" +
			"航天基地（室内多、CQB）、潮汐监狱（多层、风险高）、AZ3（较小、节奏快）。\n" +
			"具体点位/撤离点/钥匙房位置建议查 kkrb 的「综合点位地图工具」，我只给方向不给坐标。",
	},
}

// matchKB 返回与本条消息相关的知识（最多 limit 条）。
//
// 命中即注入；多条命中按命中关键词数量排序（越相关越靠前）。
func matchKB(text string, limit int) []KBEntry {
	return matchKBIn(kbEntries, text, limit)
}

// matchKBIn 在给定条目集合里匹配（内置 + 外部目录合并后用）。
func matchKBIn(entries []KBEntry, text string, limit int) []KBEntry {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	lower := strings.ToLower(text)
	type scored struct {
		e     KBEntry
		score int
	}
	var hits []scored
	for _, e := range entries {
		score := 0
		for _, k := range e.Keys {
			if k != "" && strings.Contains(lower, strings.ToLower(k)) {
				score++
			}
		}
		if score > 0 {
			hits = append(hits, scored{e, score})
		}
	}
	// 简单插入排序（条数很少）
	for i := 1; i < len(hits); i++ {
		for j := i; j > 0 && hits[j].score > hits[j-1].score; j-- {
			hits[j], hits[j-1] = hits[j-1], hits[j]
		}
	}
	if limit > 0 && len(hits) > limit {
		hits = hits[:limit]
	}
	out := make([]KBEntry, 0, len(hits))
	for _, h := range hits {
		out = append(out, h.e)
	}
	return out
}

// kbDirCache 外部知识库缓存（按目录签名失效）。
//
// 为什么不用"目录 mtime"：**覆盖写同名文件不会改目录 mtime**（只有新建/删除才改），
// 导致改了卡片内容却仍读旧缓存——实测踩过：更新卡战备的 keys 后 bot 一直查不到，
// 重启才生效。改用「文件数 + 各文件 mtime/size 的聚合哈希」做签名。
var kbDirCache struct {
	mu      sync.Mutex
	dir     string
	sig     string
	entries []KBEntry
}

// loadKBDir 读目录下的 *.md 知识卡。
//
// 文件格式（首行声明关键词，其余为正文）：
//
//	keys: 密码, 密码门
//	---
//	正文可以多行……
//
// 目录 mtime 变了才重读，避免每条消息都扫盘。
// dirSignature 计算目录内容签名：文件数 + 每个 .md 的 mtime/size 聚合。
// 覆盖写同名文件会改变 size 或 mtime → 签名变化 → 缓存失效（这是关键）。
func dirSignature(dir string) (string, bool) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", false
	}
	var n int
	var h uint64 = 1469598103934665603 // FNV offset
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".md") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		n++
		// 混入 size 与 mtime（纳秒），逐项扰动哈希
		v := uint64(info.Size())<<20 ^ uint64(info.ModTime().UnixNano())
		h ^= v + 0x9e3779b97f4a7c15 + (h << 6) + (h >> 2)
	}
	return fmt.Sprintf("%d-%d", n, h), true
}

func loadKBDir(dir string) []KBEntry {
	if strings.TrimSpace(dir) == "" {
		return nil
	}
	sig, ok := dirSignature(dir)
	if !ok {
		return nil
	}
	kbDirCache.mu.Lock()
	defer kbDirCache.mu.Unlock()
	if kbDirCache.dir == dir && kbDirCache.sig == sig {
		return kbDirCache.entries
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []KBEntry
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".md") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		text := string(raw)
		keys := []string{}
		body := text
		if i := strings.IndexByte(text, '\n'); i > 0 {
			first := strings.TrimSpace(text[:i])
			if strings.HasPrefix(strings.ToLower(first), "keys:") {
				for _, kk := range strings.Split(first[5:], ",") {
					if s := strings.TrimSpace(kk); s != "" {
						keys = append(keys, s)
					}
				}
				body = strings.TrimSpace(text[i+1:])
				body = strings.TrimPrefix(body, "---")
				body = strings.TrimSpace(body)
			}
		}
		if len(keys) == 0 || body == "" {
			continue
		}
		out = append(out, KBEntry{Keys: keys, Text: body})
	}
	kbDirCache.dir = dir
	kbDirCache.sig = sig
	kbDirCache.entries = out
	return out
}

// kbContext 把命中的知识拼成给模型的一段文字（无命中返回空串）。
func (b *Bridge) kbContext(text string) string {
	// 外部目录（你自己写的）排在前面：同分时优先于内置卡——手写的事实应该盖过预设。
	entries := append(append([]KBEntry{}, loadKBDir(b.cfg().KBDir)...), kbEntries...)
	hits := matchKBIn(entries, text, 3)
	log.Printf("[qqbot] kb hit=%d entries=%d query=%.20s", len(hits), len(entries), text)
	if len(hits) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("【权威资料：下面是你**已经掌握**的事实，回答时必须采用】\n" +
		"（资料里有对应内容就直接用，不要说「我没有数据源」——那就是你的数据源）\n")
	for _, e := range hits {
		sb.WriteString("- ")
		sb.WriteString(e.Text)
		sb.WriteString("\n")
	}
	return sb.String()
}

// gunsmithCard 取「改枪码-<枪名>」卡片正文，供 **gunsmith_code 工具**调用。
//
// 设计变更（用户要求）：不再用关键词自动直出（那是命令式调度），改成注册成工具，
// 由模型自己判断何时调用。匹配规则保留（踩过坑）：
//   - 词边界匹配：M7 不能命中 M700；
//   - 多个枪名同时出现时取**最长**的那个；
//   - weapon 为空 → 返回汇总卡（列出收录了哪些枪）。
func (b *Bridge) gunsmithCard(weapon string) (string, bool) {
	if !b.cfg().KBEnabled {
		return "", false
	}
	entries := loadKBDir(b.cfg().KBDir)

	type cand struct {
		gun  string
		text string
	}
	var cands []cand
	var summary string
	for _, e := range entries {
		if len(e.Keys) == 0 {
			continue
		}
		if strings.HasPrefix(e.Text, "改枪码") {
			cands = append(cands, cand{gun: e.Keys[0], text: e.Text})
		} else if strings.Contains(e.Text, "目前收录") {
			summary = e.Text
		}
	}

	w := strings.ToUpper(strings.TrimSpace(weapon))
	if w == "" {
		if summary != "" {
			return trimCardMeta(summary), true
		}
		return "", false
	}
	// 长的优先：M700 先于 M7
	sort.Slice(cands, func(i, j int) bool { return len(cands[i].gun) > len(cands[j].gun) })
	for _, c := range cands {
		if gunMentioned(w, strings.ToUpper(c.gun)) {
			return trimCardMeta(c.text), true
		}
	}
	return "", false
}

// trimCardMeta 去掉卡片里的元信息（视频链接/抓取时间/免责说明）。
//
// 群友要的是码，不是溯源报告；链接和抓取时间留在文件里备查就行，别发给用户。
func trimCardMeta(text string) string {
	lines := strings.Split(text, "\n")
	out := make([]string, 0, len(lines))
	for _, ln := range lines {
		t := strings.TrimSpace(ln)
		if strings.HasPrefix(t, "视频链接") || strings.HasPrefix(t, "抓取时间") ||
			strings.HasPrefix(t, "（码是博主") || strings.HasPrefix(t, "(码是博主") {
			continue
		}
		out = append(out, ln)
	}
	res := strings.Join(out, "\n")
	for strings.Contains(res, "\n\n\n") {
		res = strings.ReplaceAll(res, "\n\n\n", "\n\n")
	}
	return strings.TrimSpace(res)
}

// gunMentioned 判断枪名是否在文本里**独立出现**（词边界），避免 M7 命中 M700。
func gunMentioned(upperText, upperGun string) bool {
	if upperGun == "" {
		return false
	}
	idx := 0
	for {
		i := strings.Index(upperText[idx:], upperGun)
		if i < 0 {
			return false
		}
		i += idx
		before := byte(' ')
		if i > 0 {
			before = upperText[i-1]
		}
		after := byte(' ')
		if i+len(upperGun) < len(upperText) {
			after = upperText[i+len(upperGun)]
		}
		if !isAlnum(before) && !isDigit(after) {
			return true
		}
		idx = i + len(upperGun)
	}
}

func isAlnum(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

// shareCodeRe 分享码格式：16~24 位大写字母数字，且至少含一个字母（纯数字是 ID，不是码）。
var shareCodeRe = regexp.MustCompile(`^[A-Z0-9]{16,24}$`)

// AddGunsmithCode 给**已收录**的枪追加一条改枪码（群友投稿）。
//
// 设计取舍：
//   - 只允许已收录的枪：避免有人随手贴个码就凭空造出一把新枪的卡；
//   - 码做格式校验（16~24 位大写字母数字 + 至少一个字母），杜绝乱贴；
//   - 内容哈希去重（同一把枪同一个码不重复写）；
//   - 追加后立刻落盘，kb 目录 mtime 变了会自动重读，不用重启。
func (b *Bridge) AddGunsmithCode(weapon, code, label, who string) (string, error) {
	if !b.cfg().KBEnabled {
		return "", fmt.Errorf("知识库没开，加不了")
	}
	dir := strings.TrimSpace(b.cfg().KBDir)
	if dir == "" {
		return "", fmt.Errorf("没配置 kb_dir，加不了")
	}
	code = strings.ToUpper(strings.TrimSpace(code))
	if !shareCodeRe.MatchString(code) || !strings.ContainsAny(code, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") {
		return "", fmt.Errorf("码格式不对（要 16~24 位大写字母数字，且含字母）")
	}
	weapon = strings.TrimSpace(weapon)
	if weapon == "" {
		return "", fmt.Errorf("得说清是哪把枪")
	}

	// 找已收录的卡：keys 第一项就是枪名
	entries := loadKBDir(dir)
	var target string
	for _, e := range entries {
		if len(e.Keys) == 0 || !strings.HasPrefix(e.Text, "改枪码") {
			continue
		}
		if strings.EqualFold(e.Keys[0], weapon) {
			target = filepath.Join(dir, "改枪码-"+e.Keys[0]+".md")
			break
		}
	}
	if target == "" {
		// 也允许模糊匹配（用户可能只说 M700 短管）
		for _, e := range entries {
			if len(e.Keys) == 0 || !strings.HasPrefix(e.Text, "改枪码") {
				continue
			}
			if strings.Contains(strings.ToUpper(e.Keys[0]), strings.ToUpper(weapon)) ||
				strings.Contains(strings.ToUpper(weapon), strings.ToUpper(e.Keys[0])) {
				target = filepath.Join(dir, "改枪码-"+e.Keys[0]+".md")
				weapon = e.Keys[0]
				break
			}
		}
	}
	if target == "" {
		return "", fmt.Errorf("没收录 %s 这把枪，只能给已收录的枪加码", weapon)
	}

	raw, err := os.ReadFile(target)
	if err != nil {
		return "", fmt.Errorf("读卡片失败: %w", err)
	}
	text := string(raw)
	if strings.Contains(text, code) {
		return "这个码已经在库里了，没重复加", nil
	}
	lab := strings.TrimSpace(label)
	if lab == "" {
		lab = weapon + "（群友投稿）"
	} else if !strings.Contains(lab, "投稿") {
		lab += "（群友投稿）"
	}
	if who != "" {
		lab += " · " + who
	}
	if !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	// 插到「视频链接」之前，保持卡片结构整齐
	marker := "\n视频链接"
	line := "- " + lab + "：" + code + "\n"
	if i := strings.Index(text, marker); i >= 0 {
		text = text[:i] + "\n" + line + text[i:]
	} else {
		text += line
	}
	if err := os.WriteFile(target, []byte(text), 0o600); err != nil {
		return "", fmt.Errorf("写卡片失败: %w", err)
	}
	return fmt.Sprintf("已给 %s 加了一条码：%s", weapon, code), nil
}

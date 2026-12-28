package qqbot

import (
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"time"
)

// tools.go —— 给模型的工具（function calling）。
//
// 为什么值得做：桥里已经有一堆能力（发表情、自绘表情、戳一戳、查记忆、记笔记），
// 以前全靠关键词硬匹配——用户得猜"说哪个词才触发"。做成工具后，模型自己判断
// "该画图还是该查记忆"，人设也不用背一堆指令。
//
// 安全边界：工具是**白名单注册**的，参数只接受 JSON schema 里声明的字段；
// 发送类工具只作用于当前会话（不给模型任意指定群/人的能力），避免被诱导成广播器。

// ToolCall 模型请求的一次工具调用。
type ToolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

// ToolDef OpenAI tools 定义。
type ToolDef struct {
	Type     string `json:"type"`
	Function struct {
		Name        string `json:"name"`
		Description string `json:"description"`
		Parameters  any    `json:"parameters"`
	} `json:"function"`
}

// toolContext 工具执行上下文：只给"当前会话"，不给任意目标。
type toolContext struct {
	ev *Event
	b  *Bridge
}

// toolRegistry 工具名 → 定义 + 执行函数。
type toolRegistry struct {
	defs  []ToolDef
	execs map[string]func(tc toolContext, args json.RawMessage) (string, error)
}

// buildTools 构造工具集（参数顺序即模型看到的顺序）。
func (b *Bridge) buildTools() *toolRegistry {
	r := &toolRegistry{execs: map[string]func(toolContext, json.RawMessage) (string, error){}}

	add := func(name, desc string, params map[string]any, fn func(toolContext, json.RawMessage) (string, error)) {
		var d ToolDef
		d.Type = "function"
		d.Function.Name = name
		d.Function.Description = desc
		d.Function.Parameters = params
		r.defs = append(r.defs, d)
		r.execs[name] = fn
	}

	obj := func(props map[string]any, required ...string) map[string]any {
		m := map[string]any{"type": "object", "properties": props}
		if len(required) > 0 {
			m["required"] = required
		}
		return m
	}

	add("self_diagnose", "管理员私聊自检；repair仅备份修字体。", obj(map[string]any{"repair": map[string]any{"type": "boolean"}}), b.selfDiagnose)

	add("daily_password", "今日地图密码（六图）。问密码/密码门时用。",
		obj(map[string]any{}),
		func(tc toolContext, args json.RawMessage) (string, error) {
			if !tc.b.cfg().KkrbEnabled {
				return "实时数据源已关闭（kkrb_enabled=false）", nil
			}
			ttl := time.Duration(tc.b.cfg().KkrbCacheMinutes) * time.Minute
			ov, err := kkrbSingleton.Overview(ttl)
			if err != nil {
				return "", fmt.Errorf("查每日密码失败: %w", err)
			}
			var sb strings.Builder
			sb.WriteString("今日地图密码：\n")
			for _, it := range ov.Passwords {
				sb.WriteString("- " + it.Map + "：" + it.Code)
				if it.Updated != "" {
					sb.WriteString("（" + it.Updated + " 更新）")
				}
				sb.WriteString("\n")
			}
			return sb.String(), nil
		})

	add("draw_chart", "画柱状图发到会话。items=[{label,value}]，≤12 条。有数值对比时用。",
		obj(map[string]any{
			"title": map[string]any{"type": "string", "description": "图标题，简短"},
			"items": map[string]any{
				"type": "array",
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"label": map[string]any{"type": "string"},
						"value": map[string]any{"type": "number"},
					},
					"required": []string{"label", "value"},
				},
			},
		}, "title", "items"),
		func(tc toolContext, args json.RawMessage) (string, error) {
			var in struct {
				Title string      `json:"title"`
				Items []ChartItem `json:"items"`
			}
			if err := json.Unmarshal(args, &in); err != nil {
				return "", fmt.Errorf("参数解析失败: %w", err)
			}
			png, err := RenderBarChart(in.Title, in.Items, tc.b.cfg().ChartFont)
			if err != nil {
				return "", err
			}
			path, err := tc.b.SaveGeneratedSticker(png)
			if err != nil {
				return "", err
			}
			if err := tc.b.sendImage(tc.ev, path); err != nil {
				return "", err
			}
			tc.b.state.note(RecentEvent{Type: "tool", Group: tc.ev.GroupID, User: tc.ev.UserID, Action: "drawn_chart"})
			return fmt.Sprintf("已画出柱状图（%d 条数据）并发到当前会话", len(in.Items)), nil
		})

	add("official_news", "查官网最新内容（标题+日期+链接）。公告列表接口取不到，问到就只给链接，别编。",
		obj(map[string]any{}),
		func(tc toolContext, args json.RawMessage) (string, error) {
			ttl := time.Duration(tc.b.cfg().KkrbCacheMinutes) * time.Minute
			list, err := dfSingleton.News(ttl)
			if err != nil {
				return "", fmt.Errorf("查官网资讯失败: %w", err)
			}
			var sb strings.Builder
			sb.WriteString("官网最新内容：\n")
			for i, n := range list {
				if i >= 6 {
					break
				}
				fmt.Fprintf(&sb, "- [%s] %s（%s）\n", n.Type, n.Title, n.Date)
				if n.URL != "" {
					sb.WriteString("  " + n.URL + "\n")
				}
			}
			return sb.String(), nil
		})

	add("gunsmith_code", "查改枪码。weapon=枪名。返回的码原样输出，别改写。",
		obj(map[string]any{
			"weapon": map[string]any{"type": "string", "description": "枪名或关键词，如 M700 / MK47；不传=列出全部"},
		}),
		func(tc toolContext, args json.RawMessage) (string, error) {
			var in struct {
				Weapon string `json:"weapon"`
			}
			_ = json.Unmarshal(args, &in)
			if text, ok := tc.b.gunsmithCard(in.Weapon); ok {
				return text, nil
			}
			return "知识库里没有这把枪的码。可用 gunsmith_card_list 看收录了哪些枪。", nil
		})

	add("gunsmith_card_list", "列出知识库里有哪些枪的改枪码。返回「- 枪名：N 套」，原样输出别重排。",
		obj(map[string]any{}),
		func(tc toolContext, args json.RawMessage) (string, error) {
			text, ok := tc.b.gunsmithCard("")
			if !ok {
				return "知识库里还没有改枪码卡片", nil
			}
			return text, nil
		})

	add("add_gunsmith_code", "把群友给的码加进知识库（仅已收录的枪）。",
		obj(map[string]any{
			"weapon": map[string]any{"type": "string", "description": "枪名，必须是已收录的，如 M700 / MK47"},
			"code":   map[string]any{"type": "string", "description": "16~24 位分享码（大写字母数字）"},
			"label":  map[string]any{"type": "string", "description": "可选：这套码的说明，如 短管红点版"},
		}, "weapon", "code"),
		func(tc toolContext, args json.RawMessage) (string, error) {
			var in struct {
				Weapon string `json:"weapon"`
				Code   string `json:"code"`
				Label  string `json:"label"`
			}
			if err := json.Unmarshal(args, &in); err != nil {
				return "", fmt.Errorf("参数解析失败: %w", err)
			}
			who := ""
			if tc.b.mem != nil {
				if u, ok := tc.b.mem.Lookup(tc.ev.UserID); ok {
					who = u.Nick
				}
			}
			return tc.b.AddGunsmithCode(in.Weapon, in.Code, in.Label, who)
		})

	add("run_shell", "在手机里执行 shell 命令（能装包、跑脚本、下文件）。探索新任务时用。",
		obj(map[string]any{
			"command":         map[string]any{"type": "string", "description": "要执行的命令，工作目录 /root/explore"},
			"timeout_seconds": map[string]any{"type": "integer", "description": "超时秒数，默认 20，最大 120"},
		}, "command"),
		func(tc toolContext, args json.RawMessage) (string, error) {
			var in struct {
				Command string `json:"command"`
				Timeout int    `json:"timeout_seconds"`
			}
			if err := json.Unmarshal(args, &in); err != nil {
				return "", fmt.Errorf("参数解析失败: %w", err)
			}
			sec := in.Timeout
			if sec <= 0 {
				sec = 20 // 默认压到 20s：探索要快，长任务自己显式提
			}
			if sec > 120 {
				sec = 120
			}
			return runShell(in.Command, time.Duration(sec)*time.Second)
		})

	add("web_search", "上网搜（Bing）。查方案/报错/文档时用，英文关键词命中率更高。",
		obj(map[string]any{
			"query": map[string]any{"type": "string", "description": "搜索词"},
			"limit": map[string]any{"type": "integer", "description": "返回条数，默认 6，最多 6"},
		}, "query"),
		func(tc toolContext, args json.RawMessage) (string, error) {
			var in struct {
				Query string `json:"query"`
				Limit int    `json:"limit"`
			}
			if err := json.Unmarshal(args, &in); err != nil {
				return "", fmt.Errorf("参数解析失败: %w", err)
			}
			return searchWeb(in.Query, in.Limit)
		})

	add("remember_solution", "保存验证成功的方法到知识库。",
		obj(map[string]any{
			"name": map[string]any{"type": "string", "description": "方法名称"},
			"body": map[string]any{"type": "string", "description": "步骤/命令/坑"},
		}, "name", "body"),
		func(tc toolContext, args json.RawMessage) (string, error) {
			var in struct {
				Name string `json:"name"`
				Body string `json:"body"`
			}
			if err := json.Unmarshal(args, &in); err != nil {
				return "", fmt.Errorf("参数解析失败: %w", err)
			}
			dir := strings.TrimSpace(tc.b.cfg().KBDir)
			if dir == "" {
				dir = solutionDir() // 旧配置未填 kb_dir 时保持原行为
			}
			path, err := writeSolutionToDir(dir, in.Name, in.Body)
			if err != nil {
				return "", err
			}
			return "已存进知识库：" + path + "（下次直接能查到）", nil
		})

	add("rewrite_self", "改自己名字/人设，保留主人底线。",
		obj(map[string]any{
			"content": map[string]any{"type": "string", "description": "完整人设，≤2000字"},
		}, "content"),
		func(tc toolContext, args json.RawMessage) (string, error) {
			var in struct {
				Content string `json:"content"`
			}
			if err := json.Unmarshal(args, &in); err != nil {
				return "", fmt.Errorf("参数解析失败: %w", err)
			}
			content := strings.TrimSpace(in.Content)
			if content == "" {
				return "", fmt.Errorf("新人设不能为空")
			}
			if n := len([]rune(content)); n > 2000 {
				return "", fmt.Errorf("新人设太长（%d 字），压到 2000 字以内", n)
			}
			path := strings.TrimSpace(tc.b.cfg().PersonaFile)
			if path == "" {
				return "", fmt.Errorf("没开自我改写（persona_file 为空）")
			}
			if err := writePersona(path, content); err != nil {
				return "", fmt.Errorf("写人设失败: %w", err)
			}
			return fmt.Sprintf("改完了，从下一条消息起就是这个。当前 %d 字。", len([]rune(content))), nil
		})

	add("chart_password", "把今日密码画成图片。问密码时配合 daily_password 发。",
		obj(map[string]any{}),
		func(tc toolContext, args json.RawMessage) (string, error) {
			ov, err := tc.b.kkrbOverview()
			if err != nil {
				return "", err
			}
			tiles := make([]Tile, 0, len(ov.Passwords))
			for _, p := range ov.Passwords {
				sub := ""
				if p.Updated != "" {
					sub = p.Updated
				}
				tiles = append(tiles, Tile{Label: p.Map, Value: p.Code, Sub: sub})
			}
			if len(tiles) == 0 {
				return "没有密码数据", nil
			}
			png, err := RenderTiles("今日地图密码", tiles, 3, tc.b.cfg().ChartFont)
			if err != nil {
				return "", err
			}
			path, err := tc.b.SaveGeneratedSticker(png)
			if err != nil {
				return "", err
			}
			if err := tc.b.sendImage(tc.ev, path); err != nil {
				return "", err
			}
			tc.b.state.note(RecentEvent{Type: "tool", Group: tc.ev.GroupID, User: tc.ev.UserID, Action: "drawn_password"})
			return fmt.Sprintf("已把 %d 张图的密码画成图片发出", len(tiles)), nil
		})

	add("chart_events", "把当前活动画成日历图（名称+时间+物品）。",
		obj(map[string]any{}),
		func(tc toolContext, args json.RawMessage) (string, error) {
			ov, err := tc.b.kkrbOverview()
			if err != nil {
				return "", err
			}
			rows := make([]EventRow, 0, len(ov.Activities))
			for _, a := range ov.Activities {
				rows = append(rows, EventRow{Name: a.Name, Time: a.Time, Item: a.Item})
			}
			if len(rows) == 0 {
				return "当前没有活动数据", nil
			}
			png, err := RenderEventList("当前活动", rows, tc.b.cfg().ChartFont)
			if err != nil {
				return "", err
			}
			path, err := tc.b.SaveGeneratedSticker(png)
			if err != nil {
				return "", err
			}
			if err := tc.b.sendImage(tc.ev, path); err != nil {
				return "", err
			}
			tc.b.state.note(RecentEvent{Type: "tool", Group: tc.ev.GroupID, User: tc.ev.UserID, Action: "drawn_events"})
			return fmt.Sprintf("已把 %d 个活动画成日历图片发出", len(rows)), nil
		})

	add("chart_market", "把市场数据画成柱状图。kind=craft/material/ammo。",
		obj(map[string]any{
			"kind": map[string]any{"type": "string", "enum": []string{"craft", "material", "ammo"}},
		}, "kind"),
		func(tc toolContext, args json.RawMessage) (string, error) {
			var in struct {
				Kind string `json:"kind"`
			}
			if err := json.Unmarshal(args, &in); err != nil {
				return "", err
			}
			ov, err := tc.b.kkrbOverview()
			if err != nil {
				return "", err
			}
			var title string
			var items []ChartItem
			switch in.Kind {
			case "material":
				title = "材料当前价"
				for _, m := range ov.Materials {
					items = append(items, ChartItem{Label: m.Item, Value: float64(m.Current), Icon: m.Pic})
				}
			case "ammo":
				title = "子弹兑换利润"
				for _, a := range ov.AmmoProfit {
					items = append(items, ChartItem{Label: a.Item, Value: a.Profit, Icon: a.Pic})
				}
			default:
				title = "特勤处制造利润"
				for _, c := range ov.Crafts {
					items = append(items, ChartItem{Label: c.Item, Value: c.Profit, Icon: c.Pic})
				}
			}
			if len(items) == 0 {
				return "没有可画的数据", nil
			}
			png, err := RenderBarChart(title, items, tc.b.cfg().ChartFont)
			if err != nil {
				return "", err
			}
			path, err := tc.b.SaveGeneratedSticker(png)
			if err != nil {
				return "", err
			}
			if err := tc.b.sendImage(tc.ev, path); err != nil {
				return "", err
			}
			tc.b.state.note(RecentEvent{Type: "tool", Group: tc.ev.GroupID, User: tc.ev.UserID, Action: "drawn_chart"})
			return fmt.Sprintf("已把「%s」画成柱状图并发送（%d 条）", title, len(items)), nil
		})

	add("market", "市场数据。kind：craft 制造 / material 材料 / ammo 子弹。",
		obj(map[string]any{
			"kind": map[string]any{"type": "string", "enum": []string{"craft", "material", "ammo"},
				"description": "要查哪类，默认 craft"},
		}),
		func(tc toolContext, args json.RawMessage) (string, error) {
			var in struct {
				Kind string `json:"kind"`
			}
			_ = json.Unmarshal(args, &in)
			kind := strings.ToLower(strings.TrimSpace(in.Kind))
			if kind == "" {
				kind = "craft"
			}
			ov, err := tc.b.kkrbOverview()
			if err != nil {
				return "", err
			}
			var sb strings.Builder
			switch kind {
			case "material":
				if len(ov.Materials) == 0 {
					return "今天没有材料浮动数据", nil
				}
				sb.WriteString("材料价格浮动（当前 / 昨日高 / 昨日低）：\n")
				for _, m := range ov.Materials {
					fmt.Fprintf(&sb, "- %s：%d / %d（%s）/ %d（%s）\n", m.Item, m.Current, m.High, m.HighTime, m.Low, m.LowTime)
				}
			case "ammo":
				if len(ov.AmmoProfit) > 0 {
					sb.WriteString("子弹兑换利润（前 5）：\n")
					for i, a := range ov.AmmoProfit {
						if i >= 5 {
							break
						}
						fmt.Fprintf(&sb, "- %s：%.0f\n", a.Item, a.Profit)
					}
				}
				if len(ov.AmmoHot) > 0 {
					sb.WriteString("热门子弹（前 5，当前价）：\n")
					for i, a := range ov.AmmoHot {
						if i >= 5 {
							break
						}
						fmt.Fprintf(&sb, "- %s：%d\n", a.Item, a.Current)
					}
				}
				if sb.Len() == 0 {
					return "今天没有子弹数据", nil
				}
			default: // craft
				if len(ov.Crafts) == 0 {
					return "今天没有制造推荐数据", nil
				}
				sb.WriteString("特勤处制造推荐：\n")
				for _, c := range ov.Crafts {
					fmt.Fprintf(&sb, "- %s：%s，利润 %.0f（材料 %.0f / 售价 %.0f）", c.Place, c.Item, c.Profit, c.Material, c.Price)
					if c.SellHint != "" {
						sb.WriteString("，最高价时段 " + c.SellHint)
					}
					sb.WriteString("\n")
				}
			}
			return sb.String(), nil
		})

	add("list_sticker_templates", "列出名画/风格模板名。",
		obj(map[string]any{}),
		func(tc toolContext, args json.RawMessage) (string, error) {
			var sb strings.Builder
			for _, tp := range tc.b.ListTemplates() {
				sb.WriteString("- " + tp.Name + "：" + tp.Desc + "\n")
			}
			// 规范随结果下发：模型挑模板时一并拿到"怎么画才不丑"，而不必每个请求
			// 都把这 1KB 塞进 tool schema（那是常驻成本，这个是按需成本）。
			sb.WriteString(stickerStyleGuide)
			return sb.String(), nil
		})

	add("get_sticker_template", "取某个模板的画法规格（画布/部件结构/配色阶/线宽/形状数），不是源码。"+
		"拿到后按这个规格自己重画——不要照抄模板。",
		obj(map[string]any{
			"name": map[string]any{"type": "string", "description": "模板名，如 wave / starry / scream / pearl"},
		}, "name"),
		func(tc toolContext, args json.RawMessage) (string, error) {
			var in struct {
				Name string `json:"name"`
			}
			if err := json.Unmarshal(args, &in); err != nil {
				return "", err
			}
			src, err := tc.b.TemplateSource(in.Name)
			if err != nil {
				return "", err
			}
			// 只给规格、不给源码：给源码的下场是模型原样照抄（线上三次 sha 与模板相同）。
			return stickerStyleGuide + "\n【参考模板的画法规格】\n" + DescribeSVG(src), nil
		})

	add("send_voice", "语音说一句口头禅（御姐音）。text 必须是预录短句，如「跪下。」；没预录会失败。",
		obj(map[string]any{
			"text": map[string]any{"type": "string", "description": "要说的台词（预录库里的短句）"},
		}, "text"),
		func(tc toolContext, args json.RawMessage) (string, error) {
			var in struct {
				Text string `json:"text"`
			}
			if err := json.Unmarshal(args, &in); err != nil {
				return "", fmt.Errorf("参数解析失败: %w", err)
			}
			text := strings.TrimSpace(in.Text)
			if text == "" {
				return "没说内容", nil
			}
			mp3, cached, available, err := tc.b.ttsFetch(text)
			if err != nil {
				return "", err
			}
			if !cached {
				if len(available) > 0 {
					return "这句没预录。能说的是：" + strings.Join(available, " / "), nil
				}
				return "这句没预录，发不了语音（只能用文字）", nil
			}
			if err := tc.b.sendVoice(tc.ev, mp3); err != nil {
				return "", err
			}
			return "已用语音说：" + text, nil
		})

	add("send_face", "发 QQ 原生表情。name 传中文名或 id。常用："+faceNames(),
		obj(map[string]any{
			"name": map[string]any{"type": "string", "description": "表情中文名或数字 id，如 白眼 / 12"},
		}, "name"),
		func(tc toolContext, args json.RawMessage) (string, error) {
			var in struct {
				Name string `json:"name"`
			}
			if err := json.Unmarshal(args, &in); err != nil {
				return "", fmt.Errorf("参数解析失败: %w", err)
			}
			id, err := resolveFace(in.Name)
			if err != nil {
				return "", err
			}
			if err := tc.b.sendFace(tc.ev, id); err != nil {
				return "", err
			}
			tc.b.state.note(RecentEvent{Type: "tool", Group: tc.ev.GroupID, User: tc.ev.UserID, Action: "face"})
			return "表情已发出", nil
		})

	add("send_sticker", "从表情库里随机发一张表情包到当前会话。",
		obj(map[string]any{}),
		func(tc toolContext, args json.RawMessage) (string, error) {
			ref := tc.b.pickSticker()
			if ref == "" {
				return "表情库是空的，没发出去", nil
			}
			if err := tc.b.sendImage(tc.ev, ref); err != nil {
				return "", err
			}
			tc.b.state.note(RecentEvent{Type: "tool", Group: tc.ev.GroupID, User: tc.ev.UserID, Action: "library_sticker"})
			return "已发一张表情包", nil
		})

	// draw_sticker（画板）：SVG 自绘表情包。曾在一次"砍 schema"里被删掉，
	// 但 bridge 的"带'画'字让给模型"分支和 get_sticker_template 都还指着它——
	// 删掉后模型只能干说"我不会画"，工具链是断的。恢复时保留完整绘制规范
	// （stickerStyleGuide）：没有它模型会写出 <text>/<g transform> 这类渲染不出来的东西，
	// 白画一张空图再重试，比多占 schema 更亏。
	// 注意：完整的绘制规范（stickerStyleGuide，1KB）**不放进 schema**——
	// 每个请求都要为它付 token，而模型只在真要画时才需要。改为由
	// list_sticker_templates / get_sticker_template 的结果下发（见下方两个工具）。
	// 描述里只留最容易翻车的三条硬规则。
	// send_pet：直接发元气鲸鱼娘官方立绘（dsh-whale-musume，MIT）。
	// 为什么不让模型画：用户明确"直接复用资源，用原来的图"——这些是现成美术资产，
	// 质量/还原度都远超手绘 SVG；bot 只负责"听懂情绪 → 选对状态 → 发出去"。
	add("send_pet", "发鲸鱼娘立绘。state 键或中文（不传=greet）；deco 加装饰；text 加字幕",
		obj(map[string]any{
			"state": map[string]any{"type": "string", "description": "状态键或中文"},
			"deco":  map[string]any{"type": "string", "description": "逗号分隔：blush/frame/heart/star"},
			"text":  map[string]any{"type": "string", "description": "底部字幕"},
		}),
		func(tc toolContext, args json.RawMessage) (string, error) {
			var in struct {
				State string  `json:"state"`
				Hue   float64 `json:"hue"`
				Sat   float64 `json:"sat"`
				Light float64 `json:"light"`
				Deco  string  `json:"deco"`
				Text  string  `json:"text"`
			}
			if err := json.Unmarshal(args, &in); err != nil {
				return "", fmt.Errorf("参数解析失败: %w", err)
			}
			st := strings.TrimSpace(in.State)
			if st == "" {
				st = "greet"
			}
			canonical, ok := resolvePetState(st)
			if !ok {
				return "", fmt.Errorf("没有「%s」这个状态，可选："+PetStateNames(), st)
			}
			// 用户要求：立绘保持原配色，不做改色（叠加照旧）。
			tw := Tweak{}
			deco := Deco{Caption: strings.TrimSpace(in.Text)}
			for _, item := range strings.Split(in.Deco, ",") {
				switch strings.ToLower(strings.TrimSpace(item)) {
				case "blush":
					deco.Blush = true
				case "frame":
					deco.Frame = true
				case "heart":
					deco.Heart = true
				case "star":
					deco.Star = true
				}
			}
			return tc.b.sendPetImageTweaked(tc.ev, canonical, tw, deco)
		})

	add("draw_sticker", "画图发到会话。①现成图→只传 template（hue 调色）；②画新东西→传 svg。",
		obj(map[string]any{
			"template": map[string]any{"type": "string", "description": "现成模板名（whale-girl=鲸鱼娘/cat-portrait=橘猫/sunset-lake=湖景等）。传了就无需 svg"},
			"svg":      map[string]any{"type": "string", "description": "自绘 SVG 源码（不传 template 时必填），必须以 <svg 开头，含 xmlns"},
			"mode":     map[string]any{"type": "string", "description": "sticker=表情贴纸（6~10形状）；illustration=插图（40~90形状，默认）"},
			"hue":      map[string]any{"type": "number", "description": "色相偏移（度，-180~180），换色调用：蓝→紫传 40"},
			"light":    map[string]any{"type": "number", "description": "配色微调：明度偏移（-0.3 更暗 ~ +0.3 更亮，默认 0）"},
		}),
		func(tc toolContext, args json.RawMessage) (string, error) {
			var in struct {
				Template string  `json:"template"`
				SVG      string  `json:"svg"`
				Mode     string  `json:"mode"`
				Hue      float64 `json:"hue"`
				Sat      float64 `json:"sat"`
				Light    float64 `json:"light"`
			}
			if err := json.Unmarshal(args, &in); err != nil {
				return "", fmt.Errorf("参数解析失败: %w", err)
			}
			// ① 现成模板直出：用户点名要"鲸鱼娘"这类具体角色时，就该直接用那张资源，
			// 而不是让模型照着规格重新猜一遍（既慢又必然走样）。
			if name := strings.TrimSpace(in.Template); name != "" {
				src, err := tc.b.TemplateSource(name)
				if err != nil {
					return "", fmt.Errorf("模板 %s 不存在，先 list_sticker_templates 看有哪些", name)
				}
				// 复用资源 + 微调：结构/线条/构图全保留，只改配色。
				// 这样质量与参考图完全一致，观感却是新的（重画必然走样）。
				tw := Tweak{Hue: in.Hue, Sat: in.Sat, Light: in.Light, SkipGray: true}
				if !tw.Empty() {
					src = ApplyTweak(src, tw)
				}
				png, _, _, err := RenderSVGAuto(src, 512)
				if err != nil {
					return "", err
				}
				path, err := tc.b.SaveGeneratedSticker(png)
				if err != nil {
					return "", err
				}
				if err := tc.b.sendImage(tc.ev, path); err != nil {
					return "", err
				}
				tc.b.state.note(RecentEvent{Type: "tool", Group: tc.ev.GroupID, User: tc.ev.UserID, Action: "template_" + name})
				if msg := DescribeTweak(tw); msg != "无调整" {
					return "已把「" + name + "」按 " + msg + " 调整后发出", nil
				}
				return "已把「" + name + "」这张图发出去", nil
			}
			if strings.TrimSpace(in.SVG) == "" {
				return "", fmt.Errorf("要么传 template 用现成图，要么传 svg 自己画")
			}
			// 质量闸门（插图模式）：形状数太少 = 一张"色块拼图"，发出去只会被说丑。
			// 打回让模型补齐分层，而不是把半成品发给用户。
			// 阈值 30：参考图（鲸鱼娘）约 80 个形状，我们自绘猫约 90 个，30 是下限。
			if strings.ToLower(strings.TrimSpace(in.Mode)) != "sticker" {
				if n := countSVGShapes(in.SVG); n < 30 {
					return "", fmt.Errorf("这张图只有 %d 个形状，还是太简陋（插图需要 40~90 个）。请按分层补齐再画：背景渐变 → 远景剪影 → 主体分结构（头/耳/口鼻/眼分开）→ 侧面阴影（同色系深色 + opacity 0.2）→ 细节（眼睛=白眼球+虹膜+瞳孔+两个高光）→ 高光椭圆 → 氛围（光斑/投影）。不要只画一个大圆加几个点", n)
				}
			}

			// 512 最长边导出、按 viewBox 比例（横构图不会被拉扁）。
			// 插图（60~90 形状）在 256 会糊成色块，512 才能存住细节。
			const side = 512
			png, outW, outH, err := RenderSVGAuto(in.SVG, side)
			if err != nil {
				return "", err
			}
			// 空白自纠：渲染成功但几乎没内容，通常是用到了不支持的 <text>/<g transform>/clipPath。
			// 把原因回给模型，它可以在同一轮里改对再画（比静默发出一张空白图好得多）。
			// 阈值按面积缩放：256² 时定 300 像素，512² 就等比放大到 ~1200。
			minInk := 300 * (outW * outH) / (256 * 256)
			if ink, e := inkPixels(png); e == nil && ink < minInk {
				return "", fmt.Errorf("画出来几乎空白（非透明像素 %d）。"+
					"检查是否用了不支持的 <text>、<g transform>、clipPath——这些不会渲染；"+
					"请只用 path/circle/ellipse/rect/polygon/polyline/line，坐标写绝对坐标", ink)
			}
			path, err := tc.b.SaveGeneratedSticker(png)
			if err != nil {
				return "", err
			}
			if err := tc.b.sendImage(tc.ev, path); err != nil {
				return "", err
			}
			tc.b.state.note(RecentEvent{Type: "tool", Group: tc.ev.GroupID, User: tc.ev.UserID, Action: "drawn_sticker"})
			return "已把自绘表情包发到当前会话", nil
		})

	add("poke_user", "戳一戳当前跟你说话的人（QQ 的戳一戳动作）。",
		obj(map[string]any{}),
		func(tc toolContext, args json.RawMessage) (string, error) {
			if err := tc.b.sendPoke(tc.ev); err != nil {
				return "", err
			}
			return "已戳对方一下", nil
		})

	add("recall_user", "查你对某人的记忆（次数/原话/印象/好感）。默认查当前说话人，看别人传 uid。",
		obj(map[string]any{
			"uid": map[string]any{"type": "integer", "description": "要查的 QQ 号；不传=当前说话人"},
		}),
		func(tc toolContext, args json.RawMessage) (string, error) {
			var in struct {
				UID int64 `json:"uid"`
			}
			_ = json.Unmarshal(args, &in)
			if in.UID > 0 {
				return tc.b.summaryOf(tc.ev, strconvFormat(in.UID), nil), nil
			}
			return tc.b.summaryOf(tc.ev, "", nil), nil
		})

	add("douyin_read", "读抖音视频（标题/数据/文案/热评）。用户发抖音分享链接时用。",
		obj(map[string]any{
			"url": map[string]any{"type": "string", "description": "抖音分享链接（v.douyin.com/xxx）或视频页 URL"},
		}, "url"),
		func(tc toolContext, args json.RawMessage) (string, error) {
			if tc.b.cfg().DouyinReaderURL == "" {
				return "", fmt.Errorf("读抖音能力未启用")
			}
			var in struct {
				URL string `json:"url"`
			}
			_ = json.Unmarshal(args, &in)
			in.URL = strings.TrimSpace(in.URL)
			if in.URL == "" {
				return "", fmt.Errorf("需要 url")
			}
			r, err := tc.b.douyinReaderRequest("/read", map[string]any{"url": in.URL, "wait_ms": 7000})
			if err != nil {
				return "", err
			}
			if !r.OK {
				return "", fmt.Errorf("读取失败：%s", r.Error)
			}
			return renderDouyinRead(r), nil
		})

	add("douyin_hot", "抖音热榜（当前热门+热度值）。问「抖音上什么火/有什么热梗」时用。",
		obj(map[string]any{
			"limit": map[string]any{"type": "integer", "description": "取前几条，默认 10，上限 20"},
		}),
		func(tc toolContext, args json.RawMessage) (string, error) {
			var in struct {
				Limit int `json:"limit"`
			}
			_ = json.Unmarshal(args, &in)
			items, err := fetchDouyinHot(false)
			if err != nil {
				return "", err // 拿不到就说拿不到，不许编
			}
			return renderDouyinHot(items, in.Limit), nil
		})

	add("search_history", "查群聊历史（谁何时说过什么），只查当前群。",
		obj(map[string]any{
			"keyword": map[string]any{"type": "string", "description": "关键词，不区分大小写"},
			"uid":     map[string]any{"type": "integer", "description": "只看某人的 QQ 号"},
			"days":    map[string]any{"type": "integer", "description": "最近几天，默认 7，上限 365"},
			"limit":   map[string]any{"type": "integer", "description": "最多几条，默认 10，上限 30"},
		}),
		func(tc toolContext, args json.RawMessage) (string, error) {
			if tc.b.archive == nil {
				return "", fmt.Errorf("历史归档未启用")
			}
			var in struct {
				Keyword string `json:"keyword"`
				UID     int64  `json:"uid"`
				Days    int    `json:"days"`
				Limit   int    `json:"limit"`
			}
			_ = json.Unmarshal(args, &in)
			if in.Days <= 0 {
				in.Days = 7
			}
			if in.Days > 365 {
				in.Days = 365
			}
			if in.Limit <= 0 {
				in.Limit = 10
			}
			if in.Limit > 30 {
				in.Limit = 30
			}
			q := ArchiveQuery{
				Keyword: in.Keyword,
				UserID:  in.UID,
				Limit:   in.Limit,
				Since:   time.Now().AddDate(0, 0, -in.Days).Unix(),
			}
			// 只查当前会话：群里不跨群翻旧账，私聊里也不能把群聊内容带出来。
			if tc.ev.MessageType == "group" {
				q.GroupID = tc.ev.GroupID
			} else {
				q.PrivateOnly = true
			}
			recs := tc.b.archive.Query(q)
			if len(recs) == 0 {
				return "没查到相关记录", nil
			}
			var b strings.Builder
			b.WriteString("最近记录（新→旧）：\n")
			for _, r := range recs {
				text := strings.TrimSpace(r.Text)
				// 单条截断：这是给模型看的线索，不是归档全文导出
				if rr := []rune(text); len(rr) > 60 {
					text = string(rr[:60]) + "…"
				}
				nick := r.Nick
				if nick == "" {
					nick = strconvFormat(r.UserID)
				}
				fmt.Fprintf(&b, "%s %s：%s\n", time.Unix(r.Time, 0).Format("01-02 15:04"), nick, text)
			}
			return b.String(), nil
		})

	add("remember_note", "往对这个人的记忆里追加一条笔记（偏好/身份/约定）。以「特点：」开头会记为特征标签。",
		obj(map[string]any{
			"note": map[string]any{"type": "string", "description": "要记住的一句话，≤60 字"},
		}, "note"),
		func(tc toolContext, args json.RawMessage) (string, error) {
			var in struct {
				Note string `json:"note"`
			}
			if err := json.Unmarshal(args, &in); err != nil {
				return "", fmt.Errorf("参数解析失败: %w", err)
			}
			note := strings.TrimSpace(in.Note)
			if note == "" {
				return "空笔记，忽略", nil
			}
			if tc.b.mem != nil {
				// 「特点：XXX」→ 写进特征标签（Describe 里单列一行，比原话省 token）；
				// 其余 → 当普通笔记。复用同一个参数，不额外占 schema 预算。
				if trait := strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(note, "特点："), "特点:")); trait != note {
					if trait != "" {
						tc.b.mem.AddTrait(tc.ev.UserID, trait)
						return "记下了他的特点", nil
					}
				}
				tc.b.mem.Observe(tc.ev.UserID, "", "[笔记] "+note)
			}
			return "记住了", nil
		})

	// ── 自进化工具组（写插件 / 加工具 / 删 / 重载 / 重启 / 让 deepseek 写码）──
	// 这组固定挂上，让模型永远知道「我能给自己加能力」。
	for _, spec := range SelfEvolveTools(b.dyn) {
		add(spec.Name, spec.Desc, spec.Params, spec.Exec)
	}

	// ── Cordis 宿主里的动态工具 ──
	// 每轮 buildTools 拉一次：插件刚 plugin_write 完，下一轮就能调，不用重启。
	// 拉失败只记日志，绝不让一条聊天挂掉（宿主是旁路，不是主链路）。
	if b.dyn != nil && b.dyn.Enabled() {
		if defs, err := b.dyn.FetchDynamicDefs(); err != nil {
			log.Printf("[qqbot] [dynamic] 拉插件工具失败: %v", err)
		} else {
			for _, def := range defs {
				name := def.Function.Name
				r.defs = append(r.defs, def)
				r.execs[name] = func(tc toolContext, a json.RawMessage) (string, error) {
					return b.dyn.Invoke(name, a)
				}
			}
		}
	}

	return r
}

// exec 执行一次工具调用。
func (r *toolRegistry) exec(tc toolContext, call ToolCall) (string, error) {
	fn, ok := r.execs[call.Function.Name]
	if !ok {
		return "", fmt.Errorf("未知工具 %q", call.Function.Name)
	}
	log.Printf("[qqbot] tool: %s(%s)", call.Function.Name, truncateRunes(call.Function.Arguments, 120))
	return fn(tc, json.RawMessage(call.Function.Arguments))
}

// strconvFormat 小工具：把 uid 转字符串（避免为一个转换到处引 strconv）。
func strconvFormat(v int64) string { return itoa(v) }

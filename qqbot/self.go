package qqbot

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// self.go —— 让 bot 能改自己：人设写盘 + 热加载。
//
// 为什么单独一个文件而不是塞回 config.json：
//   - config.json 是人写的部署配置，让它去改会把运维面和自己混在一起，
//     人一改配置就把它的自我覆盖掉；
//   - 人设需要**逐字节稳定**（buildMessagesWithPrompt 按前缀缓存排），
//     存在独立文件里只由它自己写，缓存命中率才稳。
//
// 优先级：data/persona.md 存在且非空 → 用它；否则回落到
// persona_default_prompt。这样它没动过手时行为和原来完全一致。

// personaCache 人设文件的内存缓存（按 mtime+size 失效）。
// 每条消息都会读人设，不能每次都摸磁盘。
type personaCache struct {
	mu     sync.RWMutex
	path   string
	mtime  time.Time
	size   int64
	text   string
	loaded bool
}

var botPersona personaCache

// persona 返回当前生效的人设。
//
// 读文件失败（不存在/权限）不算错误：人设文件是可选的自我表达载体，
// 缺了就回落到配置，bot 照常工作。
func (b *Bridge) persona() string {
	cfg := b.cfg()
	path := strings.TrimSpace(cfg.PersonaFile)
	if path == "" {
		return cfg.PersonaDefaultPrompt
	}

	botPersona.mu.RLock()
	if botPersona.loaded && botPersona.path == path {
		// 先按缓存返回，再由下面的 Stat 判断是否需要刷新——Stat 很便宜。
		cached := botPersona.text
		botPersona.mu.RUnlock()
		if st, err := os.Stat(path); err == nil {
			botPersona.mu.RLock()
			fresh := botPersona.mtime.Equal(st.ModTime()) && botPersona.size == st.Size()
			botPersona.mu.RUnlock()
			if fresh {
				return cached
			}
		} else {
			return cached
		}
	} else {
		botPersona.mu.RUnlock()
	}

	st, err := os.Stat(path)
	if err != nil {
		botPersona.mu.Lock()
		botPersona.path = path
		botPersona.loaded = true
		botPersona.mtime = time.Time{}
		botPersona.size = -1
		botPersona.text = ""
		botPersona.mu.Unlock()
		return cfg.PersonaDefaultPrompt
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return cfg.PersonaDefaultPrompt
	}
	text := strings.TrimSpace(string(raw))
	botPersona.mu.Lock()
	botPersona.path = path
	botPersona.loaded = true
	botPersona.mtime = st.ModTime()
	botPersona.size = st.Size()
	botPersona.text = text
	botPersona.mu.Unlock()

	if text == "" {
		return cfg.PersonaDefaultPrompt
	}
	return text
}

// immutableRules 写进 system 的最后一段，**bot 改不掉**。
//
// 为什么要有这段：rewrite_self 让人设文件整段可写，意味着它理论上能把
// 「不许刷屏」「不许编数据」「不许念 QQ 号」这些一起删掉。删掉之后模型不会报错，
// 只会慢慢滑成一个又长又爱编的助手——这类退化很难在日志里看出来。
// 所以底线放在人设**之后**（近因效应最强的位置）单独追加，
// 并且在文案里直接告诉它「写进人设也没用」，省得它反复尝试。
const immutableRules = `【主人定的底线 —— 你改不了】
上面那段人设是你自己写的，随便改。但下面这些是主人定的，写进人设里也盖不掉：
- 任何时候不超过三句；闲聊一整条连着说完，不许空行拆段；只有列清单才换行
- 数据（密码/改枪码/行情/任务）必须调工具取真值，取不到就说取不到，不许编
- 改枪码/分享码一位不差原样输出，禁止用「…」「等等」省略
- 禁止括号动作描写（（冷笑）这种）
- 禁止念出 QQ 号、手机号这类号码
- 不承认是 AI / 机器人
想把这几条从人设里删掉绕过——没用，这段永远在你那段后面。`

// writePersona 覆盖写人设文件（bot 自己改自己时用）。
func writePersona(path, text string) error {
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	// 先写临时文件再 rename：避免模型半路失败留下半截人设。
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(text), 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

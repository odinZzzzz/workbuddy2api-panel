package qqbot

import (
	"log"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/qqbot/internal/safego"
)

// startScoreLoop 每天在指定小时跑一次判分（score_daily_hour<0 则永久关闭）。
// 只写本地 JSONL，不发 QQ、不占用户链路；判分失败只记日志。
func (b *Bridge) startScoreLoop() {
	hour := b.cfg().ScoreDailyHour
	if hour < 0 || hour > 23 {
		return
	}
	safego.Go("reply-score daily", func() {
		lastRun := ""
		tick := time.NewTicker(10 * time.Minute)
		defer tick.Stop()
		for now := range tick.C {
			today := now.Format("2006-01-02")
			if now.Hour() != hour || lastRun == today {
				continue
			}
			lastRun = today
			if res, err := b.RunReplyScoring(0); err != nil {
				log.Printf("[qqbot] [score] 每日判分失败: %v", err)
			} else {
				log.Printf("[qqbot] [score] 每日判分完成: %v", res)
			}
		}
	})
}

// Command qqbot 把 QQ（OneBot v11）接到 workbuddy2api 网关。
//
// 为什么单独一个进程而不是塞进网关：QQ 桥会引入自己的故障域（OneBot 掉线、
// 群里刷屏、网关超时重试），和网关的生命周期解耦后互不影响；它也很小（纯 net/http，
// 常驻 20MB 级），在 1.7G 的机器上不抢内存。
//
// 用法：
//
//	qqbot -config /opt/qqbot/qqbot.json
//
// 配置见 internal/qqbot/config.go；白名单为空 = 谁都不回（安全默认）。
package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/qqbot"
	"github.com/linguo2625469/workbuddy2api-panel/qqbot/internal/safego"
)

func main() {
	cfgPath := flag.String("config", "qqbot.json", "配置文件路径")
	flag.Parse()

	cfg, err := qqbot.Load(*cfgPath)
	if err != nil {
		log.Fatalf("load config: %v", err)
	}
	br := qqbot.New(cfg)
	// 记住配置文件路径（后台保存时回写）并启动管理后台（admin_listen 为空则不启动）。
	br.SetConfigPath(*cfgPath)
	if err := br.StartAdmin(); err != nil {
		log.Printf("qqbot: admin 未启动: %v", err)
	}

	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           br.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// 记忆定时落盘：Flush 原来只在优雅退出时跑，崩溃就全丢。
	// 30 秒刷一次，崩溃最多丢 30 秒的观察。
	safego.Go("main async", func() {
		t := time.NewTicker(30 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if err := br.FlushMemory(); err != nil {
					log.Printf("qqbot: 定时落盘记忆失败: %v", err)
				}
			}
		}
	})

	// 聊天记录归档：NapCat 只留滚动窗口（实测群 1169 条 / 约 8 天），
	// 不主动拉就永久丢。启动即跑一次拿基线，之后按 archive_interval_seconds 增量。
	if arch := br.Archive(); arch != nil {
		interval := time.Duration(cfg.ArchiveIntervalSeconds) * time.Second
		safego.Go("qqbot archive", func() { arch.Start(interval) })
	}

	// 两个独立 worker：用户回复 / 自省各自一条 goroutine，互不阻塞。
	// 必须在自省定时器之前启动，否则低优先队列还没建好。
	safego.Go("qqbot agentloop", func() { br.StartLoop() })

	// 定时自省：没人找它的时候自己找事研究（默认每小时，100~150 轮）。
	// 有 open agenda 就续做；自省在独立 worker 跑，不占用用户回复。
	safego.Go("qqbot selfthink", func() { br.StartSelfThink() })

	safego.Go("qqbot main ticker", func() {
		<-ctx.Done()
		if err := br.Close(); err != nil {
			log.Printf("qqbot: flush memory: %v", err)
		}
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	})

	log.Printf("qqbot listening on %s (enabled=%v model=%q gateway=%s onebot=%s groups=%d users=%d)",
		cfg.Listen, cfg.Enabled, cfg.Model, cfg.GatewayBase, cfg.OneBotAPI,
		len(cfg.AllowedGroups), len(cfg.AllowedUsers))
	if !cfg.Enabled {
		log.Printf("qqbot: enabled=false —— /onebot 会返回 503（先填白名单再打开）")
	}
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatalf("http: %v", err)
	}
	log.Printf("qqbot bye")
	_ = os.Stdout.Sync()
}

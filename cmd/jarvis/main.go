// Command jarvis 启动数字人 Agent 服务。
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jarvis-agent/jarvis/internal/agent"
	"github.com/jarvis-agent/jarvis/internal/config"
	"github.com/jarvis-agent/jarvis/internal/llm"
	"github.com/jarvis-agent/jarvis/internal/memory"
	"github.com/jarvis-agent/jarvis/internal/mind"
	"github.com/jarvis-agent/jarvis/internal/server"
	"github.com/jarvis-agent/jarvis/internal/store"
	"github.com/jarvis-agent/jarvis/internal/web"
)

func main() {
	var (
		cfgPath = flag.String("config", "config.yaml", "配置文件路径")
		addr    = flag.String("addr", "", "监听地址，覆盖配置")
		dev     = flag.String("static", "", "静态资源目录（开发模式）")
	)
	flag.Parse()

	log.SetFlags(log.Ltime)
	log.SetPrefix("[jarvis] ")

	cfg := loadConfig(*cfgPath)
	if *addr != "" {
		cfg.Server.Addr = *addr
	}
	if *dev != "" {
		cfg.Server.StaticDir = *dev
	}

	fmt.Printf(`
   ╭──────────────────────────────────────╮
   │   %s · 有记忆的数字生命              │
   ╰──────────────────────────────────────╯
`, cfg.Mind.Name)
	fmt.Printf("  模型    : %s (%s)\n", cfg.Chat.Model, cfg.Chat.Protocol)
	fmt.Printf("  地址    : %s\n", cfg.Chat.BaseURL)
	fmt.Printf("  数据    : %s\n", cfg.DataDir)
	fmt.Printf("  监听    : http://%s\n", cfg.Server.Addr)
	if cfg.Chat.APIKey == "" {
		fmt.Printf("  ⚠  还没有配置 API Key，可在界面「设置」里填写\n")
	}
	fmt.Println()

	db, err := store.Open(cfg.DataDir)
	if err != nil {
		log.Fatalf("打开数据库失败: %v", err)
	}
	defer db.Close()

	embedder := llm.NewEmbeddingClient(cfg.Embedding)
	if embedder == nil {
		log.Printf("未配置 embedding 接口，使用本地哈希向量（可用，但语义召回较弱）")
	} else {
		log.Printf("向量模型: %s", embedder.Name())
	}

	memEngine, err := memory.NewEngine(db, embedder, memory.Config{
		MaxCore:            cfg.Memory.MaxCoreMemories,
		HalfLifeHours:      cfg.Memory.HalfLifeHours,
		ArchiveBelow:       cfg.Memory.ArchiveThreshold,
		DisableGraphSpread: !cfg.Memory.GraphSpread,
	})
	if err != nil {
		log.Fatalf("初始化记忆系统失败: %v", err)
	}
	log.Printf("记忆库已加载: %d 条索引", memEngine.StatsCount())
	// 历史链接的一次性补建（幂等，靠 kv 标记）。
	//
	// linkRelated 只在新记忆写入时跑，所以建链阈值调整之后老记忆不会自动重连。
	// 真实库里曾经 82 条记忆只有 3 条链接（阈值按真实 embedding 校准，
	// 而当时跑的是哈希向量），关系图看着丰富、记忆之间却几乎不连。
	if n, err := memEngine.RebuildLinks(context.Background()); err != nil {
		log.Printf("补建记忆链接失败（不影响启动）：%v", err)
	} else if n > 0 {
		log.Printf("已补建 %d 条记忆链接", n)
	}

	// 另一个历史遗留：AddEdge 早期不维护端点实体，于是有边的端点根本没进
	// entities 表，GraphData 只能静默跳过它们（库里有 99 条边、界面只显示 96 条）。
	// 新写入已在 AddEdge 里保证，这里补历史的。
	if n, err := memEngine.RepairEdgeEntities(context.Background()); err != nil {
		log.Printf("修复关系图端点失败（不影响启动）：%v", err)
	} else if n > 0 {
		log.Printf("已补齐 %d 个关系图端点实体", n)
	}

	mindRepo := mind.NewRepo(db)
	if st, err := mindRepo.Load(context.Background()); err == nil {
		log.Printf("内在状态: %s / %s", st.TrustTier(), st.MoodLabel())
	}

	hub := server.NewHub()
	ag := agent.New(cfg, db, memEngine, mindRepo)
	ag.SetEmitter(hub.Emit)

	scheduler := agent.NewScheduler(cfg, ag, db, memEngine, mindRepo)
	scheduler.Start()
	defer scheduler.Stop()

	srv := server.New(cfg, db, memEngine, mindRepo, ag, scheduler, hub, web.Assets())
	httpServer := &http.Server{
		Addr:              cfg.Server.Addr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	go func() {
		if err := httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("服务启动失败: %v", err)
		}
	}()

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit
	log.Println("正在关闭…")
}

// loadConfig 依次尝试：显式路径 → config.yaml → config.local.yaml → 默认值。
func loadConfig(path string) *config.Config {
	candidates := []string{path}
	if path == "config.yaml" {
		candidates = append(candidates, "config.local.yaml")
	}
	for _, p := range candidates {
		if _, err := os.Stat(p); err != nil {
			continue
		}
		cfg, err := config.Load(p)
		if err != nil {
			log.Fatalf("读取 %s 失败: %v", p, err)
		}
		log.Printf("已加载配置: %s", p)
		return cfg
	}
	cfg, err := config.Load("")
	if err != nil {
		log.Fatalf("初始化默认配置失败: %v", err)
	}
	return cfg
}

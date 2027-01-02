// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/cocomhub/download-manager/api"
	"github.com/cocomhub/download-manager/config"
	"github.com/cocomhub/download-manager/manager"
	"github.com/cocomhub/download-manager/pkg/logutil"
	"github.com/cocomhub/download-manager/storage"
	_ "github.com/cocomhub/download-manager/task/urllist"
	_ "github.com/cocomhub/download-manager/task/urllist/ui"
	"github.com/cocomhub/sproxy/pkg/leader"
	"github.com/cocomhub/sproxy/pkg/tempclean"
)

var (
	Version = "dev"
	BuildAt = "unknown"
)

type parseResult struct {
	ConfigPath   string
	ShowVersion  bool
	RunMode      config.RunMode
	RunModeSet   bool
	UsageMessage string
}

func parseFlags(args []string) (parseResult, error) {
	var res parseResult
	var buf bytes.Buffer
	fs := flag.NewFlagSet("download-manager", flag.ContinueOnError)
	fs.SetOutput(&buf)

	var (
		cfgPath string
		showVer bool
		runMode string
		uiOnly  bool
	)

	fs.StringVar(&cfgPath, "config", "config.yaml", "配置文件路径（默认 config.yaml）")
	fs.BoolVar(&showVer, "version", false, "打印版本与构建信息后退出")
	fs.StringVar(&runMode, "run-mode", "", "运行模式：full 或 ui")
	fs.BoolVar(&uiOnly, "ui-only", false, "仅启动 Web UI（等价于 --run-mode=ui）")

	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "用法：download-manager [选项]")
		fmt.Fprintln(fs.Output(), "选项：")
		fs.PrintDefaults()
		fmt.Fprintln(fs.Output(), "")
		fmt.Fprintln(fs.Output(), "优先级：命令行 > 环境变量 > 配置文件")
		fmt.Fprintln(fs.Output(), "环境变量：")
		fmt.Fprintln(fs.Output(), "  DM_RUN_MODE   设置运行模式 full|ui")
		fmt.Fprintln(fs.Output(), "  DM_UI_ONLY    若为 1/true/yes 则等价 ui 模式")
		fmt.Fprintln(fs.Output(), "  DM_HTTP_PORT  设置 HTTP 端口")
	}

	if err := fs.Parse(args); err != nil {
		res.UsageMessage = buf.String()
		return res, err
	}
	res.UsageMessage = buf.String()
	res.ConfigPath = cfgPath
	res.ShowVersion = showVer

	// Determine effective run-mode with precedence:
	// CLI --run-mode > CLI --ui-only > ENV DM_RUN_MODE > ENV DM_UI_ONLY
	if runMode != "" {
		// CLI --run-mode provided
		res.RunModeSet = true
		switch strings.ToLower(runMode) {
		case "ui":
			res.RunMode = config.RunModeUI
		default:
			res.RunMode = config.RunModeFull
		}
	} else if uiOnly {
		// CLI --ui-only provided
		res.RunModeSet = true
		res.RunMode = config.RunModeUI
	} else if envMode := os.Getenv("DM_RUN_MODE"); envMode != "" {
		// ENV DM_RUN_MODE
		res.RunModeSet = true
		switch strings.ToLower(envMode) {
		case "ui":
			res.RunMode = config.RunModeUI
		default:
			res.RunMode = config.RunModeFull
		}
	} else if v, ok := os.LookupEnv("DM_UI_ONLY"); ok && parseBoolEnv(v) {
		// ENV DM_UI_ONLY
		res.RunModeSet = true
		res.RunMode = config.RunModeUI
	}

	return res, nil
}

func parseBoolEnv(v string) bool {
	return v == "1" || v == "true" || v == "TRUE" || v == "True" || v == "yes" || v == "Y" || v == "y"
}

// loadConfig loads the YAML configuration and applies the runtime mode from CLI/env.
func loadConfig(res parseResult) *config.Config {
	cfg, err := config.Init(res.ConfigPath)
	if err != nil {
		fmt.Printf("Error loading config: %v\n", err)
		os.Exit(1)
	}
	if res.RunModeSet {
		cfg.Runtime.Mode = res.RunMode
	}
	return cfg
}

// acquireLock resolves the lock file path and acquires a single-instance file lock.
// 已占用返回包装 leader.ErrFileLockBusy 的错误，其它错误为锁文件/权限问题。
func acquireLock(cfg *config.Config) (*leader.FileLock, error) {
	lockFile := cfg.Server.LockFile
	if cfg.Runtime.Mode == config.RunModeUI {
		lockFile = cfg.Server.UIOnlyLockFile
	}
	if lockFile == "" {
		lockFile = "download-manager.lock" // Default
	}
	return leader.AcquireFileLockNonBlocking(lockFile)
}

// resolveHTTPPort returns the HTTP port based on the runtime mode, defaulting to 8080.
func resolveHTTPPort(cfg *config.Config) int {
	port := cfg.Server.HTTPPort
	if cfg.Runtime.Mode == config.RunModeUI {
		port = cfg.Server.UIOnlyPort
	}
	if port == 0 {
		port = 8080 // Default port
	}
	return port
}

func main() {
	res, err := parseFlags(os.Args[1:])
	if err == flag.ErrHelp {
		fmt.Print(res.UsageMessage)
		return
	} else if err != nil {
		fmt.Fprint(os.Stderr, res.UsageMessage)
		os.Exit(2)
	}

	if res.ShowVersion {
		fmt.Printf("Version: %s, Build At: %s\n", Version, BuildAt)
		os.Exit(0)
	}

	cfg := loadConfig(res)

	// Initialize Logger
	logutil.InitLogger(cfg.Log)

	slog.Info("runtime mode", "mode", cfg.Runtime.Mode, "download", cfg.Runtime.Download.Enabled, "scheduler", cfg.Runtime.Scheduler.Enabled)

	// 周期清理 sproxy 客户端/baidupcs 等遗留临时目录（启动立即扫一次 + 默认每小时；
	// 只清理命中已知前缀且超龄的项，失败 best-effort 不影响主流程）。
	tempCleanCtx, tempCleanCancel := context.WithCancel(context.Background())
	defer tempCleanCancel()
	stopTempClean := tempclean.Start(tempCleanCtx, slog.Default(), tempclean.DefaultInterval, tempclean.DefaultMaxAge)
	defer stopTempClean()

	// Ensure single instance with file lock
	fl, lockErr := acquireLock(cfg)
	if lockErr != nil {
		if errors.Is(lockErr, leader.ErrFileLockBusy) {
			slog.Error("Another instance is running", "lock", cfg.Server.LockFile, logutil.LogKeyError, lockErr)
		} else {
			slog.Error("Failed to acquire lock", "lock", cfg.Server.LockFile, logutil.LogKeyError, lockErr)
		}
		os.Exit(1)
	}
	defer func() {
		if err := fl.Release(); err != nil {
			slog.Warn("release lock failed", "lock", fl.Path(), logutil.LogKeyError, err)
		}
	}()

	mgr := manager.NewManager(cfg)

	// Start Manager
	go mgr.Start()

	// Start HTTP Server
	server := api.NewServer(mgr)
	// 装配 /files/ 符号链接逃逸开关（否则 config 的 files_allow_symlink 不生效）。
	server.SetFilesAllowSymlink(cfg.Server.FilesAllowSymlink)

	// 排空退出触发通道：API POST /api/system/shutdown 触发「完成当前下载后退出」。
	drainTrigger := make(chan struct{}, 1)
	server.SetDrainTrigger(func() {
		select {
		case drainTrigger <- struct{}{}:
		default:
		}
	})
	router := server.Router()

	port := resolveHTTPPort(cfg)

	srv := &http.Server{
		Addr:    fmt.Sprintf(":%d", port),
		Handler: router,
	}

	go func() {
		slog.Info("Starting HTTP server", "port", port, "version", Version, "build_at", BuildAt)
		slog.Info("Web UI available", logutil.LogKeyURL, fmt.Sprintf("http://localhost:%d", port))
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			slog.Error("HTTP server failed", logutil.LogKeyError, err)
		}
	}()

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)

	// 排空退出 vs 信号退出二选一：
	//   - drainTrigger（API）→ 完成当前下载后退出（不取消在途）；
	//   - quit（SIGINT/SIGTERM）→ 现有优雅退出（取消在途，5s 超时）。
	select {
	case <-drainTrigger:
		slog.Info("Drain-to-exit requested via API: finishing in-flight downloads")
		mgrDrainCtx, mgrCancel := context.WithCancel(context.Background())
		defer mgrCancel()
		// 等所有在途下载完成（无超时；期间 HTTP 保持可用，可查进度）。
		mgr.WaitForDrain(mgrDrainCtx)
		slog.Info("In-flight downloads finished, shutting down")
	case sig := <-quit:
		slog.Info("Received shutdown signal", "signal", sig)
	}

	// Create shutdown context with 5s timeout
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Second signal: force exit
	go func() {
		sig2 := <-quit
		slog.Warn("Second signal received, force exiting", "signal", sig2)
		os.Exit(1)
	}()

	// Step 1: Mark in-flight objects and stop manager
	mgr.Stop(shutdownCtx)

	// Step 2: Graceful HTTP shutdown
	if err := srv.Shutdown(shutdownCtx); err != nil {
		slog.Error("HTTP server shutdown error", logutil.LogKeyError, err)
	}

	// Step 3: Wait for workers and flush storages
	mgr.WaitForShutdown(shutdownCtx)

	// Step 4: Close Mongo clients
	storage.CloseAllMongoClients()

	slog.Info("Server exited gracefully", "version", Version, "build_at", BuildAt)
}

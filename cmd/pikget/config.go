// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"
)

// config 是 pikget 配置（config.yaml）。
type config struct {
	Downloader downloaderConfig `yaml:"downloader"`
}

type downloaderConfig struct {
	HTTP   httpConfig `yaml:"http"`
	Pikpak pikpakCfg  `yaml:"pikpak"`
}

type httpConfig struct {
	UserAgent   string   `yaml:"user_agent"`
	Proxy       string   `yaml:"proxy"`
	TimeoutSecs int      `yaml:"timeout_secs"`
	MaxRetries  int      `yaml:"max_retries"`
	LimitRate   string   `yaml:"limit_rate"` // 直链下载带宽上限（ByteSize/s，如 5MiB/s；空=不限速）
	Headers     []string `yaml:"headers"`
}

type pikpakCfg struct {
	ShareRatio  float64 `yaml:"share_ratio"`
	ChunkSize   int64   `yaml:"chunk_size"`
	Concurrency int     `yaml:"concurrency"`
	// DisableProgressJournal 关闭下载进度 WAL（默认 false = 启用：分片完成即落盘，
	// 重启自动续传；状态目录 <UserCacheDir>/pikget/pikpak-progress）。
	DisableProgressJournal bool `yaml:"disable_progress_journal"`
	// DisableAutoRemove 默认 false = 结束自动永久删除转存副本（安全默认）。
	// 配置纪律：bool 必须默认 false——用**反转语义**（disable_auto_remove）表达
	// 「默认安全行为」，而不是默认 true。
	DisableAutoRemove bool   `yaml:"disable_auto_remove"`
	AccountsDir       string `yaml:"accounts_dir"`
	SecretsDir        string `yaml:"secrets_dir"`
}

// defaultConfig 返回默认配置。
func defaultConfig() config {
	return config{
		Downloader: downloaderConfig{
			HTTP: httpConfig{
				UserAgent:   "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/117.0.0.0 Safari/537.36",
				TimeoutSecs: 300,
				MaxRetries:  3,
			},
			Pikpak: pikpakCfg{
				// 0 = auto（匿名区上限按 416 边界探测；探测失败回落 50%）
				ShareRatio:  0,
				ChunkSize:   32 << 20, // 32MiB
				Concurrency: 4,
				// DisableAutoRemove 默认 false → hybrid AutoDelete=true（结束自动删转存）
				DisableAutoRemove: false,
			},
		},
	}
}

// defaultConfigPath 返回默认配置文件路径 ~/.config/pikget/config.yaml。
func defaultConfigPath() string {
	cfgDir, err := os.UserConfigDir()
	if err != nil {
		return filepath.Join(".", "config.yaml")
	}
	return filepath.Join(cfgDir, "pikget", "config.yaml")
}

// loadConfig 加载 config.yaml；文件不存在返回默认配置。
func loadConfig(path string) (config, error) {
	cfg := defaultConfig()
	if path == "" {
		path = defaultConfigPath()
	}
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return cfg, nil // 无配置文件用默认
		}
		return cfg, err
	}
	if err := yaml.Unmarshal(b, &cfg); err != nil {
		return cfg, err
	}
	return cfg, nil
}

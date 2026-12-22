// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package remotesave

import (
	"reflect"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// extraFilePaths 从 obj.Extra["files"] 提取全部子文件本地路径（复合下载清单）。
// 兼容 memory( []map[string]string / []any )、JSON 反序列化与 mongo BSON（bson.A/D）形态。
func extraFilePaths(v any) []string {
	if v == nil {
		return nil
	}
	if files, ok := v.([]map[string]string); ok {
		out := make([]string, 0, len(files))
		for _, f := range files {
			if p := strings.TrimSpace(f["path"]); p != "" {
				out = append(out, p)
			}
		}
		return out
	}
	rv := reflect.ValueOf(v)
	if rv.Kind() != reflect.Slice {
		return nil
	}
	out := make([]string, 0, rv.Len())
	for i := 0; i < rv.Len(); i++ {
		switch m := rv.Index(i).Interface().(type) {
		case map[string]any:
			if p, _ := m["path"].(string); strings.TrimSpace(p) != "" {
				out = append(out, p)
			}
		case map[string]string:
			if p := strings.TrimSpace(m["path"]); p != "" {
				out = append(out, p)
			}
		case bson.M:
			if p, _ := m["path"].(string); strings.TrimSpace(p) != "" {
				out = append(out, p)
			}
		case bson.D:
			for _, kv := range m {
				if kv.Key == "path" {
					if p, ok := kv.Value.(string); ok && strings.TrimSpace(p) != "" {
						out = append(out, p)
					}
					break
				}
			}
		}
	}
	return out
}

// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package manager

import (
	"os"
	"testing"

	"github.com/cocomhub/sproxy/pkg/audit"
)

func TestConfigAuditAppendAndRead(t *testing.T) {
	dir := t.TempDir()
	if err := appendConfigAudit(dir, configAuditEntry{
		Action: "config.update",
		Actor:  "tester",
		Object: "config_1.yaml",
		Detail: "update",
		Meta:   map[string]any{"source": "unit-test"},
	}); err != nil {
		t.Fatalf("appendConfigAudit: %v", err)
	}
	if err := appendConfigAudit(dir, configAuditEntry{
		Action: "config.rollback",
		Actor:  "ops",
		Object: "config_2.yaml",
		Detail: "rollback",
	}); err != nil {
		t.Fatalf("appendConfigAudit rollback: %v", err)
	}
	entries, err := readConfigAudit(dir, audit.EntryFilter{Scope: configAuditScope})
	if err != nil {
		t.Fatalf("readConfigAudit: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("entries = %d, want 2", len(entries))
	}
	foundUpdate, foundRollback := false, false
	for _, e := range entries {
		if e.Action == "config.update" && e.Actor == "tester" && e.Object == "config_1.yaml" {
			foundUpdate = true
		}
		if e.Action == "config.rollback" && e.Actor == "ops" && e.Object == "config_2.yaml" {
			foundRollback = true
		}
	}
	if !foundUpdate || !foundRollback {
		t.Fatalf("missing entries: update=%v rollback=%v (%+v)", foundUpdate, foundRollback, entries)
	}
	onlyRollback, err := readConfigAudit(dir, audit.EntryFilter{Scope: configAuditScope, Action: "config.rollback"})
	if err != nil {
		t.Fatalf("readConfigAudit filtered: %v", err)
	}
	if len(onlyRollback) != 1 || onlyRollback[0].Action != "config.rollback" {
		t.Fatalf("filtered entries = %+v", onlyRollback)
	}
}

func TestFileSHA256(t *testing.T) {
	p := t.TempDir() + "/abc.txt"
	if err := os.WriteFile(p, []byte("abc"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := fileSHA256(p); got != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Fatalf("fileSHA256 = %q", got)
	}
	if got := fileSHA256(p + ".missing"); got != "" {
		t.Fatalf("missing file digest = %q, want empty", got)
	}
}

func TestReadConfigAuditMissingDirReturnsEmpty(t *testing.T) {
	entries, err := readConfigAudit(t.TempDir()+"/missing", audit.EntryFilter{})
	if err != nil {
		t.Fatalf("readConfigAudit missing dir: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("entries = %d, want 0", len(entries))
	}
}

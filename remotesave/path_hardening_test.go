// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package remotesave

import (
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/storage"
)

func TestParseTaskConfigRejectsInvalidVolume(t *testing.T) {
	cases := []string{
		"bad:vol",
		"a/b",
		"CON",
		"bad\x01vol",
		"trail.",
	}
	for _, vol := range cases {
		_, err := ParseTaskConfig(map[string]any{"remote_save": map[string]any{
			"enabled": true,
			"volume":  vol,
		}})
		if err == nil {
			t.Fatalf("ParseTaskConfig volume=%q: expected error", vol)
		}
	}
}

func TestSanitizeRemoteRelProducesValidSegments(t *testing.T) {
	rel, err := sanitizeRemoteRel(`dir/sub/na?me:bad.mp4`)
	if err != nil {
		t.Fatalf("sanitizeRemoteRel: %v", err)
	}
	for seg := range strings.SplitSeq(rel, "/") {
		if !storage.ValidSegmentName(seg) {
			t.Fatalf("sanitized segment %q invalid under sproxy storage.ValidSegmentName", seg)
		}
	}
}

// Copyright 2026 jinghero

package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"modavd/internal/testutil"
	"modavd/internal/usage"
)

func TestUsageCommand(t *testing.T) {
	dir := testutil.TempDir(t)
	if err := os.Mkdir(filepath.Join(dir, "components"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "components", "sample"), make([]byte, 8192), 0600); err != nil {
		t.Fatal(err)
	}
	var out, logs bytes.Buffer
	invoke := func(args ...string) int {
		out.Reset()
		logs.Reset()
		return run(t.Context(), append([]string{"--root", dir, "usage"}, args...), nil, &out, &logs, defaultDeps())
	}
	var body struct {
		OK   bool
		Data usage.Result
	}
	if code := invoke("--json"); code != 0 || json.Unmarshal(out.Bytes(), &body) != nil || !body.OK ||
		body.Data.TotalBytes == 0 || body.Data.ComponentsBytes != body.Data.TotalBytes || body.Data.Instances == nil || body.Data.FreeBytes == nil {
		t.Fatalf("json %d: %s %s", code, out.String(), logs.String())
	}
	if code := invoke(); code != 0 || !strings.Contains(out.String(), usageSize(body.Data.TotalBytes)) {
		t.Fatalf("human %d: %s %s", code, out.String(), logs.String())
	}
	if code := invoke("0"); code != 2 {
		t.Fatalf("unexpected argument: exit %d", code)
	}
}

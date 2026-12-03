package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestTruncateOutputUTF8Safe(t *testing.T) {
	// 3-byte UTF-8 rune "€" repeated
	s := strings.Repeat("€", 10)
	out := truncateOutput(s, 5)
	prefix, _, _ := strings.Cut(out, "\n... [truncated")
	if !utf8.ValidString(prefix) {
		t.Fatalf("truncateOutput split a multi-byte UTF-8 rune: %q", prefix)
	}
}

func TestEditFileEdgeCasesAndReadFileRange(t *testing.T) {
	tmp := t.TempDir()
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(tmp); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })

	cfg := defaultConfig()
	cfg.Sentinel.Enabled = false

	filePath := filepath.Join(tmp, "sample.txt")
	if err := os.WriteFile(filePath, []byte("dup\nline2\ndup\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Empty old_text rejected
	argsEmpty, _ := json.Marshal(map[string]string{"path": "sample.txt", "old_text": "", "new_text": "x"})
	tc := ToolCall{}
	tc.Function.Name = "edit_file"
	tc.Function.Arguments = string(argsEmpty)
	if out := executeAgentTool(context.Background(), cfg, tc, true, nil); !strings.Contains(out, "must be non-empty") {
		t.Fatalf("expected empty old_text error, got %q", out)
	}

	// Ambiguous multi-match rejected
	argsDup, _ := json.Marshal(map[string]string{"path": "sample.txt", "old_text": "dup", "new_text": "x"})
	tc.Function.Arguments = string(argsDup)
	if out := executeAgentTool(context.Background(), cfg, tc, true, nil); !strings.Contains(out, "matched 2 locations") {
		t.Fatalf("expected ambiguous match error, got %q", out)
	}

	// Out-of-range read_file returns range error instead of full file
	tcRead := ToolCall{}
	tcRead.Function.Name = "read_file"
	tcRead.Function.Arguments = `{"path":"sample.txt","start_line":500,"end_line":510}`
	if out := executeAgentTool(context.Background(), cfg, tcRead, true, nil); !strings.Contains(out, "out of range") {
		t.Fatalf("expected out-of-range error, got %q", out)
	}
}

func TestDiscoveryToolsListFindSearch(t *testing.T) {
	tmp := t.TempDir()
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(tmp); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })

	if err := os.MkdirAll(filepath.Join(tmp, "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(tmp, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(tmp, "pkg", "alpha.go"), []byte("package pkg\nfunc Hello() {}\n"), 0o644)
	_ = os.WriteFile(filepath.Join(tmp, ".env"), []byte("SECRET=Hello\n"), 0o600)
	_ = os.WriteFile(filepath.Join(tmp, ".git", "HEAD"), []byte("Hello\n"), 0o644)

	cfg := defaultConfig()
	cfg.Sentinel.Enabled = false

	tcList := ToolCall{}
	tcList.Function.Name = "list_dir"
	tcList.Function.Arguments = `{"path":".","max_depth":2}`
	listOut := executeAgentTool(context.Background(), cfg, tcList, true, nil)
	if !strings.Contains(listOut, "pkg/alpha.go") || strings.Contains(listOut, ".env") || strings.Contains(listOut, ".git") {
		t.Fatalf("unexpected list_dir output: %q", listOut)
	}

	tcFind := ToolCall{}
	tcFind.Function.Name = "find_files"
	tcFind.Function.Arguments = `{"pattern":"*.go","path":"."}`
	findOut := executeAgentTool(context.Background(), cfg, tcFind, true, nil)
	if !strings.Contains(findOut, "pkg/alpha.go") {
		t.Fatalf("unexpected find_files output: %q", findOut)
	}

	tcSearch := ToolCall{}
	tcSearch.Function.Name = "search_files"
	tcSearch.Function.Arguments = `{"query":"Hello","path":".","glob":"*.go"}`
	searchOut := executeAgentTool(context.Background(), cfg, tcSearch, true, nil)
	if !strings.Contains(searchOut, "pkg/alpha.go:2:func Hello() {}") || strings.Contains(searchOut, "SECRET") {
		t.Fatalf("unexpected search_files output: %q", searchOut)
	}
}

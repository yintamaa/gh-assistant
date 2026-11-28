package agents

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestParsePool(t *testing.T) {
	tests := []struct {
		name    string
		in      string
		want    string
		wantErr string
	}{
		{name: "empty", in: "  ", want: ""},
		{name: "canonical order and dedupe", in: " claude-code:opus@max , codex:gpt-x@HIGH,claude:opus", want: "claude:opus@max,codex:gpt-x@high"},
		{name: "at sign kept in model id", in: "codex:org@model", want: "codex:org@model"},
		{name: "missing model", in: "codex", wantErr: "invalid"},
		{name: "empty model", in: "codex:", wantErr: "invalid"},
		{name: "option injection", in: "codex:--dangerously-bypass", wantErr: "invalid"},
		{name: "option injection after effort split", in: "codex:-x@high", wantErr: "invalid"},
		{name: "space injection", in: "codex:gpt --yolo", wantErr: "invalid"},
		{name: "newline injection", in: "codex:gpt\n-x", wantErr: "invalid"},
		{name: "unknown provider", in: "nope:model", wantErr: "unsupported"},
		{name: "unsupported cli", in: "gemini:m", wantErr: "unsupported"},
		{name: "codex rejects max", in: "codex:gpt@max", wantErr: "effort"},
		{name: "claude rejects minimal", in: "claude:opus@minimal", wantErr: "effort"},
		{name: "too long", in: "codex:" + strings.Repeat("m", 201), wantErr: "invalid"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			refs, err := ParsePool(tt.in)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err=%v, want containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := FormatPool(refs); got != tt.want {
				t.Fatalf("got %q want %q", got, tt.want)
			}
		})
	}
}

func TestParsePoolSizeLimit(t *testing.T) {
	var parts []string
	for i := 0; i <= MaxPoolAgents; i++ {
		parts = append(parts, "codex:m"+string(rune('a'+i)))
	}
	if _, err := ParsePool(strings.Join(parts, ",")); err == nil {
		t.Fatal("pool size limit not enforced")
	}
}

// writeScript creates an executable shell script in dir.
func writeScript(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestDetectWithFakePath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell scripts")
	}
	tests := []struct {
		name        string
		scripts     map[string]string
		provider    string
		wantCommand string
		wantVersion string
	}{
		{name: "codex found", scripts: map[string]string{"codex": "echo codex-cli 1.0\n"}, provider: "codex", wantCommand: "codex", wantVersion: "codex-cli 1.0"},
		{name: "claude found, first version line kept", scripts: map[string]string{"claude": "echo '2.0 (Claude Code)'\necho extra\n"}, provider: "claude", wantCommand: "claude", wantVersion: "2.0 (Claude Code)"},
		{name: "failing version check still detected", scripts: map[string]string{"codex": "exit 3\n"}, provider: "codex", wantCommand: "codex"},
		{name: "claude missing", scripts: map[string]string{"codex": "echo codex-cli 1.0\n"}, provider: "claude"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			for name, body := range tt.scripts {
				writeScript(t, dir, name, body)
			}
			t.Setenv("PATH", dir)
			got := Detector{}.Detect(context.Background(), tt.provider)
			if tt.wantCommand == "" {
				if got.Command != "" || got.Error == "" {
					t.Fatalf("expected not found, got %+v", got)
				}
				return
			}
			if got.Command != filepath.Join(dir, tt.wantCommand) || got.Version != tt.wantVersion {
				t.Fatalf("got %+v, want command %q version %q", got, tt.wantCommand, tt.wantVersion)
			}
		})
	}
	if all := (Detector{LookPath: func(string) (string, error) { return "", errors.New("no") }}).DetectAll(context.Background()); len(all) != len(Providers) {
		t.Fatalf("DetectAll=%v", all)
	}
}

func TestParseModels(t *testing.T) {
	tests := []struct {
		name     string
		provider string
		raw      string
		want     []string
		wantErr  bool
	}{
		{name: "app-server list hides hidden", provider: "codex", raw: `{"data":[{"id":"gpt-a","displayName":"A","isDefault":true},{"id":"secret","hidden":true},{"id":"gpt-b"}],"nextCursor":null}`, want: []string{"gpt-a", "gpt-b"}},
		{name: "claude init response", provider: "claude", raw: `{"models":[{"value":"default","displayName":"Default"},{"value":"opus"}],"commands":[]}`, want: []string{"default", "opus"}},
		{name: "partial page refused", provider: "codex", raw: `{"data":[{"id":"m"}],"nextCursor":"abc"}`, wantErr: true},
		{name: "empty refused", provider: "codex", raw: `{"data":[]}`, wantErr: true},
		{name: "duplicate refused", provider: "codex", raw: `{"data":[{"id":"m"},{"id":"m"}]}`, wantErr: true},
		{name: "option-like id refused", provider: "codex", raw: `{"data":[{"id":"--yolo"}]}`, wantErr: true},
		{name: "garbage refused", provider: "codex", raw: `not json`, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseModels(tt.provider, json.RawMessage(tt.raw))
			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected error, got %v", got)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var ids []string
			for _, m := range got {
				ids = append(ids, m.ID)
			}
			if strings.Join(ids, ",") != strings.Join(tt.want, ",") {
				t.Fatalf("got %v want %v", ids, tt.want)
			}
			if tt.provider == "codex" && !got[0].Default {
				t.Fatal("default flag lost")
			}
		})
	}
}

func TestAppServerProtocolWithFakeCLI(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell scripts")
	}
	dir := t.TempDir()
	writeScript(t, dir, "codex", `if [ "$1" = "--version" ]; then echo codex-cli 9; exit 0; fi
read line
echo '{"id":1,"result":{}}'
read line
read line
case "$line" in *model/list*) ;; *) echo '{"id":2,"error":{"message":"unexpected"}}'; exit 0;; esac
echo '{"method":"some/notification","params":{}}'
echo '{"id":2,"result":{"data":[{"id":"gpt-fake","displayName":"Fake","isDefault":true}]}}'
`)
	t.Setenv("PATH", dir)
	c := &Catalogs{Timeout: 5 * time.Second}
	catalog, err := c.Models(context.Background(), "codex")
	if err != nil {
		t.Fatal(err)
	}
	if len(catalog.Models) != 1 || catalog.Models[0].ID != "gpt-fake" || catalog.Command != filepath.Join(dir, "codex") {
		t.Fatalf("catalog=%+v", catalog)
	}
}

func TestCatalogTimeoutIsPerProvider(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell scripts")
	}
	dir := t.TempDir()
	writeScript(t, dir, "codex", "if [ \"$1\" = --version ]; then echo codex-cli 9; exit 0; fi\n/bin/sleep 5\n")
	t.Setenv("PATH", dir)
	c := &Catalogs{Timeout: 300 * time.Millisecond}
	start := time.Now()
	_, err := c.Models(context.Background(), "codex")
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("err=%v", err)
	}
	if time.Since(start) > 4*time.Second {
		t.Fatal("timeout not enforced")
	}
}

func TestResolvePool(t *testing.T) {
	fetches := 0
	c := &Catalogs{
		Detector: Detector{
			LookPath: func(name string) (string, error) {
				if name == "codex" || name == "claude" {
					return "/fake/" + name, nil
				}
				return "", errors.New("not found")
			},
			Version: func(context.Context, string) (string, error) { return "v1", nil },
		},
		Fetch: func(_ context.Context, provider, _ string) (json.RawMessage, error) {
			fetches++
			if provider == "claude" {
				return nil, errors.New("boom")
			}
			return json.RawMessage(`{"data":[{"id":"gpt-a"},{"id":"gpt-b"}]}`), nil
		},
	}
	refs, err := ParsePool("codex:gpt-b@high,codex:gone,claude:opus,codex:gpt-a")
	if err != nil {
		t.Fatal(err)
	}
	entries := c.ResolvePool(context.Background(), refs)
	var states []string
	for _, e := range entries {
		if e.Execution != nil {
			states = append(states, "ok")
		} else {
			states = append(states, "x")
		}
	}
	if strings.Join(states, ",") != "ok,x,x,ok" {
		t.Fatalf("states=%v entries=%+v", states, entries)
	}
	avail := Available(entries)
	if len(avail) != 2 || avail[0] != (Execution{Provider: "codex", Model: "gpt-b", Command: "/fake/codex", Effort: "high"}) {
		t.Fatalf("available=%+v", avail)
	}
	if fetches != 2 {
		t.Fatalf("catalog fetched %d times, want once per provider", fetches)
	}
}

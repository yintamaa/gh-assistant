package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// offlineRunner fails every gh/git call so tests never reach the network.
type offlineRunner struct{ calls []string }

func (o *offlineRunner) Run(_ context.Context, _ string, name string, args ...string) ([]byte, error) {
	o.calls = append(o.calls, name+" "+strings.Join(args, " "))
	return nil, errors.New("offline")
}

func runCLI(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	fake := &offlineRunner{}
	runner = fake
	t.Cleanup(func() { runner = nil })
	var out, errb bytes.Buffer
	code := run(context.Background(), args, &out, &errb)
	return code, out.String(), errb.String()
}

func TestHelpAndVersion(t *testing.T) {
	t.Setenv("GH_ASSISTANT_HOME", t.TempDir())
	for _, args := range [][]string{{"--help"}, {"help"}} {
		code, out, _ := runCLI(t, args...)
		if code != 0 || !strings.Contains(out, "Assistant for GitHub") || !strings.Contains(out, "gh assistant") {
			t.Fatalf("%v: code=%d out=%q", args, code, out)
		}
	}
	if code, out, _ := runCLI(t, "version"); code != 0 || !strings.HasPrefix(out, "gh-assistant ") {
		t.Fatalf("version: %d %q", code, out)
	}
}

func TestStatusEmptyHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GH_ASSISTANT_HOME", home)
	code, out, _ := runCLI(t, "status")
	if code != 0 || !strings.Contains(out, "no jobs") {
		t.Fatalf("code=%d out=%q", code, out)
	}
	code, out, _ = runCLI(t, "status", "--json")
	if code != 0 || !strings.Contains(out, `"jobs": []`) {
		t.Fatalf("code=%d out=%q", code, out)
	}
	if entries, _ := os.ReadDir(home); len(entries) != 0 {
		t.Fatalf("status wrote files: %v", entries)
	}
}

func TestRunNeedsABoundRepo(t *testing.T) {
	t.Setenv("GH_ASSISTANT_HOME", t.TempDir())
	code, _, errOut := runCLI(t, "run", "demo#1")
	if code != 2 || !strings.Contains(errOut, "bind the repository first") {
		t.Fatalf("code=%d err=%q", code, errOut)
	}
	if code, _, errOut := runCLI(t, "run", "demo#1", "--until", "deploy"); code != 2 {
		t.Fatalf("bad --until accepted: %d %q", code, errOut)
	}
}

func TestRunDryRunOffline(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GH_ASSISTANT_HOME", home)
	t.Setenv("PATH", t.TempDir()) // no agent CLIs
	cfg := filepath.Join(home, "config.json")
	body := `{"agents":{"implement":"codex:m"},"identity":{"github":"your-github-login","name":"Your Name","email":"you@example.com"},
	  "workdir":"/work","profiles":{"demo":{"upstream":"example/demo","claim":{"mode":"optional"},"verify":["make test"]}}}`
	if err := os.WriteFile(cfg, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, _ := runCLI(t, "--config", cfg, "run", "demo#12", "--dry-run", "--offline")
	if code != 0 {
		t.Fatalf("code=%d out=%s", code, out)
	}
	for _, want := range []string{"DRY RUN: demo-12", "make test", "unavailable codex:m", "git@github.com:your-github-login/demo.git",
		"Claim (optional)", "/work/example/demo-12", "Your Name <you@example.com>"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
	if entries, _ := os.ReadDir(home); len(entries) != 1 {
		t.Fatalf("dry run wrote files: %v", entries)
	}
}

func TestUsageErrors(t *testing.T) {
	t.Setenv("GH_ASSISTANT_HOME", t.TempDir())
	cases := [][]string{
		{},
		{"frobnicate"},
		{"run", "nope#1", "--dry-run"},
		{"scan", "--repo", "nope"},
		{"bind"},
		{"bind", "example/demo", "--dry-run", "--write"},
		{"abandon", "demo#1"},
		{"babysit", "a#1", "b#2"},
		{"run", "demo#1", "--offline"},
		{"watch", "demo", "--once"},
		{"run", "demo#1", "--dry-run", "--yes"},
	}
	for _, args := range cases {
		if code, _, _ := runCLI(t, args...); code != 2 {
			t.Fatalf("%v: code=%d", args, code)
		}
	}
}

func TestBindFailsCleanlyOffline(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GH_ASSISTANT_HOME", home)
	code, _, errOut := runCLI(t, "bind", "example/demo", "--write")
	if code != 1 || !strings.Contains(errOut, "read example/demo") {
		t.Fatalf("code=%d err=%q", code, errOut)
	}
	if _, err := os.Stat(filepath.Join(home, "config.json")); err == nil {
		t.Fatal("config written after a failed bind")
	}
}

func TestServeRefusesNonLoopbackWithoutAllowRemote(t *testing.T) {
	t.Setenv("GH_ASSISTANT_HOME", t.TempDir())
	for _, args := range [][]string{
		{"serve", "--addr", "0.0.0.0:0"},
		{"serve", "--addr", "192.0.2.1:7777"},
		{"serve", "--allow-remote=false", "--addr", "[::]:0"},
	} {
		code, _, errOut := runCLI(t, args...)
		if code != 2 || !strings.Contains(errOut, "not a loopback address") {
			t.Fatalf("%v: code=%d stderr=%q", args, code, errOut)
		}
	}
}

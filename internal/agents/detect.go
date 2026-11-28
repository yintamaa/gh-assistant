package agents

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// Detector finds agent CLIs on PATH. LookPath and Version are injectable so
// tests can use a fake PATH or canned version output.
type Detector struct {
	LookPath func(string) (string, error)
	// Version runs "<path> --version" and returns stdout.
	Version func(ctx context.Context, path string) (string, error)
}

// Installed describes one detected CLI.
type Installed struct {
	Provider string `json:"provider"`
	Command  string `json:"command,omitempty"`
	Version  string `json:"version,omitempty"`
	Error    string `json:"error,omitempty"`
}

func (d Detector) lookPath(name string) (string, error) {
	if d.LookPath != nil {
		return d.LookPath(name)
	}
	return exec.LookPath(name)
}

func (d Detector) version(ctx context.Context, path string) (string, error) {
	if d.Version != nil {
		return d.Version(ctx, path)
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "--version")
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	return string(out), err
}

// Detect resolves one provider to an executable path. The binary name is the
// provider name; the version is informational only.
func (d Detector) Detect(ctx context.Context, provider string) Installed {
	result := Installed{Provider: provider}
	path, err := d.lookPath(provider)
	if err != nil {
		result.Error = fmt.Sprintf("no %s CLI on PATH", provider)
		return result
	}
	out, _ := d.version(ctx, path)
	result.Command = path
	result.Version = strings.TrimSpace(strings.SplitN(strings.TrimSpace(out), "\n", 2)[0])
	return result
}

// DetectAll detects every supported provider.
func (d Detector) DetectAll(ctx context.Context) []Installed {
	out := make([]Installed, 0, len(Providers))
	for _, p := range Providers {
		out = append(out, d.Detect(ctx, p))
	}
	return out
}

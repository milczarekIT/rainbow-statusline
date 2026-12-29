package integration

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// Caveman's proxy (@caveman-ai/cli) is not a plugin: Claude Code reaches it
// through ANTHROPIC_BASE_URL and it keeps its state in its own home folder.

const prefixCaveProxy = "cavep-" // all-time total, one per Caveman home

// caveProxyKey keeps sessions with different Caveman homes apart. The refresh
// process inherits the environment, so it resolves the same home.
func caveProxyKey() string { return hashKey(prefixCaveProxy, cavemanHome()) }

// runCaveStats asks for what `caveman stats --json --all-time --agent claude`
// prints; that command only starts this binary. Replaced in tests.
var runCaveStats = func(ctx context.Context) ([]byte, error) {
	cmd := exec.CommandContext(ctx, cavemanProxyBin(), "stats", "--report", "--agent", "claude", "--days", "0")
	hideWindow(cmd)
	cmd.WaitDelay = 2 * time.Second
	return cmd.Output()
}

// cavemanHome ignores a relative CAVEMAN_HOME: a project folder could supply
// the files, and the binary, behind it. For the same reason it is empty when
// the home folder is unknown.
func cavemanHome() string {
	if d := os.Getenv("CAVEMAN_HOME"); filepath.IsAbs(d) {
		return d
	}
	h, _ := homeDir()
	if !filepath.IsAbs(h) {
		return ""
	}
	return filepath.Join(h, ".caveman")
}

// cavemanProxyBin prefers Caveman's own install folder, which the PATH of a
// status line process may lack.
func cavemanProxyBin() string {
	name := "caveman-proxy"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	home := cavemanHome()
	if home == "" {
		return name
	}
	p := filepath.Join(home, "bin", name)
	if info, err := os.Stat(p); err == nil && info.Mode().IsRegular() {
		return p
	}
	return name
}

// cavemanProxyActive reports whether Claude Code is routed to a local Caveman
// proxy that is running now. An installed but unused proxy does not count.
func cavemanProxyActive() bool {
	home := cavemanHome()
	if home == "" {
		return false
	}
	u, err := url.Parse(claudeBaseURL())
	if err != nil || u.Port() == "" {
		return false
	}
	if ip := net.ParseIP(u.Hostname()); !strings.EqualFold(u.Hostname(), "localhost") && (ip == nil || !ip.IsLoopback()) {
		return false
	}
	raw, err := os.ReadFile(filepath.Join(home, "run", u.Port()+".json"))
	if err != nil {
		return false
	}
	var run struct {
		Schema string `json:"schema"`
		PID    int    `json:"pid"`
	}
	return json.Unmarshal(raw, &run) == nil && run.Schema == "caveman.proxy.run.v1" && pidAlive(run.PID)
}

// claudeBaseURL trusts the environment first: Claude Code starts the status line
// with the env of its settings already applied, a --settings file included. The
// settings file answers when this runs outside Claude Code, as the guide does.
func claudeBaseURL() string {
	if v := os.Getenv("ANTHROPIC_BASE_URL"); v != "" {
		return v
	}
	raw, err := os.ReadFile(claudeSettings())
	if err != nil {
		return ""
	}
	var cfg struct {
		Env struct {
			BaseURL string `json:"ANTHROPIC_BASE_URL"`
		} `json:"env"`
	}
	if json.Unmarshal(raw, &cfg) != nil {
		return ""
	}
	return cfg.Env.BaseURL
}

// pidAlive refuses ids the system calls would misread: zero and below address a
// process group, and a larger one would be cut to 32 bits.
func pidAlive(pid int) bool {
	return pid > 0 && pid <= math.MaxInt32 && processRunning(pid)
}

// computeCaveProxy keeps the all-time saved and original input tokens.
func computeCaveProxy(ctx context.Context) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := runCaveStats(ctx)
	if err != nil {
		return nil, err
	}
	var r struct {
		Schema string `json:"schema"`
		Totals struct {
			Saved  *int64 `json:"saved_tokens"`
			Before *int64 `json:"before_tokens"`
		} `json:"totals"`
	}
	if json.Unmarshal(out, &r) != nil || r.Schema != "caveman.stats.v1" || r.Totals.Saved == nil || r.Totals.Before == nil {
		return nil, errors.New("caveman: unexpected stats output")
	}
	return pairText(*r.Totals.Saved, *r.Totals.Before), nil
}

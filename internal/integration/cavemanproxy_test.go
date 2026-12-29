package integration

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/milczarekIT/rainbow-statusline/internal/model"
)

const proxyURL = "http://127.0.0.1:8787/w/claude"

func runFile(t *testing.T, e *env, pid int) {
	t.Helper()
	write(t, filepath.Join(e.caveHome, "run", "8787.json"),
		`{"schema":"caveman.proxy.run.v1","owner":"start","pid":`+strconv.Itoa(pid)+`,"port":8787}`)
}

// proxySetup is a machine with a live proxy that Claude Code is routed to.
func proxySetup(t *testing.T) *env {
	t.Helper()
	e := setup(t)
	runFile(t, e, os.Getpid())
	t.Setenv("ANTHROPIC_BASE_URL", proxyURL)
	e.canned[caveProxyKey()] = "2645 3700000"
	return e
}

// deadPid is the id of a process that has already been waited for.
func deadPid(t *testing.T) int {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	return cmd.Process.Pid
}

func TestCavemanProxyBadge(t *testing.T) {
	const proxyOnly = "[CAVEMAN] (t: 2.6k · 0.07%)"
	for name, tc := range map[string]struct{ flag, total, want string }{
		"proxy only":       {"", "2645 3700000", proxyOnly},
		"both":             {"full", "2645 3700000", "[CAVEMAN] (c: ~156.2k | t: ~156.2k) (proxy t: 2.6k · 0.07%)"},
		"plugin in lite":   {"lite", "2645 3700000", "[CAVEMAN:LITE] (proxy t: 2.6k · 0.07%)"},
		"plugin off":       {"off", "2645 3700000", proxyOnly},
		"negative savings": {"", "-20 1000", "[CAVEMAN] (t: —)"},
		"no requests yet":  {"", "0 0", "[CAVEMAN] (t: —)"},
		"not computed":     {"", "", "[CAVEMAN] (t: —)"},
	} {
		t.Run(name, func(t *testing.T) {
			e := proxySetup(t)
			e.canned[keyCaveTotal] = "84100"
			e.canned[caveProxyKey()] = tc.total
			if tc.flag != "" {
				installPlugin(t, e, cavemanPlugin, true)
				write(t, filepath.Join(e.dir, ".caveman-active"), tc.flag)
			}
			if b, ok := caveBadge(i64(84100)); !ok || text(b) != tc.want {
				t.Fatalf("got %q %v want %q", text(b), ok, tc.want)
			}
			if !(caveman{}).Detected() {
				t.Error("not detected")
			}
		})
	}
}

func TestCavemanProxyIsClaudeOnly(t *testing.T) {
	proxySetup(t)
	if b, ok := (caveman{}).Badge(model.Session{Agent: "opencode"}); ok {
		t.Fatalf("got %q", text(b))
	}
}

func TestCavemanProxyDetection(t *testing.T) {
	settings := func(url string) func(*testing.T, *env) {
		return func(t *testing.T, e *env) {
			write(t, filepath.Join(e.dir, "settings.json"), `{"env":{"ANTHROPIC_BASE_URL":"`+url+`"}}`)
		}
	}
	base := func(url string) func(*testing.T, *env) {
		return func(t *testing.T, _ *env) { t.Setenv("ANTHROPIC_BASE_URL", url) }
	}
	raw := func(content string) func(*testing.T, *env) {
		return func(t *testing.T, e *env) { write(t, filepath.Join(e.caveHome, "run", "8787.json"), content) }
	}
	for name, tc := range map[string]struct {
		change func(*testing.T, *env)
		want   bool
	}{
		"live":            {func(*testing.T, *env) {}, true},
		"localhost":       {base("http://localhost:8787/w/claude"), true},
		"upper-case host": {base("http://LOCALHOST:8787/w/claude"), true},
		"ipv6":            {base("http://[::1]:8787/w/claude"), true},
		"from settings": {func(t *testing.T, e *env) {
			t.Setenv("ANTHROPIC_BASE_URL", "")
			settings(proxyURL)(t, e)
		}, true},
		"env wins over settings": {settings("https://api.example.com"), true}, // Claude Code has already merged them
		"remote env over local settings": {func(t *testing.T, e *env) {
			t.Setenv("ANTHROPIC_BASE_URL", "https://api.example.com")
			settings(proxyURL)(t, e)
		}, false},
		"no base url":        {base(""), false},
		"remote host":        {base("http://gateway.example.com:8787/w/claude"), false},
		"no port":            {base("http://127.0.0.1/w/claude"), false},
		"other port":         {base("http://127.0.0.1:9999/w/claude"), false},
		"dead pid":           {func(t *testing.T, e *env) { runFile(t, e, deadPid(t)) }, false},
		"pid zero":           {func(t *testing.T, e *env) { runFile(t, e, 0) }, false},
		"negative pid":       {func(t *testing.T, e *env) { runFile(t, e, -1) }, false},
		"pid beyond 32 bits": {raw(`{"schema":"caveman.proxy.run.v1","pid":4294967296}`), false},
		"other schema":       {raw(`{"schema":"x","pid":` + strconv.Itoa(os.Getpid()) + `}`), false},
		"damaged run file":   {raw(`{`), false},
		"stopped": {func(t *testing.T, e *env) {
			if err := os.Remove(filepath.Join(e.caveHome, "run", "8787.json")); err != nil {
				t.Fatal(err)
			}
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			e := proxySetup(t)
			tc.change(t, e)
			if got := cavemanProxyActive(); got != tc.want {
				t.Fatalf("got %v want %v", got, tc.want)
			}
			if _, ok := caveBadge(nil); ok != tc.want {
				t.Fatalf("badge shown: %v want %v", ok, tc.want)
			}
		})
	}
}

func TestCavemanProxyTotalIsPerHome(t *testing.T) {
	e := proxySetup(t)
	first := caveProxyKey()
	e.caveHome = filepath.Join(e.dir, "second-home")
	t.Setenv("CAVEMAN_HOME", e.caveHome)
	runFile(t, e, os.Getpid())
	e.canned[caveProxyKey()] = "200 1000"
	if b, _ := caveBadge(nil); caveProxyKey() == first || text(b) != "[CAVEMAN] (t: 200 · 20.00%)" {
		t.Fatalf("got %q", text(b))
	}
}

// Without a home folder the paths would be relative, and a project folder could
// supply the run file and the binary behind them.
func TestCavemanProxyNeedsAnAbsoluteHome(t *testing.T) {
	e := proxySetup(t)
	t.Setenv("CAVEMAN_HOME", "caveman-home") // relative, so ignored
	t.Chdir(e.dir)
	name := filepath.Base(cavemanProxyBin())
	for _, home := range []string{"caveman-home", ".caveman"} {
		write(t, filepath.Join(home, "run", "8787.json"), `{"schema":"caveman.proxy.run.v1","pid":`+strconv.Itoa(os.Getpid())+`}`)
		write(t, filepath.Join(home, "bin", name), "")
	}
	old := homeDir
	t.Cleanup(func() { homeDir = old })
	for _, h := range []string{"", "."} {
		homeDir = func() (string, error) { return h, nil }
		if cavemanProxyActive() {
			t.Errorf("home %q: active", h)
		}
		if got := cavemanProxyBin(); got != name {
			t.Errorf("home %q: runs %q", h, got)
		}
	}
}

func TestCavemanProxyTotal(t *testing.T) {
	setup(t)
	old := runCaveStats
	t.Cleanup(func() { runCaveStats = old })
	for name, tc := range map[string]struct {
		out  string
		err  error
		want string // empty: an error
	}{
		"ok":            {`{"schema":"caveman.stats.v1","totals":{"saved_tokens":2645,"before_tokens":3700000}}`, nil, "2645 3700000"},
		"negative":      {`{"schema":"caveman.stats.v1","totals":{"saved_tokens":-3,"before_tokens":10}}`, nil, "-3 10"},
		"old binary":    {`{"tokens_in":5,"compression_tokens_saved":1}`, nil, ""},
		"missing field": {`{"schema":"caveman.stats.v1","totals":{"saved_tokens":1}}`, nil, ""},
		"not json":      {`oops`, nil, ""},
		"failed":        {``, errors.New("exit 1"), ""},
	} {
		t.Run(name, func(t *testing.T) {
			runCaveStats = func(context.Context) ([]byte, error) { return []byte(tc.out), tc.err }
			v, err := compute(t.Context(), caveProxyKey())
			if string(v) != tc.want || (err != nil) != (tc.want == "") {
				t.Fatalf("got %q %v want %q", v, err, tc.want)
			}
		})
	}
}

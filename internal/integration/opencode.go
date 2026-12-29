package integration

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/milczarekIT/rainbow-statusline/internal/model"
)

const (
	keyCaveTotalOC = "cave-total-opencode"
	// caveRecordDir holds one empty file per session that started in Caveman's
	// full mode. Creating a file is atomic on every platform and two OpenCode
	// windows cannot lose each other's record, which rewriting one log could.
	caveRecordDir = "opencode-cave-sessions"
	// prefixCaveSeen marks a session as seen, so only its first sight decides.
	prefixCaveSeen = "caves-"
	caveRecordAge  = 60 * time.Second
)

var (
	// Replaced in tests.
	openCodeDir    = defaultOpenCodeDir
	openCodeDB     = defaultOpenCodeDB
	oldCaveLogPath = func() string {
		h, _ := homeDir()
		return filepath.Join(h, ".cache", "opencode-statusline", "cave-sessions")
	}

	openCodeSessionPattern = regexp.MustCompile(`^ses_[0-9A-Za-z_]+$`)
)

// ValidOpenCodeSession accepts only ids of the form OpenCode gives its sessions.
func ValidOpenCodeSession(id string) bool { return openCodeSessionPattern.MatchString(id) }

// xdgDir is the XDG base directory, or the default under home. A relative value
// is ignored: a project folder could supply the files behind it.
func xdgDir(env string, fallback ...string) string {
	if d := os.Getenv(env); filepath.IsAbs(d) {
		return d
	}
	h, _ := homeDir()
	return filepath.Join(append([]string{h}, fallback...)...)
}

func defaultOpenCodeDir() string {
	return filepath.Join(xdgDir("XDG_CONFIG_HOME", ".config"), "opencode")
}

func defaultOpenCodeDB() string {
	return filepath.Join(xdgDir("XDG_DATA_HOME", ".local", "share"), "opencode", "opencode.db")
}

// ocPlugin reports whether OpenCode has a tool: dropped into plugins/, which it
// loads by itself, or listed in opencode.json's `plugin` (OpenCode 1) or
// `plugins` (OpenCode 2), where an entry starting with - turns a plugin off.
func ocPlugin(name string) bool {
	on := false
	entries, _ := os.ReadDir(filepath.Join(openCodeDir(), "plugins"))
	for _, e := range entries {
		on = on || strings.HasPrefix(e.Name(), name)
	}
	raw, err := os.ReadFile(filepath.Join(openCodeDir(), "opencode.json"))
	if err != nil {
		return on
	}
	var cfg struct {
		Plugin  json.RawMessage `json:"plugin"`
		Plugins json.RawMessage `json:"plugins"`
	}
	_ = json.Unmarshal(raw, &cfg)
	for _, list := range []json.RawMessage{cfg.Plugin, cfg.Plugins} {
		var items []any
		_ = json.Unmarshal(list, &items)
		for _, item := range items {
			s := fmt.Sprint(item)
			if id, off := strings.CutPrefix(s, "-"); off {
				// OpenCode compares the whole id, which may be a package name.
				if id == "*" || id == name || strings.HasPrefix(id, "@") && strings.HasSuffix(id, "/"+name) {
					on = false
				}
			} else if strings.Contains(s, name) {
				on = true
			}
		}
	}
	return on
}

// RecordCaveSession remembers a session that started in Caveman's full mode.
// OpenCode does not store the system prompt, and Caveman rewrites its flag when
// a session is created, so a session first seen within a minute of its start
// shows the mode it started in; one opened later is never recorded.
func RecordCaveSession(s model.Session) {
	if s.Agent != "opencode" || s.StartedAt == nil || !ValidOpenCodeSession(s.SessionID) {
		return
	}
	if age := time.Since(*s.StartedAt); age >= caveRecordAge || age <= -caveRecordAge {
		return
	}
	dir, err := inputDir()
	if err != nil || os.MkdirAll(filepath.Join(dir, caveRecordDir), 0o700) != nil {
		return
	}
	seen, err := os.OpenFile(filepath.Join(dir, prefixCaveSeen+s.SessionID), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return // seen before
	}
	_ = seen.Close()
	raw, err := readFlagIn(openCodeDir(), ".caveman-active")
	if err != nil || strings.TrimSpace(raw) != "full" {
		return
	}
	if f, err := os.OpenFile(filepath.Join(dir, caveRecordDir, s.SessionID), os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		_ = f.Close()
	}
}

// caveSessions lists the recorded sessions: this tool's records plus the log of
// the plugin it replaces, which is read but never written.
func caveSessions() ([]string, error) {
	var ids []string
	raw, err := os.ReadFile(oldCaveLogPath())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	ids = append(ids, strings.Split(string(raw), "\n")...)
	dir, err := inputDir()
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(filepath.Join(dir, caveRecordDir))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	for _, e := range entries {
		ids = append(ids, e.Name())
	}
	seen := map[string]bool{}
	valid := []string{}
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if ValidOpenCodeSession(id) && !seen[id] {
			seen[id] = true
			valid = append(valid, id)
		}
	}
	return valid, nil
}

// computeCaveTotalOC sums output and reasoning of the recorded sessions and
// their subagents from opencode.db. The ids go in as one bound parameter.
func computeCaveTotalOC(ctx context.Context) ([]byte, error) {
	ids, err := caveSessions()
	if err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return []byte("0"), nil
	}
	list, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	db, err := OpenReadOnly(openCodeDB())
	if err != nil {
		return nil, err
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	from, err := caveSource(ctx, db)
	if err != nil {
		return nil, err
	}
	var total int64
	err = db.QueryRowContext(ctx, `
		select coalesce(sum(tokens_output + tokens_reasoning), 0) from (`+from+`)
		where id in (select value from json_each(?1)) or parent_id in (select value from json_each(?1))`,
		string(list)).Scan(&total)
	if err != nil {
		return nil, err
	}
	return []byte(strconv.FormatInt(total, 10)), nil
}

// caveSource selects every session once. OpenCode 2 keeps its sessions in
// session_v2 and leaves the ones it copied from OpenCode 1 in session.
func caveSource(ctx context.Context, db *sql.DB) (string, error) {
	var v1, v2 bool
	err := db.QueryRowContext(ctx, `
		select coalesce(max(name = 'session'), 0), coalesce(max(name = 'session_v2'), 0)
		from sqlite_master where type = 'table'`).Scan(&v1, &v2)
	const columns = `select id, parent_id, tokens_output, tokens_reasoning from `
	switch {
	case err != nil:
		return "", err
	case v1 && v2:
		return columns + `session_v2 union all ` + columns + `session where id not in (select id from session_v2)`, nil
	case v2:
		return columns + `session_v2`, nil
	case v1:
		return columns + `session`, nil
	}
	return "", errors.New("opencode: no session table")
}

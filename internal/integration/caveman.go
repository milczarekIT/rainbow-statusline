package integration

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/milczarekIT/rainbow-statusline/internal/format"
	"github.com/milczarekIT/rainbow-statusline/internal/model"
	"github.com/milczarekIT/rainbow-statusline/internal/render"
)

const (
	cavemanPlugin = "caveman@caveman"
	cavemanColour = "38;5;172"
	keyCaveTotal  = "cave-total"
	caveIndexName = "cave-files.tsv"
)

// cavemanFullBanner is what Caveman injects at the start of a session in full mode.
var cavemanFullBanner = []byte("CAVEMAN MODE ACTIVE — level: full")

// statFile is replaced in tests.
var statFile = os.Stat

type caveman struct{}

func (caveman) ID() string { return "caveman" }

func (caveman) Detected() bool { return pluginActive(cavemanPlugin) || cavemanProxyActive() }

// Badge covers both forms of Caveman, which can run together. The plugin's
// figures estimate output saved; the proxy's total is Caveman's own count of
// input saved, so it has no "~" and the two are never added up.
func (c caveman) Badge(s model.Session) (render.Badge, bool) {
	b, ok := c.pluginBadge(s)
	if s.Agent != "claude" || !cavemanProxyActive() {
		return b, ok
	}
	saved, before, hit := cachedPair(caveProxyKey(), ageTotal)
	label := "proxy t: "
	if !ok {
		b = render.Badge{Name: "CAVEMAN", Lines: []render.Segment{{Text: "[CAVEMAN]", FG: cavemanColour}}}
		label = "t: "
	}
	b.Lines = append(b.Lines, render.Segment{Text: " (" + label + savedText(saved, before, hit, 2) + ")", FG: cavemanColour})
	return b, true
}

// pluginBadge is the plugin's own ([CAVEMAN], [CAVEMAN:MODE]); in full mode it adds
// "(c: ~saved | t: ~saved)", estimated as output tokens × 0.65/0.35 (Caveman's
// benchmark ratio). Both numbers are estimates, so both carry "~".
func (caveman) pluginBadge(s model.Session) (render.Badge, bool) {
	installed, dir, totalKey := func() bool { return pluginActive(cavemanPlugin) }, claudeDir(), keyCaveTotal
	if s.Agent == "opencode" {
		installed, dir, totalKey = func() bool { return ocPlugin("caveman") }, openCodeDir(), keyCaveTotalOC
	}
	if !installed() {
		return render.Badge{}, false
	}
	raw, err := readFlagIn(dir, ".caveman-active")
	if err != nil {
		return render.Badge{}, false
	}
	mode := strings.ToLower(strings.TrimSpace(raw))
	if mode == "off" || !modePattern.MatchString(mode) {
		return render.Badge{}, false
	}
	label := "[CAVEMAN]"
	if mode != "full" {
		label = "[CAVEMAN:" + strings.ToUpper(mode) + "]"
	}
	segs := []render.Segment{{Text: label, FG: cavemanColour}}
	if strings.TrimSpace(raw) == "full" {
		var session int64
		if s.OutTokens != nil {
			session = *s.OutTokens
		}
		total := cachedCaveTotal(totalKey)
		c := cavemanSaved(session)
		segs = append(segs, render.Segment{Text: " "},
			render.Segment{Text: "(c: " + c + " | t: " + totalOrDash(c, cavemanSaved(total), session, total) + ")", FG: cavemanColour})
	}
	return render.Badge{Name: "CAVEMAN", Lines: segs}, true
}

// cavemanSaved turns output tokens into the estimated tokens saved, or a dash
// when there is no output or the estimate is above the ceiling.
func cavemanSaved(out int64) string {
	if out <= 0 || out > format.MaxTokens { // the bound keeps the float within int64
		return format.Dash
	}
	saved := format.Tokens(int64(float64(out) * 0.65 / 0.35))
	if saved == format.Dash {
		return saved
	}
	return "~" + saved
}

func cachedCaveTotal(key string) int64 {
	v, ok := cacheGet(key, ageTotal)
	if !ok {
		return 0
	}
	n, err := strconv.ParseInt(strings.TrimSpace(string(v)), 10, 64)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// computeCaveTotal sums the output tokens of every session that started in
// Caveman's full mode (main transcript and subagents). Each transcript's sum is
// kept in an index keyed by its mtime, so only changed files are read again.
func computeCaveTotal(ctx context.Context) ([]byte, error) {
	idxPath, err := caveIndexPath()
	if err != nil {
		return nil, err
	}
	old := readCaveIndex(idxPath)
	files, err := filepath.Glob(filepath.Join(globEscape(filepath.Join(claudeDir(), "projects")), "*", "*.jsonl"))
	if err != nil {
		return nil, err
	}
	total, fresh, err := sumCaveFiles(ctx, files, old)
	// Even a cut-off run keeps what it learned, so the next one resumes; a cold
	// index over thousands of transcripts takes longer than one refresh may.
	if werr := writeCaveIndex(idxPath, fresh); err == nil {
		err = werr
	}
	if err != nil {
		return nil, err
	}
	return []byte(strconv.FormatInt(total, 10)), nil
}

// sumCaveFiles returns the total and the index to store. When it stops early,
// files it did not reach keep their old entries.
func sumCaveFiles(ctx context.Context, files []string, old map[string]caveEntry) (int64, map[string]caveEntry, error) {
	var total int64
	fresh := map[string]caveEntry{}
	for i, f := range files {
		if err := ctx.Err(); err != nil {
			return 0, withUnvisited(fresh, files[i:], old), err
		}
		info, err := statFile(f)
		if errors.Is(err, fs.ErrNotExist) {
			continue // gone since the listing
		}
		if err != nil {
			return 0, withUnvisited(fresh, files[i:], old), err // skipping it would undercount
		}
		if !info.Mode().IsRegular() {
			continue
		}
		mtime := info.ModTime().UnixNano()
		e, hit := old[f]
		if !hit || e.mtime != mtime {
			sum, err := caveSessionSum(ctx, f)
			if err != nil {
				// An unreadable file would undercount the total.
				return 0, withUnvisited(fresh, files[i:], old), err
			}
			e = caveEntry{mtime, sum}
		}
		fresh[f] = e
		total += e.sum
	}
	return total, fresh, nil
}

func withUnvisited(fresh map[string]caveEntry, rest []string, old map[string]caveEntry) map[string]caveEntry {
	for _, f := range rest {
		if e, ok := old[f]; ok {
			fresh[f] = e
		}
	}
	return fresh
}

type caveEntry struct{ mtime, sum int64 }

func caveIndexPath() (string, error) {
	dir, err := inputDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, caveIndexName), nil
}

// globEscape makes a literal folder safe inside a filepath.Glob pattern.
func globEscape(p string) string {
	if filepath.Separator == '\\' { // `\` is the separator, not an escape, on Windows
		return p
	}
	return strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`).Replace(p)
}

func readCaveIndex(path string) map[string]caveEntry {
	idx := map[string]caveEntry{}
	raw, err := os.ReadFile(path)
	if err != nil {
		return idx
	}
	for _, line := range strings.Split(string(raw), "\n") {
		f := strings.Split(line, "\t")
		if len(f) != 3 {
			continue
		}
		m, err1 := strconv.ParseInt(f[1], 10, 64)
		s, err2 := strconv.ParseInt(f[2], 10, 64)
		if err1 != nil || err2 != nil || s < 0 {
			continue
		}
		idx[f[0]] = caveEntry{m, s}
	}
	return idx
}

// writeCaveIndex replaces the index atomically; a path with a tab or newline
// cannot be stored in it and is simply read again next time.
func writeCaveIndex(path string, idx map[string]caveEntry) error {
	var b strings.Builder
	for p, e := range idx {
		if strings.ContainsAny(p, "\t\n") {
			continue
		}
		b.WriteString(p + "\t" + strconv.FormatInt(e.mtime, 10) + "\t" + strconv.FormatInt(e.sum, 10) + "\n")
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, caveIndexName+".tmp*")
	if err != nil {
		return err
	}
	_, werr := tmp.WriteString(b.String())
	cerr := tmp.Close()
	if werr != nil || cerr != nil || os.Chmod(tmp.Name(), 0o600) != nil || os.Rename(tmp.Name(), path) != nil {
		_ = os.Remove(tmp.Name())
		return errors.Join(werr, cerr, errors.New("caveman: index not written"))
	}
	return nil
}

// caveSessionSum is the output of one session if it started in full mode, else 0.
func caveSessionSum(ctx context.Context, path string) (int64, error) {
	full, err := startedInFull(ctx, path)
	if err != nil || !full {
		return 0, err
	}
	files := []string{path}
	subDir := filepath.Join(strings.TrimSuffix(path, ".jsonl"), "subagents")
	entries, err := os.ReadDir(subDir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return 0, err
	}
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".jsonl") {
			files = append(files, filepath.Join(subDir, e.Name()))
		}
	}
	byID := map[string]int64{}
	var saved, work int64 // claude-mem's numbers, not used here
	for _, f := range files {
		if err := scanTranscript(ctx, f, byID, &saved, &work); err != nil {
			return 0, err
		}
	}
	var out int64
	for _, n := range byID {
		out += n
	}
	return out, nil
}

// startedInFull looks for Caveman's full-mode banner in the main transcript.
func startedInFull(ctx context.Context, path string) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 1<<20)
	for {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		line, err := r.ReadBytes('\n')
		if bytes.Contains(line, cavemanFullBanner) {
			return true, nil
		}
		if err == io.EOF {
			return false, nil
		}
		if err != nil {
			return false, err
		}
	}
}

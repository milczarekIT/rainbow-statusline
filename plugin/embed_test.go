package plugin

import (
	"strings"
	"testing"
)

func TestOpenCodeFilesHoldThePlugin(t *testing.T) {
	src, err := OpenCodeFiles.ReadFile("opencode/tui.tsx")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"RAINBOW_STATUSLINE_BIN", `const INSTALLED_BIN = ""`, "windowsHide: true", `"--format", "json"`, "app_bottom", "setup", `append: "app"`, "totals: sessionID && ", "box?.width || context.renderer.width", "flexShrink={0}", "collect().sessionID !== payload.sessionID", "tokens: m.tokens, completed", `"default"`, "isAbsolute(", "cwd: homedir()", `includes("rtk")`, `typeof s.text === "string"`} {
		if !strings.Contains(string(src), want) {
			t.Errorf("missing %q", want)
		}
	}
}

// OpenCode 1 and 2 ship different plugin packages, so a value imported from
// either would keep the other from loading the file.
func TestOpenCodePluginImportsOnlyTypesFromOpenCode(t *testing.T) {
	src, err := OpenCodeFiles.ReadFile("opencode/tui.tsx")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(src), "\n") {
		if strings.Contains(line, `from "@opencode`) && !strings.HasPrefix(line, "import type ") {
			t.Errorf("not a type import: %s", line)
		}
	}
}

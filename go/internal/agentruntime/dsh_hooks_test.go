package agentruntime

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestPlanDshMountsWorkerGuardHooks(t *testing.T) {
	t.Setenv("DSH_BIN", "/opt/dsh")
	home := t.TempDir()
	settings := filepath.Join(home, "settings.json")
	hooksJSON := `{"hooks":{"PreToolUse":[{"matcher":"Edit|Write","hooks":[{"type":"command",` +
		`"command":"sh /live/factory/roles/hooks/worker-guard --role coder","timeout":120,"onFailure":"block"}]}]}}`
	if err := os.WriteFile(settings, []byte(hooksJSON), 0o666); err != nil {
		t.Fatal(err)
	}
	ctx := SpawnContext{Role: "coder", Name: "c1", Cwd: "/w", Model: "deepseek-chat",
		RolePrompt: "role prompt\n", Kickoff: "do the task", Home: home, SettingsPath: settings,
		NewUUID: func() string { return "U" }}
	p, err := PlanSpawn("dsh", ctx)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(p.Argv, " ")
	patchPath := filepath.Join(home, "run", "dsh-hooks-coder.patch.yml")
	if !strings.Contains(joined, "--patch "+patchPath) {
		t.Fatalf("--patch missing: %v", p.Argv)
	}
	// --patch sits before the task and before the trailing positional argument.
	if p.Argv[len(p.Argv)-1] != "role prompt"+rolePromptMarker+"do the task" {
		t.Fatalf("task moved: %q", p.Argv[len(p.Argv)-1])
	}
	hooksFile := filepath.Join(home, "run", "dsh-hooks-coder.json")
	b, err := os.ReadFile(hooksFile)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "dsh-guard-adapter.py") || !strings.Contains(string(b), "--role coder") {
		t.Fatalf("hooks file lost the guard command: %s", b)
	}
	// the bridge compares literal matchers exactly and dsh's tools are lower-case: Edit|Write must become edit|write
	if !strings.Contains(string(b), `"matcher": "edit|write"`) || strings.Contains(string(b), `"matcher": "Edit|Write"`) {
		t.Fatalf("hooks file kept a Claude tool name: %s", b)
	}
	patch, err := os.ReadFile(patchPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"insert:", "@deepseek-ai/dsh-hooks-claude-code", "configPath: '" + hooksFile + "'"} {
		if !strings.Contains(string(patch), want) {
			t.Errorf("patch lacks %q:\n%s", want, patch)
		}
	}
}

const rolePromptMarker = "\n----- role prompt (run/<name>.prompt.md) -----\n"

func TestPlanDshWithoutHooksKeyMountsNoPatch(t *testing.T) {
	t.Setenv("DSH_BIN", "/opt/dsh")
	home := t.TempDir()
	ctx := SpawnContext{Role: "coder", Name: "c1", Cwd: "/w", Kickoff: "do the task", Home: home,
		NewUUID: func() string { return "U" }}
	p, err := PlanSpawn("dsh", ctx)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.Join(p.Argv, " "), "--patch") {
		t.Fatalf("no hooks key must mount no patch: %v", p.Argv)
	}
	if _, err := os.Stat(filepath.Join(home, "run", "dsh-hooks-coder.patch.yml")); !os.IsNotExist(err) {
		t.Fatalf("a patch file was written without hooks: %v", err)
	}
}

func TestPlanDshAddsEditDenyGroup(t *testing.T) {
	t.Setenv("DSH_BIN", "/opt/dsh")
	home := t.TempDir()
	settings := filepath.Join(home, "director.json")
	cfg := `{"permissions":{"deny":["Edit"]},` +
		`"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command",` +
		`"command":"sh /live/factory/roles/hooks/worker-guard --hq","timeout":120,"onFailure":"block"}]}]}}`
	if err := os.WriteFile(settings, []byte(cfg), 0o666); err != nil {
		t.Fatal(err)
	}
	ctx := SpawnContext{Role: "director", Name: "d1", Cwd: "/w", Kickoff: "do the task", Home: home,
		SettingsPath: settings, NewUUID: func() string { return "U" }}
	if _, err := PlanSpawn("dsh", ctx); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(home, "run", "dsh-hooks-director.json"))
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for _, want := range []string{`"matcher": "edit|write|multiedit|notebookedit"`, "--hq", "--settings"} {
		if !strings.Contains(s, want) {
			t.Fatalf("hooks file lacks %q:\n%s", want, s)
		}
	}
	if strings.Count(s, "dsh-guard-adapter.py") != 2 {
		t.Fatalf("want the Bash and Edit adapter commands:\n%s", s)
	}
}

func TestPlanDshDoesNotDuplicateAnEditGroup(t *testing.T) {
	t.Setenv("DSH_BIN", "/opt/dsh")
	home := t.TempDir()
	settings := filepath.Join(home, "coder.json")
	cfg := `{"permissions":{"deny":["Edit(/live/**)"]},` +
		`"hooks":{"PreToolUse":[{"matcher":"Edit|Write","hooks":[{"type":"command",` +
		`"command":"sh /live/factory/roles/hooks/worker-guard --role coder","timeout":120,"onFailure":"block"}]}]}}`
	if err := os.WriteFile(settings, []byte(cfg), 0o666); err != nil {
		t.Fatal(err)
	}
	ctx := SpawnContext{Role: "coder", Name: "c1", Cwd: "/w", Kickoff: "do the task", Home: home,
		SettingsPath: settings, NewUUID: func() string { return "U" }}
	if _, err := PlanSpawn("dsh", ctx); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(home, "run", "dsh-hooks-coder.json"))
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	if got := strings.Count(s, `"matcher": "edit|write"`); got != 1 {
		t.Fatalf("want one existing edit group, got %d:\n%s", got, s)
	}
	if strings.Contains(s, "edit|write|multiedit|notebookedit") {
		t.Fatalf("a duplicate edit group was added:\n%s", s)
	}
	if !strings.Contains(s, "--settings") {
		t.Fatalf("the existing edit command lacks --settings:\n%s", s)
	}
}

func TestInsertPatchPosition(t *testing.T) {
	// --patch is a launcher flag: it must sit before --profile, or dsh passes it to the app.
	base := []string{"dsh", "--profile", "headless", "--json", "--permission-mode", "read-only",
		"--approval-policy", "never", "--session-id", "R", "--add-dir", "/a", "task"}
	got := insertPatch(base, "/p.yml")
	want := []string{"dsh", "--patch", "/p.yml", "--profile", "headless", "--json", "--permission-mode", "read-only",
		"--approval-policy", "never", "--session-id", "R", "--add-dir", "/a", "task"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("argv %v want %v", got, want)
	}
}

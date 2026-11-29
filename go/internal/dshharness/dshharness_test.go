package dshharness

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestBuildHeadlessArgv(t *testing.T) {
	argv, err := BuildHeadlessArgv("/usr/bin/dsh", Args{Task: "run the tests", Role: "coder"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"/usr/bin/dsh", "--profile", "headless", "--json",
		"--permission-mode", "workspace-write", "--approval-policy", "never", "run the tests"}
	if !reflect.DeepEqual(argv, want) {
		t.Fatalf("argv %v want %v", argv, want)
	}
}

func TestBuildHeadlessArgvResumeAndReadOnly(t *testing.T) {
	argv, err := BuildHeadlessArgv("dsh", Args{Task: "judge the diff", Role: "judge",
		Resume: "session-1", AddDirs: []string{"/repo/.git"}})
	if err != nil {
		t.Fatal(err)
	}
	// --session-id adopts a persisted session, so it is present only on resume.
	want := []string{"dsh", "--profile", "headless", "--json",
		"--permission-mode", "read-only", "--approval-policy", "never",
		"--session-id", "session-1", "--add-dir", "/repo/.git", "judge the diff"}
	if !reflect.DeepEqual(argv, want) {
		t.Fatalf("argv %v want %v", argv, want)
	}
}

func TestBuildHeadlessArgvRolePrompt(t *testing.T) {
	argv, err := BuildHeadlessArgv("dsh", Args{Task: "do the task", Role: "coder", RolePrompt: "# Role: coder\n"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"dsh", "--profile", "headless", "--json",
		"--permission-mode", "workspace-write", "--approval-policy", "never",
		"# Role: coder" + RolePromptSeparator + "do the task"}
	if !reflect.DeepEqual(argv, want) {
		t.Fatalf("argv %v want %v", argv, want)
	}
}

func TestBuildHeadlessArgvEmptyRolePromptKeepsTask(t *testing.T) {
	argv, err := BuildHeadlessArgv("dsh", Args{Task: "do the task", Role: "coder", RolePrompt: "  "})
	if err != nil {
		t.Fatal(err)
	}
	if got := argv[len(argv)-1]; got != "do the task" {
		t.Fatalf("task %q want %q", got, "do the task")
	}
}

func TestBuildHeadlessArgvRejectsEmptyTask(t *testing.T) {
	if _, err := BuildHeadlessArgv("dsh", Args{Task: "  ", Role: "coder"}); err == nil {
		t.Fatal("want error for empty task")
	}
}

func TestProfileName(t *testing.T) {
	cases := []struct{ model, effort, want string }{
		{"", "", "headless"},
		{"cline-pass/deepseek-v4.1-flash-1017", "", "dsh-cline-pass-deepseek-v4-1-flash-1017"},
		{"cline-pass/deepseek-v4.1-flash-1017", "high", "dsh-cline-pass-deepseek-v4-1-flash-1017-high"},
		{"deepseek/deepseek-v4-pro", "", "dsh-deepseek-deepseek-v4-pro"},
		{"  vendor/Model:X  ", "", "dsh-vendor-model-x"},
	}
	for _, c := range cases {
		if got := ProfileName(c.model, c.effort); got != c.want {
			t.Errorf("ProfileName(%q,%q) = %q want %q", c.model, c.effort, got, c.want)
		}
	}
}

func TestEnsureProfile(t *testing.T) {
	home := t.TempDir()
	model := "cline-pass/deepseek-v4.1-flash-1017"
	if err := EnsureProfile(ProfileOpts{Home: home, Profile: "dsh-x", Model: model, Effort: "high"}); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(home, "profiles", "dsh-x")
	for _, name := range []string{"package.json", "cordis.yml", "pnpm-workspace.yaml", "cordis.patch.yml"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	patch, err := os.ReadFile(filepath.Join(dir, "cordis.patch.yml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{model, "reasoningEffort: high", "apiKeyEnv: CLINE_API_KEY",
		"api: openai-completions", "https://api.cline.bot/api/v1",
		"reasoningEfforts:", "supportsReasoningEffort: true", "X-Response-Format: openai"} {
		if !strings.Contains(string(patch), want) {
			t.Errorf("patch lacks %q:\n%s", want, patch)
		}
	}
	// The key itself must never reach the profile.
	if strings.Contains(string(patch), "sk_") {
		t.Errorf("patch carries a literal key:\n%s", patch)
	}
}

func TestEnsureProfileSkipsHeadless(t *testing.T) {
	if err := EnsureProfile(ProfileOpts{Profile: "headless"}); err != nil {
		t.Fatal(err)
	}
}

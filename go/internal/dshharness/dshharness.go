// Package dshharness builds the DeepSeek Harness (dsh) headless argv for the factory.
//
// DeepSeek Harness is the third runtime beside Claude Code and Cursor. It does not run in a herdr pane
// (herdr has no "dsh" kind), so the factory starts it through LaunchSubprocess and reads the NDJSON
// run events from the log. The headless app answers one task and exits, which is exactly the shape of
// a factory task session.
package dshharness

import (
	"errors"
	"os"
	"os/exec"
	"sort"
	"strings"
)

// DshRoles lists every factory role that may use DeepSeek Harness. The skilleval evaluator stays on Claude,
// the same rule as the Cursor runtime.
var DshRoles = map[string]bool{
	"boss": true, "director": true, "lead": true, "pm": true, "coder": true, "qa": true, "reviewer": true,
	"judge": true, "cleaner": true, "staff-engineer": true, "scout": true,
}

// ReadOnlyRoles run with the read-only preset: they inspect the tree and must never edit it.
var ReadOnlyRoles = map[string]bool{"judge": true, "reviewer": true, "evaluator": true}

// SortedRoles is sorted(DshRoles).
func SortedRoles() []string {
	out := make([]string, 0, len(DshRoles))
	for r := range DshRoles {
		out = append(out, r)
	}
	sort.Strings(out)
	return out
}

// FindDshBinary is $DSH_BIN, else "dsh" on PATH, else "".
func FindDshBinary() string {
	if p := strings.TrimSpace(os.Getenv("DSH_BIN")); p != "" {
		return p
	}
	if p, err := exec.LookPath("dsh"); err == nil {
		return p
	}
	return ""
}

// PermissionMode is the dsh permission preset of one role.
func PermissionMode(role string) string {
	if ReadOnlyRoles[role] {
		return "read-only"
	}
	return "workspace-write"
}

// Args is the input of BuildHeadlessArgv.
type Args struct {
	Task    string
	Role    string
	Profile string   // "" = headless
	Resume  string   // non-empty = adopt this persisted session
	AddDirs []string // extra writable roots under workspace-write
}

// BuildHeadlessArgv is the argv (binary first) of one headless run.
//
// --session-id adopts an existing persisted Session and an unknown id is an error, so it is passed only on resume.
// The approval policy is always "never": a factory agent cannot answer an interactive prompt.
func BuildHeadlessArgv(bin string, a Args) ([]string, error) {
	if strings.TrimSpace(bin) == "" {
		return nil, errors.New("dsh: empty binary")
	}
	if strings.TrimSpace(a.Task) == "" {
		return nil, errors.New("dsh: empty task")
	}
	profile := a.Profile
	if profile == "" {
		profile = "headless"
	}
	argv := []string{bin, "--profile", profile, "--json",
		"--permission-mode", PermissionMode(a.Role), "--approval-policy", "never"}
	if a.Resume != "" {
		argv = append(argv, "--session-id", a.Resume)
	}
	for _, d := range a.AddDirs {
		argv = append(argv, "--add-dir", d)
	}
	return append(argv, a.Task), nil
}

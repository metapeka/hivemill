// Package dshharness builds the DeepSeek Harness (dsh) headless argv for the factory.
//
// DeepSeek Harness is the third runtime beside Claude Code and Cursor. It does not run in a herdr pane
// (herdr has no "dsh" kind), so the factory starts it through LaunchSubprocess and reads the NDJSON
// run events from the log. The headless app answers one task and exits, which is exactly the shape of
// a factory task session.
package dshharness

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// Defaults of the DeepSeek Harness provider used by this fork. Every value can be overridden by the matching
// DSH_PROVIDER_* variable, so a non-Cline gateway needs no code change.
const (
	DefaultProviderID = "cline"
	DefaultKeyEnvVar  = "CLINE_API_KEY"
	DefaultAPI        = "openai-completions"
	DefaultBaseURL    = "https://api.cline.bot/api/v1"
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

// Home is $DSH_HOME, else ~/.dsh: the directory that holds the profiles.
func Home() string {
	if h := strings.TrimSpace(os.Getenv("DSH_HOME")); h != "" {
		return h
	}
	if u, err := os.UserHomeDir(); err == nil {
		return filepath.Join(u, ".dsh")
	}
	return ""
}

func envOr(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

// ProfileName maps a provider-qualified model id and an optional reasoning effort to a profile name, so one
// model+effort pair is one profile. Claude model ids carry no "/", and the caller only asks for a name on ids that do.
func ProfileName(model, effort string) string {
	m := strings.TrimSpace(model)
	if m == "" {
		return "headless"
	}
	name := "dsh-" + slug(m)
	if e := strings.TrimSpace(effort); e != "" {
		name += "-" + slug(e)
	}
	return name
}

// slug lowercases s and turns every run of other characters into one dash.
func slug(s string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			dash = false
			continue
		}
		if !dash {
			b.WriteByte('-')
			dash = true
		}
	}
	return strings.TrimRight(b.String(), "-")
}

// ProfileOpts is one generated profile: one provider, one model, an optional reasoning effort.
type ProfileOpts struct {
	Home       string
	Profile    string
	ProviderID string
	KeyEnvVar  string
	API        string
	BaseURL    string
	Model      string
	Effort     string
}

// EnsureProfile writes $DSH_HOME/profiles/<profile>/{package.json,cordis.yml,pnpm-workspace.yaml,cordis.patch.yml},
// so `dsh --profile <profile>` runs exactly that model. An existing profile is rewritten in place.
func EnsureProfile(o ProfileOpts) error {
	if o.Profile == "" || o.Profile == "headless" {
		return nil // the shipped template already exists
	}
	if strings.TrimSpace(o.Home) == "" {
		return errors.New("dsh: cannot resolve DSH home (set DSH_HOME)")
	}
	if strings.TrimSpace(o.Model) == "" {
		return errors.New("dsh: empty model for profile " + o.Profile)
	}
	if o.ProviderID == "" {
		o.ProviderID = DefaultProviderID
	}
	if o.KeyEnvVar == "" {
		o.KeyEnvVar = DefaultKeyEnvVar
	}
	if o.API == "" {
		o.API = DefaultAPI
	}
	if o.BaseURL == "" {
		o.BaseURL = DefaultBaseURL
	}
	dir := filepath.Join(o.Home, "profiles", o.Profile)
	if err := os.MkdirAll(dir, 0o777); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	files := map[string]string{
		"package.json": fmt.Sprintf(`{
  "name": "dsh-profile-%s",
  "private": true,
  "dependencies": {},
  "dsh": {
    "profile": {
      "bundles": [
        "@deepseek-ai/dsh-base",
        "@deepseek-ai/dsh-headless"
      ]
    }
  }
}
`, o.Profile),
		"cordis.yml":          "# dsh profile root — an empty entry list; the tree is composed from bundles and cordis.patch.yml.\n[]\n",
		"pnpm-workspace.yaml": "packages:\n  - .\n\nnodeLinker: hoisted\nautoInstallPeers: false\n",
		"cordis.patch.yml":    profilePatch(o),
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o666); err != nil {
			return fmt.Errorf("write %s: %w", name, err)
		}
	}
	return nil
}

// profilePatch is the patch layer of a generated profile.
func profilePatch(o ProfileOpts) string {
	var b strings.Builder
	b.WriteString("# Generated by hivemill: one model per profile, so the factory can route a model per role.\n")
	b.WriteString("# The key is not stored here: it comes from " + o.KeyEnvVar + " in the launching environment.\n")
	b.WriteString("- id: llm-pi-ai\n  config:\n    providers:\n")
	b.WriteString("      " + o.ProviderID + ":\n")
	b.WriteString("        apiKeyEnv: " + o.KeyEnvVar + "\n")
	b.WriteString("        api: " + o.API + "\n")
	b.WriteString("        baseURL: \"" + o.BaseURL + "\"\n")
	// Cline (and other Cline-compatible gateways) nest a non-streaming completion under "data"
	// unless this header asks for the plain OpenAI shape.
	b.WriteString("        headers:\n          X-Response-Format: openai\n")
	b.WriteString("        models:\n          - id: " + o.Model + "\n")
	b.WriteString("            reasoningEfforts:\n              off:\n              low: low\n              medium: medium\n              high: high\n")
	b.WriteString("            compat:\n              supportsReasoningEffort: true\n\n")
	b.WriteString("- id: agent-default-model\n  config:\n")
	b.WriteString("    provider: " + o.ProviderID + "\n")
	b.WriteString("    model: " + o.Model + "\n")
	if e := strings.TrimSpace(o.Effort); e != "" {
		b.WriteString("    reasoningEffort: " + e + "\n")
	}
	return b.String()
}

// ProviderOptsFromEnv resolves the provider knobs from DSH_PROVIDER_* with the Cline defaults.
func ProviderOptsFromEnv() (id, apiKeyEnv, api, baseURL string) {
	return envOr("DSH_PROVIDER_ID", DefaultProviderID),
		envOr("DSH_PROVIDER_API_KEY_ENV", DefaultKeyEnvVar),
		envOr("DSH_PROVIDER_API", DefaultAPI),
		envOr("DSH_PROVIDER_BASE_URL", DefaultBaseURL)
}

// RolePromptSeparator marks the boundary between the role prompt text and the kickoff task. dsh has no
// --append-system-prompt-file, so the text of run/<name>.prompt.md is prepended to the task; the marker is the
// same one the claude prompt goldens use (tests/test_cursor_workspace.py GOLDEN_SPLIT).
const RolePromptSeparator = "\n----- role prompt (run/<name>.prompt.md) -----\n"

// Args is the input of BuildHeadlessArgv.
type Args struct {
	Task    string
	Role    string
	Profile string   // "" = headless
	Resume  string   // non-empty = adopt this persisted session
	AddDirs []string // extra writable roots under workspace-write
	// RolePrompt is the text of run/<name>.prompt.md. dsh cannot read that file itself, so the text is
	// prepended to the task. Empty keeps the plain task.
	RolePrompt string
	// Hooks is the `hooks` key of roles/settings/<role>.json.in. dsh has no --settings, so the guard hooks
	// reach it only through the dsh-hooks-claude-code bridge; nil or empty mounts nothing.
	Hooks map[string]any
}

// dshToolMatcher lowercases a Claude tool matcher. The bridge compares literal matchers exactly and dsh names its
// tools bash/edit/write/read/grep, so an untranslated "Bash" never selects "bash" and the guard is never called.
func dshToolMatcher(m string) string {
	parts := strings.Split(m, "|")
	for i, p := range parts {
		parts[i] = strings.ToLower(p)
	}
	return strings.Join(parts, "|")
}

// dshGuardCmd rewrites a role-settings guard command to the dsh adapter: dsh sends lower-case tool names and
// worker-guard returns 0 for any tool_name but "Bash", so the payload must be renamed first. The adapter sits next to
// the guard the settings already name, so the path follows the live home.
var dshGuardCmd = regexp.MustCompile(`(?:sh|python3)\s+(\S*/roles/hooks/)worker-guard(?:\.py)?`)

var shellSafe = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`)

func shellQuote(s string) string {
	if shellSafe.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func dshGuardCommand(cmd, settingsPath string) string {
	out := dshGuardCmd.ReplaceAllString(cmd, "python3 ${1}dsh-guard-adapter.py")
	if out != cmd && settingsPath != "" {
		out += " --settings " + shellQuote(settingsPath)
	}
	return out
}

// dshHasEditDeny reports whether the rendered role settings carry an Edit(...) deny rule.
func dshHasEditDeny(settingsPath string) bool {
	if settingsPath == "" {
		return false
	}
	b, err := os.ReadFile(settingsPath)
	if err != nil {
		return false
	}
	var s struct {
		Permissions struct {
			Deny []string `json:"deny"`
		} `json:"permissions"`
	}
	if json.Unmarshal(b, &s) != nil {
		return false
	}
	for _, r := range s.Permissions.Deny {
		if r == "Edit" || (strings.HasPrefix(r, "Edit(") && strings.HasSuffix(r, ")")) {
			return true
		}
	}
	return false
}

func dshEditMatcher(g map[string]any) bool {
	m, ok := g["matcher"].(string)
	if !ok {
		return false
	}
	for _, p := range strings.Split(m, "|") {
		if p == "edit" || p == "write" {
			return true
		}
	}
	return false
}

// dshHooks copies a role's hooks with dsh tool names in the PreToolUse/PostToolUse matchers and the guard adapter in
// every command; other events keep theirs (a SessionStart matcher is a session source, not a tool). The rendered
// settings path lets the adapter enforce the Edit(...) deny rules dsh has no Claude permissions layer for; a role
// whose settings gate edits only in permissions.deny gets an Edit/Write group too.
func dshHooks(hooks map[string]any, settingsPath, role string) map[string]any {
	out := make(map[string]any, len(hooks))
	firstCmd := ""
	for event, v := range hooks {
		if event != "PreToolUse" && event != "PostToolUse" {
			out[event] = v
			continue
		}
		groups, ok := v.([]any)
		if !ok {
			out[event] = v
			continue
		}
		copied := make([]any, 0, len(groups))
		for _, g := range groups {
			gm, ok := g.(map[string]any)
			if !ok {
				copied = append(copied, g)
				continue
			}
			cp := make(map[string]any, len(gm))
			for k, vv := range gm {
				cp[k] = vv
			}
			if m, ok := gm["matcher"].(string); ok {
				cp["matcher"] = dshToolMatcher(m)
			}
			if hs, ok := gm["hooks"].([]any); ok {
				nh := make([]any, 0, len(hs))
				for _, h := range hs {
					hm, ok := h.(map[string]any)
					if !ok {
						nh = append(nh, h)
						continue
					}
					if cmd, ok := hm["command"].(string); ok {
						h2 := make(map[string]any, len(hm))
						for k, vv := range hm {
							h2[k] = vv
						}
						newCmd := dshGuardCommand(cmd, settingsPath)
						h2["command"] = newCmd
						if event == "PreToolUse" && firstCmd == "" && newCmd != cmd {
							firstCmd = newCmd
						}
						nh = append(nh, h2)
						continue
					}
					nh = append(nh, h)
				}
				cp["hooks"] = nh
			}
			copied = append(copied, cp)
		}
		out[event] = copied
	}
	if dshHasEditDeny(settingsPath) {
		pre, _ := out["PreToolUse"].([]any)
		has := false
		for _, g := range pre {
			if gm, ok := g.(map[string]any); ok && dshEditMatcher(gm) {
				has = true
				break
			}
		}
		if !has {
			cmd := firstCmd
			if cmd == "" && settingsPath != "" {
				live := filepath.Dir(filepath.Dir(filepath.Dir(settingsPath)))
				cmd = "python3 " + shellQuote(filepath.Join(live, "roles", "hooks", "dsh-guard-adapter.py"))
				if role != "" {
					cmd += " --role " + shellQuote(role)
				}
				cmd += " --settings " + shellQuote(settingsPath)
			}
			if cmd != "" {
				pre = append(pre, map[string]any{
					"matcher": "edit|write|multiedit|notebookedit",
					"hooks": []any{map[string]any{
						"type": "command", "command": cmd, "timeout": 120, "onFailure": "block",
					}},
				})
				out["PreToolUse"] = pre
			}
		}
	}
	return out
}

// WriteHooksPatch writes the per-role hooks config and the --patch overlay that mounts the Claude Code hooks
// bridge on it. The bridge reads one configPath per process and each guard command carries its own --role, so
// the file is per role. The rendered settings path lets the adapter enforce Edit(...) deny rules. Returns the
// patch path; "" when there are no hooks to mount.
func WriteHooksPatch(dir, role string, hooks map[string]any, settingsPath string) (string, error) {
	if len(hooks) == 0 {
		return "", nil
	}
	if err := os.MkdirAll(dir, 0o777); err != nil {
		return "", fmt.Errorf("dsh hooks: %w", err)
	}
	hooksPath := filepath.Join(dir, "dsh-hooks-"+slug(role)+".json")
	body, err := json.MarshalIndent(dshHooks(hooks, settingsPath, role), "", "  ")
	if err != nil {
		return "", fmt.Errorf("dsh hooks: %w", err)
	}
	if err := os.WriteFile(hooksPath, append(body, '\n'), 0o666); err != nil {
		return "", fmt.Errorf("dsh hooks: %w", err)
	}
	patchPath := filepath.Join(dir, "dsh-hooks-"+slug(role)+".patch.yml")
	patch := "# Generated by hivemill: mounts @deepseek-ai/dsh-hooks-claude-code on the role hooks config. " +
		"configPath is read once per process, so the file is per role and --role is baked into each guard command.\n" +
		"- insert:\n" +
		"  - id: worker-guard-hooks\n" +
		"    name: '@deepseek-ai/dsh-hooks-claude-code'\n" +
		"    config:\n" +
		"      configPath: '" + hooksPath + "'\n"
	if err := os.WriteFile(patchPath, []byte(patch), 0o666); err != nil {
		return "", fmt.Errorf("dsh hooks: %w", err)
	}
	return patchPath, nil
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
	task := a.Task
	if p := strings.TrimSpace(a.RolePrompt); p != "" {
		task = p + RolePromptSeparator + task
	}
	argv := []string{bin, "--profile", profile, "--json",
		"--permission-mode", PermissionMode(a.Role), "--approval-policy", "never"}
	if a.Resume != "" {
		argv = append(argv, "--session-id", a.Resume)
	}
	for _, d := range a.AddDirs {
		argv = append(argv, "--add-dir", d)
	}
	return append(argv, task), nil
}

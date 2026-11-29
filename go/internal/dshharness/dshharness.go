// Package dshharness builds the DeepSeek Harness (dsh) headless argv for the factory.
//
// DeepSeek Harness is the third runtime beside Claude Code and Cursor. It does not run in a herdr pane
// (herdr has no "dsh" kind), so the factory starts it through LaunchSubprocess and reads the NDJSON
// run events from the log. The headless app answers one task and exits, which is exactly the shape of
// a factory task session.
package dshharness

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

// Defaults of the DeepSeek Harness provider used by this fork. Every value can be overridden by the matching
// DSH_PROVIDER_* variable, so a non-Cline gateway needs no code change.
const (
	DefaultProviderID = "cline"
	DefaultAPIKeyEnv  = "CLINE_API_KEY"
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
	APIKeyEnv  string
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
	if o.APIKeyEnv == "" {
		o.APIKeyEnv = DefaultAPIKeyEnv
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
	b.WriteString("# The key is not stored here: it comes from " + o.APIKeyEnv + " in the launching environment.\n")
	b.WriteString("- id: llm-pi-ai\n  config:\n    providers:\n")
	b.WriteString("      " + o.ProviderID + ":\n")
	b.WriteString("        apiKeyEnv: " + o.APIKeyEnv + "\n")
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
		envOr("DSH_PROVIDER_API_KEY_ENV", DefaultAPIKeyEnv),
		envOr("DSH_PROVIDER_API", DefaultAPI),
		envOr("DSH_PROVIDER_BASE_URL", DefaultBaseURL)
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

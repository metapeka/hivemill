package guard

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func dshBlocked(t *testing.T, cmd string) {
	t.Helper()
	err := CheckDsh(cmd, "", "", true)
	if err == nil || !strings.Contains(Explain(err), "HQ deny rule") {
		t.Errorf("dsh hq %q: %v", cmd, err)
	}
}

func dshAllowed(t *testing.T, cmd string) {
	t.Helper()
	if err := CheckDsh(cmd, "", "", true); err != nil {
		t.Errorf("dsh hq allow %q: %v", cmd, err)
	}
}

func TestDshHqGitShell(t *testing.T) {
	clearTermsEnv(t)
	for _, cmd := range []string{
		"git commit -m x", "git push origin main", "git merge x", "git rebase main",
		"git reset --hard", "git -C /tmp push", "git -c alias.p=push p",
		"git -c alias.p=commit p", "git --exec-path=/tmp/evil status",
		"git --config-env=alias.p=ENV p", "git send-pack x",
		"git subtree push --prefix x origin main",
	} {
		dshBlocked(t, cmd)
	}
	for _, cmd := range []string{
		"git status", "git log --oneline", "git fetch", "git -c alias.s=status s",
		"git -c alias.s=push status", "git merge-tree a b",
	} {
		dshAllowed(t, cmd)
	}
}

func TestDshHqRmShell(t *testing.T) {
	clearTermsEnv(t)
	dir := t.TempDir()
	live := filepath.Join(dir, "live")
	if err := os.MkdirAll(filepath.Join(live, "run", "settings"), 0o777); err != nil {
		t.Fatal(err)
	}
	worktree := filepath.Join(dir, "worktree")
	if err := os.MkdirAll(worktree, 0o777); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WORKER_GUARD_LIVE_HOME", live)
	for _, cmd := range []string{
		"rm -rf " + live, "rm -rf " + filepath.Join(live, "docs"),
		"cd " + live + " && rm -rf .", "cd " + filepath.Join(live, "docs") + " && rm -rf ..",
	} {
		dshBlocked(t, cmd)
	}
	dshAllowed(t, "rm -rf "+worktree)
}

func TestDshFlagIsRequired(t *testing.T) {
	clearTermsEnv(t)
	if err := Check("git commit -m x", "", "", true); err != nil {
		t.Errorf("hq without dsh must keep git commit allowed: %v", err)
	}
	dir := t.TempDir()
	live := filepath.Join(dir, "live")
	if err := os.MkdirAll(filepath.Join(live, "run"), 0o777); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WORKER_GUARD_LIVE_HOME", live)
	if err := Check("rm -rf "+live, "", "", true); err != nil {
		t.Errorf("hq without dsh must keep rm -rf live allowed: %v", err)
	}
}

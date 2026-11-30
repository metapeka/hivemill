"""dsh runtime: run/<name>.prompt.md reaches the headless argv (dsh has no --append-system-prompt-file)."""
import json
import os
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent.parent))

import scout.agent_runtime as ar

SETTINGS = {"permissions": {"deny": [], "allow": []}}

GUARD_HOOKS = {
    "PreToolUse": [
        {
            "matcher": "Edit|Write|MultiEdit|NotebookEdit",
            "hooks": [
                {
                    "type": "command",
                    "command": "sh /live/factory/roles/hooks/worker-guard --role coder",
                    "timeout": 120,
                    "onFailure": "block",
                }
            ],
        }
    ]
}


def make_ctx(prompt_file=None, prompt_text="# p\n", home=None, settings=None, role="coder", settings_path=None):
    if home is None:
        home = Path("/tmp/home")
    return ar.SpawnContext(
        role=role, name="zz-dsh-coder", cwd=Path("/tmp/zz-dsh-coder"), model="claude-opus-5-5",
        prompt_text=prompt_text, kickoff="do the task", settings_path=settings_path or Path("/tmp/settings.json"),
        settings=settings if settings is not None else SETTINGS, home=home, hooks_dir=Path("/tmp/hooks"),
        plugin_dirs=[], add_dirs=["/tmp/home"], append_prompt_file=prompt_file,
    )


class PlanDshRolePromptTests(unittest.TestCase):
    def setUp(self):
        p = mock.patch.dict(os.environ, {"DSH_BIN": "/usr/bin/dsh"})
        p.start()
        self.addCleanup(p.stop)
        tmp = tempfile.TemporaryDirectory(prefix="zz-dsh-runtime-")
        self.addCleanup(tmp.cleanup)
        self.dir = Path(tmp.name)

    def test_role_prompt_file_is_prepended_to_the_task(self):
        f = self.dir / "zz-dsh-coder.prompt.md"
        f.write_text("# Role: coder\n\nFollow the role rules.\n")
        plan = ar.plan_spawn("dsh", make_ctx(prompt_file=f))
        self.assertEqual(
            plan.argv[-1],
            "# Role: coder\n\nFollow the role rules." + ar.DSH_ROLE_PROMPT_SEPARATOR + "do the task",
        )

    def test_without_prompt_file_the_old_task_shape_is_kept(self):
        plan = ar.plan_spawn("dsh", make_ctx())
        self.assertEqual(plan.argv[-1], "# p\n\ndo the task")

    def test_unreadable_prompt_file_falls_back_to_prompt_text(self):
        plan = ar.plan_spawn("dsh", make_ctx(prompt_file=self.dir / "missing.prompt.md"))
        self.assertEqual(plan.argv[-1], "# p\n\ndo the task")


class PlanDshHooksTests(unittest.TestCase):
    def setUp(self):
        p = mock.patch.dict(os.environ, {"DSH_BIN": "/usr/bin/dsh"})
        p.start()
        self.addCleanup(p.stop)
        tmp = tempfile.TemporaryDirectory(prefix="zz-dsh-hooks-")
        self.addCleanup(tmp.cleanup)
        self.home = Path(tmp.name)

    def test_hooks_key_is_written_per_role_and_mounted_with_patch(self):
        plan = ar.plan_spawn("dsh", make_ctx(home=self.home, settings={"hooks": GUARD_HOOKS}))
        self.assertIn("--patch", plan.argv)
        patch_file = Path(plan.argv[plan.argv.index("--patch") + 1])
        self.assertEqual(patch_file, self.home / "run" / "dsh-hooks-coder.patch.yml")
        # --patch is a launcher flag: after --profile dsh hands it to the app, which fails with unknown option.
        self.assertLess(plan.argv.index("--patch"), plan.argv.index("--profile"))

        hooks_file = self.home / "run" / "dsh-hooks-coder.json"
        written = json.loads(hooks_file.read_text())
        # dsh names its tools lower-case; the bridge compares literal matchers exactly, so Edit|Write -> edit|write
        self.assertEqual(written["PreToolUse"][0]["matcher"], "edit|write|multiedit|notebookedit")
        # worker-guard returns 0 for any tool_name but "Bash", so every command goes through the renaming adapter
        cmd = written["PreToolUse"][0]["hooks"][0]["command"]
        self.assertIn("dsh-guard-adapter.py", cmd)
        self.assertIn("--role coder", cmd)
        self.assertIn("--settings", cmd)
        patch = patch_file.read_text()
        self.assertIn("insert:", patch)
        self.assertIn("'@deepseek-ai/dsh-hooks-claude-code'", patch)
        self.assertIn(f"configPath: '{hooks_file}'", patch)

    def test_no_hooks_key_means_no_patch(self):
        plan = ar.plan_spawn("dsh", make_ctx(home=self.home))
        self.assertNotIn("--patch", plan.argv)
        self.assertFalse((self.home / "run" / "dsh-hooks-coder.patch.yml").exists())

    def test_edit_denies_add_an_edit_group_for_an_hq_role(self):
        settings_file = self.home / "director.json"
        settings = {
            "permissions": {"deny": ["Edit"], "allow": []},
            "hooks": {"PreToolUse": [{"matcher": "Bash", "hooks": [{
                "type": "command", "command": "sh /live/factory/roles/hooks/worker-guard --hq",
                "timeout": 120, "onFailure": "block"}]}]},
        }
        settings_file.write_text(json.dumps(settings))
        ar.plan_spawn("dsh", make_ctx(role="director", home=self.home, settings=settings,
                                      settings_path=settings_file))
        written = json.loads((self.home / "run" / "dsh-hooks-director.json").read_text())
        groups = [g for g in written["PreToolUse"] if "edit" in g["matcher"].split("|")]
        self.assertEqual(len(groups), 1)
        cmd = groups[0]["hooks"][0]["command"]
        self.assertIn("dsh-guard-adapter.py", cmd)
        self.assertIn("--hq", cmd)
        self.assertIn("--settings", cmd)
        self.assertIn(str(settings_file), cmd)

    def test_existing_edit_group_is_not_duplicated_and_gets_the_settings_path(self):
        settings_file = self.home / "coder.json"
        settings = {"permissions": {"deny": [f"Edit({self.home}/**)"], "allow": []}, "hooks": GUARD_HOOKS}
        settings_file.write_text(json.dumps(settings))
        ar.plan_spawn("dsh", make_ctx(home=self.home, settings=settings, settings_path=settings_file))
        written = json.loads((self.home / "run" / "dsh-hooks-coder.json").read_text())
        groups = [g for g in written["PreToolUse"] if "edit" in g["matcher"].split("|")]
        self.assertEqual(len(groups), 1)
        self.assertIn("--settings", groups[0]["hooks"][0]["command"])

    def test_no_edit_deny_adds_no_edit_group(self):
        settings_file = self.home / "coder.json"
        hooks = {"PreToolUse": [{"matcher": "Bash", "hooks": [{
            "type": "command", "command": "sh /live/factory/roles/hooks/worker-guard --role coder",
            "timeout": 120, "onFailure": "block"}]}]}
        settings = {"permissions": {"deny": [], "allow": []}, "hooks": hooks}
        settings_file.write_text(json.dumps(settings))
        ar.plan_spawn("dsh", make_ctx(home=self.home, settings=settings, settings_path=settings_file))
        written = json.loads((self.home / "run" / "dsh-hooks-coder.json").read_text())
        self.assertFalse([g for g in written["PreToolUse"] if "edit" in g["matcher"].split("|")])

    def test_the_generated_patch_mounts_the_bridge_in_dsh(self):
        real = shutil.which("dsh")
        if not real:
            self.skipTest("dsh not on PATH")
        with mock.patch.dict(os.environ, {"DSH_BIN": real}):
            plan = ar.plan_spawn("dsh", make_ctx(home=self.home, settings={"hooks": GUARD_HOOKS}))
        patch_file = plan.argv[plan.argv.index("--patch") + 1]
        env = {**os.environ, "DSH_HOME": str(self.home)}
        r = subprocess.run(
            [real, "--profile", "headless", "--patch", patch_file, "--dump-config"],
            capture_output=True, text=True, timeout=180, env=env,
        )
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertIn("worker-guard-hooks", r.stdout, "the bridge entry must appear in the composed profile tree")


ADAPTER = Path(__file__).resolve().parent.parent / "roles" / "hooks" / "dsh-guard-adapter.py"


class DshGuardAdapterTests(unittest.TestCase):
    """dsh sends tool_name "bash"; worker-guard analyses only "Bash". The adapter renames and keeps the exit contract."""

    def setUp(self):
        tmp = tempfile.TemporaryDirectory(prefix="zz-dsh-adapter-")
        self.addCleanup(tmp.cleanup)
        self.live = Path(tmp.name) / "live"
        (self.live / "run").mkdir(parents=True)

    def run_adapter(self, payload, role="coder", xenv=None, hq=False):
        env = {**os.environ, "WORKER_GUARD_LIVE_HOME": str(self.live),
               "FACTORY_HOME": str(self.live), "FACTORY_AGENT": "zz", "FACTORY_ROLE": role, **(xenv or {})}
        args = [sys.executable, str(ADAPTER), "--role", role]
        if hq:
            args.append("--hq")
        return subprocess.run(args, input=payload, capture_output=True, text=True, env=env, timeout=120)

    def payload(self, tool, inp):
        return json.dumps({"hook_event_name": "PreToolUse", "session_id": "s", "transcript_path": "",
                           "cwd": "/tmp", "tool_name": tool, "tool_input": inp})

    def test_lowercase_bash_write_to_the_live_run_dir_is_blocked(self):
        r = self.run_adapter(self.payload("bash", {"command": f"echo x > {self.live}/run/zz.txt"}))
        self.assertEqual(r.returncode, 2, r.stderr)

    def test_lowercase_edit_to_the_live_db_is_blocked(self):
        r = self.run_adapter(self.payload("edit", {"file_path": f"{self.live}/db/factory.db"}))
        self.assertEqual(r.returncode, 2, r.stderr)

    def test_lowercase_write_to_the_live_db_is_blocked(self):
        r = self.run_adapter(self.payload("write", {"file_path": f"{self.live}/db/factory.db", "content": "x"}))
        self.assertEqual(r.returncode, 2, r.stderr)

    def test_lowercase_write_to_an_ordinary_path_passes(self):
        r = self.run_adapter(self.payload("write", {"file_path": str(self.live.parent / "notes.txt"), "content": "x"}))
        self.assertEqual(r.returncode, 0, r.stderr)

    def test_lowercase_read_of_the_terms_file_is_blocked(self):
        terms = self.live.parent / "terms.txt"
        terms.write_text("secret\n")
        r = self.run_adapter(self.payload("read", {"file_path": str(terms)}),
                             xenv={"SCRUB_TERMS_FILE": str(terms)})
        self.assertEqual(r.returncode, 2, r.stderr)

    def test_lowercase_grep_over_the_terms_dir_is_blocked(self):
        terms = self.live.parent / "terms.txt"
        terms.write_text("secret\n")
        r = self.run_adapter(self.payload("grep", {"pattern": "secret", "path": str(terms.parent)}),
                             xenv={"SCRUB_TERMS_FILE": str(terms)})
        self.assertEqual(r.returncode, 2, r.stderr)

    def test_lowercase_read_and_grep_of_ordinary_paths_pass(self):
        page = self.live.parent / "page.txt"
        page.write_text("hello\n")
        read = self.run_adapter(self.payload("read", {"file_path": str(page)}))
        grep = self.run_adapter(self.payload("grep", {"pattern": "hello", "path": str(page.parent)}))
        self.assertEqual(read.returncode, 0, read.stderr)
        self.assertEqual(grep.returncode, 0, grep.stderr)

    def test_ordinary_command_passes(self):
        r = self.run_adapter(self.payload("bash", {"command": "echo ok"}))
        self.assertEqual(r.returncode, 0, r.stderr)

    def test_unreadable_payload_fails_closed(self):
        r = self.run_adapter("not json")
        self.assertEqual(r.returncode, 2)

    def test_hq_bash_uses_the_dsh_guard(self):
        for cmd, want in (("git commit -m x", 2), ("git push origin main", 2), ("git status", 0)):
            r = self.run_adapter(self.payload("bash", {"command": cmd}), role="director", hq=True)
            self.assertEqual(r.returncode, want, (cmd, r.stderr))
        r = self.run_adapter(self.payload("bash", {"command": "git commit -m x"}), role="director", hq=True)
        self.assertIn("HQ deny rule", r.stderr)

    def test_hq_bash_cannot_remove_the_live_home(self):
        r = self.run_adapter(self.payload("bash", {"command": f"rm -rf {self.live}"}), role="director", hq=True)
        self.assertEqual(r.returncode, 2, r.stderr)
        r = self.run_adapter(self.payload("bash", {"command": f"rm -rf {self.live.parent / 'worktree'}"}),
                             role="director", hq=True)
        self.assertEqual(r.returncode, 0, r.stderr)


class DshGuardAdapterDenyTests(unittest.TestCase):
    """dsh has no Claude permissions layer: the adapter enforces the rendered settings' Edit(...) deny rules."""

    def setUp(self):
        tmp = tempfile.TemporaryDirectory(prefix="zz-dsh-deny-")
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.live = self.root / "live"
        (self.live / "run").mkdir(parents=True)
        (self.live / "docs").mkdir()
        self.worktree = self.root / "worktree"
        self.worktree.mkdir()
        self.settings = self.root / "settings.json"
        self.settings.write_text(json.dumps({"permissions": {"deny": [
            f"Edit({self.live})", f"Edit({self.live}/**)"
        ]}}))

    def run_adapter(self, payload, settings=None, role="coder"):
        args = [sys.executable, str(ADAPTER), "--role", role]
        if settings is not None:
            args += ["--settings", str(settings)]
        env = {**os.environ, "WORKER_GUARD_LIVE_HOME": str(self.live),
               "FACTORY_HOME": str(self.live), "FACTORY_AGENT": "zz", "FACTORY_ROLE": role}
        return subprocess.run(args, input=payload, capture_output=True, text=True, env=env, timeout=120)

    def payload(self, tool, inp, cwd="/tmp"):
        return json.dumps({"hook_event_name": "PreToolUse", "session_id": "s", "transcript_path": "",
                           "cwd": cwd, "tool_name": tool, "tool_input": inp})

    def test_edit_and_write_of_live_paths_are_blocked(self):
        for tool in ("edit", "write"):
            for rel in ("docs/x.md", "db/factory.db", "factory.db", "audit.log", "exports/x.json", "state/x.json"):
                with self.subTest(tool=tool, rel=rel):
                    inp = {"file_path": f"{self.live}/{rel}"}
                    if tool == "write":
                        inp["content"] = "x"
                    else:
                        inp.update(old_string="a", new_string="b")
                    r = self.run_adapter(self.payload(tool, inp), settings=self.settings)
                    self.assertEqual(r.returncode, 2, (tool, rel, r.stderr))

    def test_worktree_path_passes(self):
        r = self.run_adapter(self.payload("edit", {"file_path": str(self.worktree / "x.py"),
                                                   "old_string": "a", "new_string": "b"}),
                             settings=self.settings)
        self.assertEqual(r.returncode, 0, r.stderr)

    def test_relative_path_is_resolved_against_the_payload_cwd(self):
        r = self.run_adapter(self.payload("edit", {"file_path": "live/docs/x.md",
                                                   "old_string": "a", "new_string": "b"}, cwd=str(self.root)),
                             settings=self.settings)
        self.assertEqual(r.returncode, 2, r.stderr)

    def test_symlink_into_live_is_blocked(self):
        (self.worktree / "link").symlink_to(self.live / "docs", target_is_directory=True)
        r = self.run_adapter(self.payload("edit", {"file_path": str(self.worktree / "link" / "x.md"),
                                                   "old_string": "a", "new_string": "b"}),
                             settings=self.settings)
        self.assertEqual(r.returncode, 2, r.stderr)

    def test_exact_and_star_rules(self):
        settings = self.root / "narrow.json"
        settings.write_text(json.dumps({"permissions": {"deny": [
            f"Edit({self.live}/factory.db*)", f"Edit({self.live}/state)"
        ]}}))
        for rel in ("factory.db", "factory.db-wal", "state"):
            with self.subTest(rel=rel):
                r = self.run_adapter(self.payload("edit", {"file_path": f"{self.live}/{rel}",
                                                            "old_string": "a", "new_string": "b"}),
                                     settings=settings)
                self.assertEqual(r.returncode, 2, (rel, r.stderr))
        r = self.run_adapter(self.payload("edit", {"file_path": f"{self.live}/state/x.json",
                                                   "old_string": "a", "new_string": "b"}), settings=settings)
        self.assertEqual(r.returncode, 0, r.stderr)

    def test_bare_edit_denies_every_edit(self):
        settings = self.root / "bare.json"
        settings.write_text(json.dumps({"permissions": {"deny": ["Edit"]}}))
        for tool in ("edit", "write"):
            inp = {"file_path": str(self.worktree / "x.py")}
            if tool == "write":
                inp["content"] = "x"
            else:
                inp.update(old_string="a", new_string="b")
            r = self.run_adapter(self.payload(tool, inp), settings=settings)
            self.assertEqual(r.returncode, 2, (tool, r.stderr))
            self.assertIn("role settings deny Edit/Write", r.stderr)
        bash = self.run_adapter(self.payload("bash", {"command": "echo ok"}), settings=settings)
        self.assertEqual(bash.returncode, 0, bash.stderr)

    def test_bash_still_reaches_worker_guard(self):
        r = self.run_adapter(self.payload("bash", {"command": "echo ok"}), settings=self.settings)
        self.assertEqual(r.returncode, 0, r.stderr)

    def test_missing_settings_fails_closed_for_edit_but_not_bash(self):
        missing = self.root / "missing.json"
        edit = self.run_adapter(self.payload("edit", {"file_path": str(self.worktree / "x.py"),
                                                      "old_string": "a", "new_string": "b"}), settings=missing)
        bash = self.run_adapter(self.payload("bash", {"command": "echo ok"}), settings=missing)
        self.assertEqual(edit.returncode, 2, edit.stderr)
        self.assertEqual(bash.returncode, 0, bash.stderr)


if __name__ == "__main__":
    unittest.main()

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


def make_ctx(prompt_file=None, prompt_text="# p\n", home=None, settings=None):
    if home is None:
        home = Path("/tmp/home")
    return ar.SpawnContext(
        role="coder", name="zz-dsh-coder", cwd=Path("/tmp/zz-dsh-coder"), model="claude-opus-5-5",
        prompt_text=prompt_text, kickoff="do the task", settings_path=Path("/tmp/settings.json"),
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
        self.assertTrue(cmd.endswith("--role coder"), cmd)
        patch = patch_file.read_text()
        self.assertIn("insert:", patch)
        self.assertIn("'@deepseek-ai/dsh-hooks-claude-code'", patch)
        self.assertIn(f"configPath: '{hooks_file}'", patch)

    def test_no_hooks_key_means_no_patch(self):
        plan = ar.plan_spawn("dsh", make_ctx(home=self.home))
        self.assertNotIn("--patch", plan.argv)
        self.assertFalse((self.home / "run" / "dsh-hooks-coder.patch.yml").exists())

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

    def run_adapter(self, payload):
        env = {**os.environ, "WORKER_GUARD_LIVE_HOME": str(self.live),
               "FACTORY_HOME": str(self.live), "FACTORY_AGENT": "zz", "FACTORY_ROLE": "coder"}
        return subprocess.run([sys.executable, str(ADAPTER), "--role", "coder"],
                              input=payload, capture_output=True, text=True, env=env, timeout=120)

    def payload(self, tool, inp):
        return json.dumps({"hook_event_name": "PreToolUse", "session_id": "s", "transcript_path": "",
                           "cwd": "/tmp", "tool_name": tool, "tool_input": inp})

    def test_lowercase_bash_write_to_the_live_run_dir_is_blocked(self):
        r = self.run_adapter(self.payload("bash", {"command": f"echo x > {self.live}/run/zz.txt"}))
        self.assertEqual(r.returncode, 2, r.stderr)

    def test_lowercase_edit_to_the_live_db_is_blocked(self):
        r = self.run_adapter(self.payload("edit", {"file_path": f"{self.live}/db/factory.db"}))
        self.assertEqual(r.returncode, 2, r.stderr)

    def test_ordinary_command_passes(self):
        r = self.run_adapter(self.payload("bash", {"command": "echo ok"}))
        self.assertEqual(r.returncode, 0, r.stderr)

    def test_unreadable_payload_fails_closed(self):
        r = self.run_adapter("not json")
        self.assertEqual(r.returncode, 2)


if __name__ == "__main__":
    unittest.main()

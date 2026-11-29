"""dsh idle: the watchdog reads the headless run log and alerts instead of nudging (there is no pane)."""
import datetime as dt
import json
import os
import shutil
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

ROOT = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(ROOT))
sys.path.insert(0, str(ROOT / "tests"))

from test_util_alerts import AlertCase  # noqa: E402

NOW = "2026-11-29T12:00:00+00:00"
NOW_EPOCH = dt.datetime.fromisoformat(NOW).timestamp()
STARTED = "2026-11-29T10:00:00+00:00"


class DshIdleWatchdogTests(AlertCase):
    def setUp(self):
        super().setUp()
        self.logs = Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, self.logs, True)
        self.env.seed_goal(gid="G-9")
        self.env.seed_task(tid="T-9", goal="G-9", status="coding", pr_url=None)
        self.env.seed_agent("zz-dsh-coder", "coder", "G-9", None, "T-9", started=STARTED)
        self.env.sql("UPDATE agents SET spawn_args=? WHERE name='zz-dsh-coder'", (json.dumps(
            {"runtime": "dsh", "launch": "subprocess", "log": str(self.logs / "zz-dsh-coder.dsh.log")}),))
        self.env.sql("INSERT OR REPLACE INTO config(key,value) VALUES('idle_watchdog','shadow')")
        self.env.sql("INSERT OR REPLACE INTO config(key,value) VALUES('idle_watchdog_min','30')")

    def log(self, age_s):
        p = self.logs / "zz-dsh-coder.dsh.log"
        p.write_text('{"type":"status","phase":"start"}\n', encoding="utf-8")
        t = NOW_EPOCH - age_s
        os.utime(p, (t, t))
        return p

    def watchdog(self):
        with mock.patch.dict(os.environ, {"FACTORY_TEST_NOW": NOW}):
            self.mod.idle_watchdog(self.con, [])

    def steps(self, action="idle-watchdog-alert"):
        return self.con.execute("SELECT detail FROM events WHERE entity='agent' AND entity_id='zz-dsh-coder' "
                                "AND action=?", (action,)).fetchall()

    def test_stale_run_log_alerts_and_never_nudges(self):
        self.log(3600)                       # an hour without a byte written
        self.watchdog()
        self.assertEqual(len(self.steps()), 1)
        self.assertEqual(self.steps("idle-watchdog-nudge"), [], "a headless run has no pane to nudge")
        self.assertEqual(self.steps("idle-watchdog-relaunch"), [], "relaunch is not this path's action")
        self.watchdog()
        self.assertEqual(len(self.steps()), 1, "the alert is the terminal step for this task attempt")

    def test_fresh_run_log_is_not_idle(self):
        self.log(60)                         # written a minute ago
        self.watchdog()
        self.assertEqual(self.steps(), [])

    def test_missing_log_falls_back_to_the_start_time(self):
        (self.logs / "zz-dsh-coder.dsh.log").unlink(missing_ok=True)
        # started 2 h before the watchdog's clock: still idle, and nothing crashes on the missing file
        self.watchdog()
        self.assertEqual(len(self.steps()), 1)


if __name__ == "__main__":
    unittest.main()

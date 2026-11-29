"""dsh tokens: read a headless run's NDJSON log, and unknown stays None (never 0)."""
import os
import sys
import tempfile
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent.parent))

from web import tokens


def write_log(dirpath, lines):
    p = Path(dirpath) / "zz.dsh.log"
    p.write_text("\n".join(lines) + "\n", encoding="utf-8")
    return str(p)


class DshSessionTokensTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory(prefix="zz-dsh-tokens-")
        self.addCleanup(tmp.cleanup)
        self.dir = tmp.name

    def test_usage_lines_are_summed(self):
        log = write_log(self.dir, [
            '{"type":"session","sessionId":"session-x","cwd":"/tmp"}',
            '{"type":"status","phase":"step_end","turn":1,"step":1,'
            '"usage":{"inputTokens":0,"outputTokens":0,"totalTokens":0}}',
            '{"type":"status","phase":"step_end","turn":1,"step":2,'
            '"usage":{"inputTokens":31,"outputTokens":3,"totalTokens":6306,"cacheReadTokens":6272}}',
            '{"type":"final","sessionId":"session-x","text":"OK"}',
        ])
        # cache_read is counted by the usage reader and left out of the tally number, as for every runtime
        self.assertEqual(tokens.dsh_session_usage(log),
                         {"input": 31, "output": 3, "cache_read": 6272, "requests": 2})
        self.assertEqual(tokens.dsh_session_tokens(log), 31 + 3)

    def test_missing_log_is_none(self):
        self.assertIsNone(tokens.dsh_session_tokens(str(Path(self.dir) / "nope.log")))
        self.assertIsNone(tokens.dsh_session_tokens(None))
        self.assertIsNone(tokens.dsh_session_tokens(""))

    def test_directory_is_none(self):
        d = Path(self.dir) / "dir.log"
        d.mkdir()
        self.assertIsNone(tokens.dsh_session_tokens(str(d)))

    def test_log_without_usage_line_is_none(self):
        log = write_log(self.dir, ['{"type":"session","sessionId":"session-x"}'])
        self.assertIsNone(tokens.dsh_session_tokens(log))

    def test_empty_log_is_none(self):
        p = Path(self.dir) / "empty.log"
        p.write_text("", encoding="utf-8")
        self.assertIsNone(tokens.dsh_session_tokens(str(p)))

    def test_a_cut_trailing_line_is_ignored(self):
        log = write_log(self.dir, [
            '{"type":"status","phase":"step_end","usage":{"inputTokens":10,"outputTokens":5,"totalTokens":15}}',
            '{"type":"status","phase":"step_end","usage":{"inputTok',
        ])
        self.assertEqual(tokens.dsh_session_tokens(log), 15)

    def test_total_only_line_is_unknown_not_guessed(self):
        # totalTokens includes cache reads, so it cannot be split into the counters the tally counts.
        log = write_log(self.dir, [
            '{"type":"assistant/message","data":{"usage":{"inputTokens":0,"outputTokens":0,"totalTokens":9000}}}',
        ])
        # explicit input/output are present (zeros) and cacheReadTokens is absent: cache read stays 0, total is ignored
        self.assertEqual(tokens.dsh_session_usage(log),
                         {"input": 0, "output": 0, "cache_read": 0, "requests": 1})
        log2 = write_log(self.dir, ['{"type":"assistant/message","data":{"usage":{"totalTokens":9000}}}'])
        self.assertIsNone(tokens.dsh_session_usage(log2))


if __name__ == "__main__":
    unittest.main()

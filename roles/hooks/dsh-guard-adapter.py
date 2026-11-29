#!/usr/bin/env python3
"""dsh -> worker-guard adapter: rewrite dsh tool names to the Claude Code names worker-guard reads.

dsh names its tools lower-case (`bash`, `edit`, `write`, `read`, `grep`, `glob`); roles/hooks/worker-guard
analyses Claude Code payloads and returns 0 for any tool_name other than "Bash", so a dsh hook would fire and
then be ignored. This adapter changes only `tool_name` and hands the same payload to the unchanged guard shim,
keeping its exit contract: 0 = allow, 2 = block, anything else = blocked.

The bridge mounts it through the generated run/dsh-hooks-<role>.json; see scout/agent_runtime.py:_dsh_hooks_patch.
"""
import json
import os
import subprocess
import sys

# dsh tool -> Claude Code tool. Only the tools the role settings gate: Bash, Read|Grep, Edit|Write|MultiEdit|NotebookEdit.
TOOL_NAMES = {"bash": "Bash", "edit": "Edit", "write": "Write", "read": "Read", "grep": "Grep", "glob": "Glob"}


def main():
    try:
        data = json.load(sys.stdin)
    except (ValueError, OSError):
        return 2                      # an unreadable payload cannot be decided: block, as the guard does
    if not isinstance(data, dict):
        return 2
    name = data.get("tool_name")
    if isinstance(name, str) and name in TOOL_NAMES:
        data["tool_name"] = TOOL_NAMES[name]
    here = os.path.dirname(os.path.realpath(__file__))
    try:
        r = subprocess.run(["sh", os.path.join(here, "worker-guard"), *sys.argv[1:]],
                           input=json.dumps(data), text=True)
    except OSError:
        return 2
    return r.returncode if r.returncode in (0, 2) else 2


if __name__ == "__main__":
    sys.exit(main())

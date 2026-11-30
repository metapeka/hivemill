#!/usr/bin/env python3
"""dsh -> worker-guard adapter: rewrite dsh tool names to the Claude Code names worker-guard reads.

dsh names its tools lower-case (`bash`, `edit`, `write`, `read`, `grep`, `glob`); roles/hooks/worker-guard
analyses Claude Code payloads and returns 0 for any tool_name other than "Bash", so a dsh hook would fire and
then be ignored. This adapter changes only `tool_name` and hands the same payload to the unchanged guard shim,
keeping its exit contract: 0 = allow, 2 = block, anything else = blocked.

dsh has no Claude `permissions.deny` layer, so worker-guard alone would let Edit/Write touch the live checkout
(worker-guard protects only db/run/bin/go/roles-hooks/roles-settings). The adapter therefore also reads the
rendered role settings (`--settings <path>`) and refuses an Edit/Write path that a `permissions.deny` rule names.

The bridge mounts it through the generated run/dsh-hooks-<role>.json; see scout/agent_runtime.py:_dsh_hooks_patch.
"""
import json
import os
import subprocess
import sys

# dsh tool -> Claude Code tool. Only the tools the role settings gate: Bash, Read|Grep, Edit|Write|MultiEdit|NotebookEdit.
TOOL_NAMES = {"bash": "Bash", "edit": "Edit", "write": "Write", "read": "Read", "grep": "Grep", "glob": "Glob"}
EDIT_TOOLS = {"Edit", "Write", "MultiEdit", "NotebookEdit"}


def _block(reason):
    sys.stderr.write(f"worker-guard: blocked ({reason})\n")
    return 2


def _take_settings(args):
    """(settings_path, invalid, rest): strip the adapter's own --settings before worker-guard sees the argv."""
    out = list(args)
    if "--settings" not in out:
        return None, False, out
    i = out.index("--settings")
    if i + 1 >= len(out):
        del out[i]
        return None, True, out
    path = out[i + 1]
    del out[i:i + 2]
    return path, False, out


def _edit_deny(path):
    """The Edit(...) rules of the rendered settings, or None when the file cannot be read."""
    try:
        with open(path, encoding="utf-8") as f:
            cfg = json.load(f)
    except (OSError, ValueError):
        return None
    perms = cfg.get("permissions") if isinstance(cfg, dict) else None
    deny = perms.get("deny") if isinstance(perms, dict) else None
    if not isinstance(deny, list):
        return []
    return [r for r in deny if isinstance(r, str) and (r == "Edit" or (r.startswith("Edit(") and r.endswith(")")))]


def _rule_matches(rule, path):
    """Claude's Edit path-rule shapes: the bare tool, an exact path, X/** or X* (the forms settings use)."""
    if rule == "Edit":
        return True
    pat = rule[len("Edit("):-1]
    if pat.startswith("//"):
        pat = pat[1:]  # Edit(/abs) renders with one leading slash; tolerate the //abs spelling
    if pat.endswith("/**"):
        base = pat[:-3]
        return path == base or path.startswith(base + "/")
    if pat.endswith("*"):
        return path.startswith(pat[:-1])
    return path == pat


def _edit_deny_reason(data, rules):
    ti = data.get("tool_input")
    ti = ti if isinstance(ti, dict) else {}
    raw = ti.get("file_path") or ti.get("notebook_path")
    if not isinstance(raw, str) or not raw:
        return None  # worker-guard fails closed on an edit without a readable path
    if "Edit" in rules:
        return f"{raw!r}: the role settings deny Edit/Write for this role"
    if "$" in raw or "`" in raw:
        return f"{raw!r}: the path is built from an expansion, so the deny rules cannot be checked"
    cwd = data.get("cwd") if isinstance(data.get("cwd"), str) else os.getcwd()
    p = os.path.expanduser(raw)
    if not os.path.isabs(p):
        p = os.path.join(cwd, p)
    cands = {os.path.normpath(p), os.path.realpath(p)}
    for rule in rules:
        if any(_rule_matches(rule, c) for c in cands):
            return (f"{raw!r}: the role settings deny Edit/Write here; the live checkout is read-only for "
                    "agents — work in your worktree")
    return None


def main():
    settings_path, settings_invalid, args = _take_settings(sys.argv[1:])
    try:
        data = json.load(sys.stdin)
    except (ValueError, OSError):
        return 2                      # an unreadable payload cannot be decided: block, as the guard does
    if not isinstance(data, dict):
        return 2
    name = data.get("tool_name")
    if isinstance(name, str) and name in TOOL_NAMES:
        data["tool_name"] = TOOL_NAMES[name]
    if data.get("tool_name") in EDIT_TOOLS:
        if settings_invalid:
            return _block("edit tool call: --settings needs a path")
        if settings_path is not None:
            rules = _edit_deny(settings_path)
            if rules is None:
                return _block(f"edit tool call: cannot read the role settings {settings_path!r}; refusing an edit")
            if rules:
                why = _edit_deny_reason(data, rules)
                if why:
                    return _block(why)
    if "--hq" in args and "--dsh" not in args:
        args.append("--dsh")  # dsh has no Claude permissions layer: HQ needs the guard's git/rm denies
    here = os.path.dirname(os.path.realpath(__file__))
    try:
        r = subprocess.run(["sh", os.path.join(here, "worker-guard"), *args],
                           input=json.dumps(data), text=True)
    except OSError:
        return 2
    return r.returncode if r.returncode in (0, 2) else 2


if __name__ == "__main__":
    sys.exit(main())

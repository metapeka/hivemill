"""Multi-runtime agent harness for Hivemill.

Default runtime is Claude Code (unchanged spawn path). Cursor is the first
extension; more runtimes (codex, etc.) register the same way.

Config (empty = all Claude):
  agent_runtimes=pm=cursor
  agent_runtimes=*=cursor          # every Cursor-capable role
  agent_runtimes=all=cursor        # same as *=cursor
  cursor_pilot_roles=pm            # legacy alias → pm=cursor

A runtime owns: prepare workspace policy, build start argv, how to launch
(herdr kind vs pane-run vs subprocess), and kickoff delivery.
"""
from __future__ import annotations

import json
import os
import re
import shlex
import shutil
import subprocess
import uuid
from dataclasses import dataclass, field
from pathlib import Path
from typing import Callable

from scout import cursor_harness as ch

# claude: every role (default). cursor and dsh: every role except evaluator.
DSH_ROLES = frozenset({
    "boss", "director", "lead", "pm", "coder", "qa", "reviewer", "judge", "cleaner",
    "staff-engineer", "scout",
})

# Roles that run with the read-only preset: they inspect the tree and must never edit it.
DSH_READ_ONLY_ROLES = frozenset({"judge", "reviewer", "evaluator"})

# dsh has no --append-system-prompt-file, so the role prompt text is prepended to the task. The separator is the
# same marker the claude prompt goldens use (tests/test_cursor_workspace.py GOLDEN_SPLIT).
DSH_ROLE_PROMPT_SEPARATOR = "\n----- role prompt (run/<name>.prompt.md) -----\n"

ALLOWED = {
    "claude": frozenset(),
    "cursor": ch.CURSOR_ROLES,
    "dsh": DSH_ROLES,
}

KNOWN = frozenset(ALLOWED)


@dataclass
class SpawnPlan:
    """What factory_cli needs to start one agent after place()/settings render."""
    runtime: str
    argv: list[str]
    herdr_kind: str | None
    launch: str  # "herdr-kind" | "pane-run" | "subprocess"
    binary: str | None = None
    notes: list[str] = field(default_factory=list)
    prepared: dict = field(default_factory=dict)
    session_id: str | None = None
    # Actual agent workspace (may differ from factory cwd for HQ policy isolation)
    workspace: Path | None = None


@dataclass
class SpawnContext:
    role: str
    name: str
    cwd: Path
    model: str
    prompt_text: str
    kickoff: str
    settings_path: Path
    settings: dict
    home: Path
    hooks_dir: Path
    plugin_dirs: list[str]
    add_dirs: list[str]
    resume: str | None = None
    fresh: bool = False
    effort: list[str] = field(default_factory=list)
    append_prompt_file: Path | None = None
    session_id: str | None = None
    evaluator: bool = False
    sandbox: bool = False  # Cursor --sandbox enabled (not Claude nsbox)


def parse_runtimes(agent_runtimes: str, cursor_pilot_roles: str = "") -> dict[str, str]:
    """Return {role: runtime}. Raises ValueError on bad tokens.

    Special keys: *=cursor / all=cursor expand to every Cursor-capable role.
    """
    out: dict[str, str] = {}
    raw = (agent_runtimes or "").strip()
    if raw:
        for part in raw.split(","):
            part = part.strip()
            if not part:
                continue
            if "=" not in part:
                raise ValueError(
                    f"agent_runtimes entry {part!r} must be role=runtime "
                    f"(known runtimes: {', '.join(sorted(KNOWN))}; "
                    f"use *=<runtime> or all=<runtime> for every capable role)"
                )
            role, _, runtime = part.partition("=")
            role, runtime = role.strip(), runtime.strip()
            if runtime not in KNOWN:
                raise ValueError(f"unknown runtime {runtime!r}; known: {', '.join(sorted(KNOWN))}")
            if role in ("*", "all"):
                if runtime == "claude":
                    # explicit all-claude: clear map (default is already Claude)
                    continue
                for r in sorted(ALLOWED[runtime]):
                    out[r] = runtime
                continue
            if runtime != "claude" and role not in ALLOWED[runtime]:
                raise ValueError(
                    f"runtime {runtime!r} allow-list is {sorted(ALLOWED[runtime])}; not {role!r}"
                )
            out[role] = runtime
    for role in [x.strip() for x in (cursor_pilot_roles or "").split(",") if x.strip()]:
        if role not in ALLOWED["cursor"]:
            raise ValueError(
                f"cursor_pilot_roles: {role!r} not in cursor allow-list "
                f"({', '.join(sorted(ALLOWED['cursor']))})"
            )
        out.setdefault(role, "cursor")
    return out


def resolve_runtime(role: str, agent_runtimes: str, cursor_pilot_roles: str = "") -> str:
    return parse_runtimes(agent_runtimes, cursor_pilot_roles).get(role, "claude")


def plan_spawn(runtime: str, ctx: SpawnContext) -> SpawnPlan:
    if runtime == "claude":
        return _plan_claude(ctx)
    if runtime == "cursor":
        return _plan_cursor(ctx)
    if runtime == "dsh":
        return _plan_dsh(ctx)
    raise ValueError(f"no planner for runtime {runtime!r}")


def _plan_claude(ctx: SpawnContext) -> SpawnPlan:
    """Mirror today's `_spawn_start` claude_args (Claude Code via herdr --kind claude)."""
    settings = ctx.settings_path
    argv = [
        "--model", ctx.model,
        "--permission-mode", "auto",
        "--settings", str(settings),
    ]
    if ctx.append_prompt_file:
        argv += ["--append-system-prompt-file", str(ctx.append_prompt_file)]
    argv += list(ctx.effort)
    if not ctx.evaluator:
        for d in ctx.add_dirs:
            argv += ["--add-dir", d]
    argv += ["-n", ctx.name]
    if ctx.role != "boss":
        argv += ["--strict-mcp-config", "--mcp-config", '{"mcpServers":{}}']
    for plugin in ctx.plugin_dirs:
        argv += ["--plugin-dir", plugin]
    sid = ctx.session_id
    if ctx.resume:
        argv += ["--resume", ctx.resume, "--system-prompt-snapshot", "off"]
        sid = ctx.resume
    else:
        sid = sid or str(uuid.uuid4())
        argv += ["--session-id", sid]
        if ctx.fresh:
            argv += ["--system-prompt-snapshot", "off"]
    return SpawnPlan(
        runtime="claude",
        argv=argv,
        herdr_kind="claude",
        launch="herdr-kind",
        session_id=sid,
        workspace=Path(ctx.cwd),
    )


def _plan_cursor(ctx: SpawnContext) -> SpawnPlan:
    """Cursor via herdr --kind cursor (same pane lifecycle as Claude)."""
    if ctx.evaluator or ctx.role == "evaluator":
        raise ValueError("runtime cursor: evaluator/skilleval stays on Claude")

    hq = ctx.role in ch.HQ_ROLES
    ws = ch.policy_workspace(ctx.home, ctx.name, ctx.cwd)
    prepared = ch.materialize_cursor_policy(
        ws,
        ctx.role,
        hooks_dir=ctx.hooks_dir,
        claude_settings=ctx.settings,
        system_prompt=ctx.prompt_text,
        hq=hq,
    )
    binary = ch.find_agent_binary()
    if not binary:
        raise FileNotFoundError(
            "cursor runtime: agent/cursor-agent not on PATH; "
            "install from https://cursor.com/docs/cli/installation"
        )

    add_dirs = list(ctx.add_dirs)
    cwd_r, ws_r = Path(ctx.cwd).resolve(), ws.resolve()
    if cwd_r != ws_r and str(cwd_r) not in add_dirs:
        add_dirs.insert(0, str(cwd_r))
    home_r = Path(ctx.home).resolve()
    if str(home_r) not in add_dirs and home_r != ws_r:
        add_dirs.append(str(home_r))

    argv = [
        "--workspace", str(ws_r),
        "--model", ch.map_model(ctx.model),
        "--trust",
        "--force",
    ]
    if ctx.sandbox:
        argv += ["--sandbox", "enabled"]
    if ctx.resume:
        argv += ["--resume", ctx.resume]
    for d in ctx.plugin_dirs:
        argv += ["--plugin-dir", d]
    for d in add_dirs:
        argv += ["--add-dir", d]
    sid = ctx.resume or ctx.session_id or str(uuid.uuid4())
    notes = [
        "cursor uses herdr --kind cursor (same place/prompt/tick path as Claude)",
        f"policy materialised into {ws_r}",
    ]
    if ctx.sandbox:
        notes.append("Cursor --sandbox enabled (Claude nsbox not used)")
    if hq:
        notes.append("HQ role: adapter --hq")
    return SpawnPlan(
        runtime="cursor",
        argv=argv,
        herdr_kind="cursor",
        launch="herdr-kind",
        binary=binary,
        notes=notes,
        prepared=prepared,
        session_id=sid,
        workspace=ws_r,
    )


def find_dsh_binary() -> str | None:
    """$DSH_BIN, else dsh on PATH, else None."""
    p = (os.environ.get("DSH_BIN") or "").strip()
    if p:
        return p
    return shutil.which("dsh")


def dsh_permission_mode(role: str) -> str:
    """The dsh permission preset of one role."""
    return "read-only" if role in DSH_READ_ONLY_ROLES else "workspace-write"


# omp takes --model directly, but the factory's ids are Claude ids and the working provider here is cline-pass.
# Family mapping keeps the owner's model_<role> config meaningful; an id that is not Claude is passed through as is,
# so `factory config model_coder deepseek-v4-pro` routes one role without touching this table.
OMP_MODEL_BY_FAMILY = {
    "opus": "deepseek-v4-pro",
    "sonnet": "deepseek-v4.1-flash-1017",
    "haiku": "glm-5.3-flash",
}
OMP_DEFAULT_MODEL = "deepseek-v4.1-flash-1017"


def omp_model(model: str) -> str:
    """omp --model id for a factory model id: Claude ids map by family, anything else passes through."""
    m = (model or "").strip()
    if not m:
        return OMP_DEFAULT_MODEL
    low = m.lower()
    if not low.startswith("claude-"):
        return m  # an explicit omp model id (e.g. from `factory config model_<role>`)
    for family, target in OMP_MODEL_BY_FAMILY.items():
        if family in low:
            return target
    return OMP_DEFAULT_MODEL


# One provider, one model per profile: the headless app has no --model flag, so the model comes from the profile.
DSH_PROVIDER_DEFAULTS = {
    "id": "cline",
    "api_key_env": "CLINE_API_KEY",
    "api": "openai-completions",
    "base_url": "https://api.cline.bot/api/v1",
}


def dsh_home() -> str:
    """$DSH_HOME, else ~/.dsh."""
    return (os.environ.get("DSH_HOME") or "").strip() or str(Path.home() / ".dsh")


def dsh_provider_opts() -> dict[str, str]:
    """Provider knobs from DSH_PROVIDER_* with the Cline defaults."""

    def env(key: str, default: str) -> str:
        return (os.environ.get(key) or "").strip() or default

    return {
        "id": env("DSH_PROVIDER_ID", DSH_PROVIDER_DEFAULTS["id"]),
        "api_key_env": env("DSH_PROVIDER_API_KEY_ENV", DSH_PROVIDER_DEFAULTS["api_key_env"]),
        "api": env("DSH_PROVIDER_API", DSH_PROVIDER_DEFAULTS["api"]),
        "base_url": env("DSH_PROVIDER_BASE_URL", DSH_PROVIDER_DEFAULTS["base_url"]),
    }


def dsh_profile_name(model: str, effort: str = "") -> str:
    """Profile name of one model+effort pair; Claude ids carry no "/" and keep the shipped headless profile."""
    m = (model or "").strip().lower()
    if not m:
        return "headless"
    name = "dsh-" + re.sub(r"[^a-z0-9]+", "-", m).strip("-")
    e = (effort or "").strip().lower()
    if e:
        name += "-" + re.sub(r"[^a-z0-9]+", "-", e).strip("-")
    return name


def dsh_effort() -> str:
    """Opt-in reasoning effort: dsh levels are model-specific and a wrong one fails the whole run."""
    return (os.environ.get("DSH_EFFORT") or "").strip()


def ensure_dsh_profile(home: str, profile: str, model: str, effort: str = "") -> None:
    """Write $DSH_HOME/profiles/<profile>, so `dsh --profile <profile>` runs exactly that model."""
    if not profile or profile == "headless":
        return  # the shipped template already exists
    if not (model or "").strip():
        raise ValueError(f"dsh: empty model for profile {profile}")
    opts = dsh_provider_opts()
    d = Path(home) / "profiles" / profile
    d.mkdir(parents=True, exist_ok=True)
    package = {
        "name": f"dsh-profile-{profile}",
        "private": True,
        "dependencies": {},
        "dsh": {"profile": {"bundles": ["@deepseek-ai/dsh-base", "@deepseek-ai/dsh-headless"]}},
    }
    (d / "package.json").write_text(json.dumps(package, indent=2) + "\n", encoding="utf-8")
    (d / "cordis.yml").write_text(
        "# dsh profile root — an empty entry list; the tree is composed from bundles and cordis.patch.yml.\n[]\n",
        encoding="utf-8")
    (d / "pnpm-workspace.yaml").write_text(
        "packages:\n  - .\n\nnodeLinker: hoisted\nautoInstallPeers: false\n", encoding="utf-8")
    lines = [
        "# Generated by hivemill: one model per profile, so the factory can route a model per role.",
        f"# The key is not stored here: it comes from {opts['api_key_env']} in the launching environment.",
        "- id: llm-pi-ai",
        "  config:",
        "    providers:",
        f"      {opts['id']}:",
        f"        apiKeyEnv: {opts['api_key_env']}",
        f"        api: {opts['api']}",
        f'        baseURL: "{opts["base_url"]}"',
        # Cline nests a non-streaming completion under "data" unless this header asks for the OpenAI shape.
        "        headers:",
        "          X-Response-Format: openai",
        "        models:",
        f"          - id: {model}",
        "            reasoningEfforts:",
        "              off:",
        "              low: low",
        "              medium: medium",
        "              high: high",
        "            compat:",
        "              supportsReasoningEffort: true",
        "",
        "- id: agent-default-model",
        "  config:",
        f"    provider: {opts['id']}",
        f"    model: {model}",
    ]
    if (effort or "").strip():
        lines.append(f"    reasoningEffort: {effort.strip()}")
    (d / "cordis.patch.yml").write_text("\n".join(lines) + "\n", encoding="utf-8")


# The role settings call the worker-guard shim with Claude Code names. dsh sends lower-case tool names, so the
# generated hooks.json routes the payload through roles/hooks/dsh-guard-adapter.py, which renames the tool and
# hands the same payload to the unchanged guard. The path is taken from the command, so it follows the live home.
_DSH_GUARD_CMD = re.compile(r"(?:sh|python3)\s+(\S*/roles/hooks/)worker-guard(?:\.py)?")


def _dsh_edit_denies(settings):
    """The Edit(...) rules of the rendered role settings; [] when there are none."""
    perms = settings.get("permissions") if isinstance(settings, dict) else None
    deny = perms.get("deny") if isinstance(perms, dict) else None
    if not isinstance(deny, list):
        return []
    return [r for r in deny if isinstance(r, str) and (r == "Edit" or (r.startswith("Edit(") and r.endswith(")")))]


def _dsh_edit_matcher(g):
    m = g.get("matcher") if isinstance(g, dict) else None
    return isinstance(m, str) and bool({"edit", "write"} & set(m.split("|")))


def _dsh_hooks(hooks, settings_path=None, role=None, add_edit=False):
    """Copy of a role's `hooks` with dsh tool names and the dsh guard adapter.

    The bridge compares Claude literal matchers exactly (matcher.ts: pattern.split('|').includes(query)) and dsh
    names its tools lower-case (bash, edit, write, read, grep). An untranslated `Bash` never selects `bash`, so
    the guard would be mounted and never called. worker-guard itself returns 0 for any tool_name but "Bash", hence
    the adapter in every command. Non-tool events keep their matcher (SessionStart matches a source).

    `settings_path` is baked into every adapter command: dsh has no Claude permissions layer, so the adapter
    reads the rendered role settings to enforce the Edit(...) deny rules. `add_edit` adds a PreToolUse Edit/Write
    group for a role whose settings gate edits only in `permissions.deny` (boss, director, lead).
    """
    if not isinstance(hooks, dict):
        return hooks
    first_cmd = None
    out = {}
    for event, groups in hooks.items():
        if event not in ("PreToolUse", "PostToolUse") or not isinstance(groups, list):
            out[event] = groups
            continue
        copied = []
        for g in groups:
            if not isinstance(g, dict):
                copied.append(g)
                continue
            g = dict(g)
            if isinstance(g.get("matcher"), str):
                g["matcher"] = "|".join(p.lower() for p in g["matcher"].split("|"))
            hs = g.get("hooks")
            if isinstance(hs, list):
                new_hs = []
                for h in hs:
                    if isinstance(h, dict) and isinstance(h.get("command"), str):
                        cmd = _DSH_GUARD_CMD.sub(r"python3 \1dsh-guard-adapter.py", h["command"])
                        if cmd != h["command"]:
                            if settings_path:
                                cmd += " --settings " + shlex.quote(str(settings_path))
                            if event == "PreToolUse" and first_cmd is None:
                                first_cmd = cmd
                        h = {**h, "command": cmd}
                    new_hs.append(h)
                g["hooks"] = new_hs
            copied.append(g)
        out[event] = copied
    if add_edit and not any(_dsh_edit_matcher(g) for g in out.get("PreToolUse", [])):
        cmd = first_cmd
        if not cmd and settings_path:
            live = Path(settings_path).resolve().parent.parent.parent
            cmd = f"python3 {shlex.quote(str(live / 'roles' / 'hooks' / 'dsh-guard-adapter.py'))}"
            if role:
                cmd += f" --role {shlex.quote(str(role))}"
            cmd += " --settings " + shlex.quote(str(settings_path))
        if cmd:
            out.setdefault("PreToolUse", []).append({
                "matcher": "edit|write|multiedit|notebookedit",
                "hooks": [{"type": "command", "command": cmd, "timeout": 120, "onFailure": "block"}],
            })
    return out


def _dsh_hooks_patch(ctx: SpawnContext) -> Path | None:
    """Generate the per-role dsh hooks config and mount the Claude-Code hooks bridge.

    dsh has no --settings, so the worker-guard PreToolUse hooks from roles/settings/<role>.json.in (key `hooks`)
    cannot reach it through settings. The `dsh-hooks-claude-code` bridge reads one hooks.json at process start
    (configPath), so the config is written per role and the bridge is injected through a `--patch` overlay.

    The rendered settings path is baked into the adapter commands: dsh has no Claude `permissions.deny` layer, so
    the adapter enforces the Edit(...) rules itself. A role whose settings gate edits only in `permissions.deny`
    (boss, director, lead) gets an Edit/Write PreToolUse group too.

    Returns the patch file path, or None when the role has no `hooks` key (nothing to guard against).
    """
    settings = ctx.settings or {}
    hooks = settings.get("hooks")
    if not hooks:
        return None
    home = ctx.home.resolve()
    run_dir = home / "run"
    try:
        run_dir.mkdir(parents=True, exist_ok=True)
    except OSError:
        return None
    hooks_path = run_dir / f"dsh-hooks-{ctx.role}.json"
    patch_path = run_dir / f"dsh-hooks-{ctx.role}.patch.yml"
    try:
        mounted = _dsh_hooks(hooks, settings_path=ctx.settings_path, role=ctx.role,
                             add_edit=bool(_dsh_edit_denies(settings)))
        hooks_path.write_text(json.dumps(mounted, indent=2) + "\n", encoding="utf-8")
    except (OSError, TypeError):
        return None
    patch = (
        "# Generated by hivemill: mounts @deepseek-ai/dsh-hooks-claude-code on the role hooks config. "
        "configPath is read once per process, so the file is per role and --role is baked into each guard command.\n"
        "- insert:\n"
        "  - id: worker-guard-hooks\n"
        "    name: '@deepseek-ai/dsh-hooks-claude-code'\n"
        "    config:\n"
        f"      configPath: '{hooks_path}'\n"
    )
    try:
        patch_path.write_text(patch, encoding="utf-8")
    except OSError:
        return None
    return patch_path


def _plan_dsh(ctx: SpawnContext) -> SpawnPlan:
    """DeepSeek Harness via `dsh --profile headless` on the subprocess path (herdr has no dsh kind)."""
    if ctx.evaluator or ctx.role == "evaluator":
        raise ValueError("runtime dsh: evaluator/skilleval stays on Claude")
    binary = find_dsh_binary()
    if not binary:
        raise FileNotFoundError(
            "dsh runtime: dsh not on PATH; install @deepseek-ai/dsh or set DSH_BIN")
    task = ctx.kickoff
    role_prompt = ""
    if ctx.append_prompt_file:
        try:
            role_prompt = ctx.append_prompt_file.read_text(encoding="utf-8")
        except (OSError, UnicodeError):
            role_prompt = ""
    if role_prompt.strip():
        task = role_prompt.strip() + DSH_ROLE_PROMPT_SEPARATOR + ctx.kickoff
    elif (ctx.prompt_text or "").strip():
        task = ctx.prompt_text.strip() + "\n\n" + ctx.kickoff
    mode = dsh_permission_mode(ctx.role)
    # A provider-qualified model id gets its own profile: the headless app has no --model flag. Claude ids carry
    # no "/" and keep the shipped headless profile.
    model = (ctx.model or "").strip()
    profile = ""
    if "/" in model:
        effort = dsh_effort()
        profile = dsh_profile_name(model, effort)
        ensure_dsh_profile(dsh_home(), profile, model, effort)
    argv = [binary, "--profile", profile or "headless", "--json",
            "--permission-mode", mode, "--approval-policy", "never"]
    patch = _dsh_hooks_patch(ctx)
    if patch:
        # --patch is a launcher flag: it must come BEFORE --profile, or dsh passes it to the app and fails
        # with "unknown option '--patch'".
        i = argv.index("--profile")
        argv[i:i] = ["--patch", str(patch)]
    if ctx.resume:
        # --session-id adopts an existing persisted session; an unknown id is an error
        argv += ["--session-id", ctx.resume]
    for d in ctx.add_dirs:
        argv += ["--add-dir", d]
    argv.append(task)
    sid = ctx.resume or ctx.session_id or str(uuid.uuid4())
    notes = [
        "dsh runs headless through launch_subprocess (herdr has no dsh kind)",
        f"permission-mode {mode}, approval-policy never",
        (f"model {model} via profile {profile}" if profile
         else "model comes from the dsh headless profile (no provider-qualified model id)"),
    ]
    if patch:
        notes.append(f"worker-guard hooks mounted via --patch {patch}")
    return SpawnPlan(runtime="dsh", argv=argv, herdr_kind=None, launch="subprocess", binary=binary,
                     notes=notes, session_id=sid, workspace=Path(ctx.cwd).resolve())


def launch_subprocess(plan: SpawnPlan, *, cwd: Path, env: dict, log_path: Path) -> subprocess.Popen:
    """Start a non-herdr runtime; stdout/stderr → log_path. Caller records pid."""
    log_path.parent.mkdir(parents=True, exist_ok=True)
    log = open(log_path, "ab", buffering=0)
    return subprocess.Popen(
        plan.argv,
        cwd=str(cwd),
        env=env,
        stdin=subprocess.DEVNULL,
        stdout=log,
        stderr=subprocess.STDOUT,
        start_new_session=True,
    )


def works_matrix() -> list[dict]:
    rows = ch.works_needs_work()
    rows.insert(0, {
        "item": "Multi-runtime registry (claude default, cursor extension)",
        "status": "WORKS",
        "detail": "scout.agent_runtime.resolve_runtime / plan_spawn; *=cursor for whole factory",
    })
    return rows

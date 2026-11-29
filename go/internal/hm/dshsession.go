package hm

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"factory/go/internal/agentruntime"
	"factory/go/internal/dshharness"
)

// DeepSeek Harness (dsh) as the runner's session runtime. The runner's Claude Code path is an interactive herdr
// terminal plus Stop hooks; dsh has neither (herdr has no dsh kind, and a headless run has no hooks). So a dsh session
// is one headless process with its NDJSON log, and the runner does after it exits what the Stop hooks do for Claude:
// it runs the gate, sends the problems back to a new process with the same dsh session id, and reads the judge's
// verdict from the final message. The `agent_runtimes` config picks the runtime per role, the same key the old
// pipeline reads (`coder=dsh`, `judge=dsh`, `*=dsh`).

// dshProc is the record of one running dsh process, kept under <home>/state/dsh/<name>.json.
type dshProc struct {
	Name    string `json:"name"`
	PID     int    `json:"pid"`
	Log     string `json:"log"`
	Started string `json:"started"`
	Exit      *int   `json:"exit,omitempty"`
	UsageDone bool   `json:"usage_done,omitempty"` // the process's tokens were added to the session's totals
}

// runtimeFor is the session runtime of a runner role: "claude" unless `agent_runtimes` names dsh for it. The runner's
// roles are named as the old pipeline's: task is a coder, task-judge is a judge.
func (r *Runner) runtimeFor(role string) string {
	want := map[string]string{"task": "coder", "task-judge": "judge", "planner": "planner"}[role]
	if want == "" {
		want = role
	}
	for _, pair := range strings.Split(r.Store.Cfg("agent_runtimes"), ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(pair), "=")
		if !ok {
			continue
		}
		k, v = strings.ToLower(strings.TrimSpace(k)), strings.ToLower(strings.TrimSpace(v))
		if v != "dsh" {
			continue
		}
		if k == want || k == role || k == "*" || k == "all" {
			return "dsh"
		}
	}
	return "claude"
}

func (r *Runner) dshDir() string { return filepath.Join(r.Env.StateDir(), "dsh") }

func (r *Runner) dshProcPath(name string) string {
	return filepath.Join(r.dshDir(), name+".json")
}

// dshProcOf reads the process record of a session name (nil = none).
func (r *Runner) dshProcOf(name string) *dshProc {
	if !goodSessionName(name) {
		return nil
	}
	b, err := os.ReadFile(r.dshProcPath(name))
	if err != nil {
		return nil
	}
	p := &dshProc{}
	if json.Unmarshal(b, p) != nil {
		return nil
	}
	return p
}

// dshRunning reports whether the process of a session name is still alive.
func (r *Runner) dshRunning(name string) bool {
	p := r.dshProcOf(name)
	return p != nil && p.Exit == nil && p.PID > 0 && syscall.Kill(p.PID, 0) == nil
}

// dshSessionID is the dsh session id of a run's log (the first NDJSON line): the id `--session-id` adopts on resume.
func dshSessionID(log string) string {
	f, err := os.Open(log)
	if err != nil {
		return ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 8<<20)
	for sc.Scan() {
		var ev struct {
			Type      string `json:"type"`
			SessionID string `json:"sessionId"`
		}
		if json.Unmarshal(sc.Bytes(), &ev) == nil && ev.SessionID != "" {
			return ev.SessionID
		}
	}
	return ""
}

// dshFinal is the last "final" NDJSON event: the assistant's text and the run's exit reason.
func dshFinal(log string) (text, kind, why string) {
	f, err := os.Open(log)
	if err != nil {
		return "", "", ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		var ev struct {
			Type   string `json:"type"`
			Reason struct {
				Kind  string `json:"kind"`
				Error struct {
					Message string `json:"message"`
				} `json:"error"`
			} `json:"reason"`
			Text string `json:"text"`
		}
		if json.Unmarshal(sc.Bytes(), &ev) != nil || ev.Type != "final" {
			continue
		}
		text, kind, why = ev.Text, ev.Reason.Kind, ev.Reason.Error.Message
	}
	return text, kind, why
}

// dshRuntimeNote is what a dsh session must know because Claude Code is not there: no /code-review skill, no Stop hook.
func dshRuntimeNote(base string) string {
	if base == "" {
		base = "main"
	}
	return "\n\n---\n\nSession runtime: DeepSeek Harness (dsh), not Claude Code. There is no /code-review skill and no " +
		"Stop hook: do the diff review yourself (read `git diff origin/" + base + "...HEAD`), fix what you find, " +
		"then write .hivemill/review.json with {\"head\": \"<git rev-parse HEAD>\", \"reviewed\": true}. The factory accepts " +
		"that file as the round's review record and re-runs every test:/cmd: proof itself. Write .hivemill/findings.json " +
		"and .hivemill/evidence.json exactly as your role steps say."
}

// startDshSession replaces StartSession for a dsh role: one headless process in the clone, its NDJSON in
// <home>/logs/<name>.dsh.log, and the same DB rows and events the Claude path writes. The argv comes from
// agentruntime.PlanSpawn and the process from agentruntime.LaunchSubprocess, the same pair the old pipeline uses: there
// is one dsh argv builder in this repository.
func (r *Runner) startDshSession(run *Run, l Launch) (string, error) {
	if l.Model == "" {
		return "", errors.New("dsh: empty model: set `hivemill config model <provider>/<model>`")
	}
	dshRole := "coder"
	if l.Role == "task-judge" {
		dshRole = "judge"
	}
	pb, err := readRoleFile(l.PromptFile)
	if err != nil {
		return "", err
	}
	_, keyEnv, _, _ := dshharness.ProviderOptsFromEnv()
	if os.Getenv(keyEnv) == "" {
		return "", fmt.Errorf("dsh: %s is not set in the runner's environment (the profile reads the key from there)", keyEnv)
	}
	plan, err := agentruntime.PlanSpawn("dsh", agentruntime.SpawnContext{Role: dshRole, Name: l.Name, Cwd: l.Cwd,
		Model: l.Model, EffortLevel: l.Effort, PromptText: string(pb),
		Kickoff: l.Kickoff + dshRuntimeNote(l.Base), AddDirs: []string{r.Env.Home}, Resume: l.Resume,
		NewUUID: uuid4})
	if err != nil {
		return "", err
	}
	env := sessionEnv(r.Env.UserHome, l.Name)
	// The dsh sandbox only runs what the workspace and the factory home hold, so the runner's own binary lives in
	// <home>/bin: `hivemill pr create` and the pre-push public-text hook need it on the session's PATH.
	env["PATH"] = filepath.Join(r.Env.Home, "bin") + string(os.PathListSeparator) + env["PATH"]
	env["FACTORY_ROLE"], env["FACTORY_HOME"] = l.Role, r.Env.Home
	env["DSH_HOME"] = dshharness.Home()
	for k, v := range r.taskEnv() {
		env[k] = v
	}
	for k, v := range l.Env {
		env[k] = v
	}
	if err := prepareSessionDirs(env, ""); err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Join(r.Env.Home, "logs"), 0o700); err != nil {
		return "", err
	}
	log := filepath.Join(r.Env.Home, "logs", l.Name+".dsh.log")
	_ = os.Remove(log) // one file per process: the verdict and the last message are read from its tail
	cmd, err := agentruntime.LaunchSubprocess(plan, l.Cwd, mergeEnv(os.Environ(), env), log)
	if err != nil {
		return "", err
	}
	p := &dshProc{Name: l.Name, PID: cmd.Process.Pid, Log: log, Started: nowISO()}
	_ = r.writeDshProc(p)
	go r.waitDsh(p, cmd)

	sid := plan.SessionID
	spawnArgs, _ := json.Marshal(map[string]string{"role": l.Role, "lane": "option-b", "host_backend": "dsh", "model": l.Model,
		"effort": l.Effort, "runtime": "dsh", "cwd": l.Cwd, "log": log})
	if err := r.Store.AgentLive(l.Name, l.Role, taskOf(run), goalOf(run), "", l.Model, sid, l.Cwd, string(spawnArgs)); err != nil {
		return "", err
	}
	if err := r.WriteGuardExport(time.Now()); err != nil {
		_ = r.Store.AgentEnded(l.Name)
		return "", err
	}
	role := "task"
	if l.Role == "task-judge" {
		role = "judge"
	}
	if l.SessRole != "" {
		role = l.SessRole
	}
	r.recordPrompt(run, role, map[bool]string{true: "resume", false: "first"}[l.Resume != ""], l.Kickoff)
	_ = r.Store.AddSession(Session{SID: sid, Task: taskOf(run), Role: role, Agent: l.Name, Model: l.Model, Effort: l.Effort, Started: nowISO()})
	_ = r.Store.Event(r.actor(), "agent", l.Name, "spawn", map[string]string{"role": l.Role, "model": l.Model, "lane": "option-b",
		"runtime": "dsh"})
	_ = r.Log.Emit("session.started", run, Event{Session: sid, Role: role, Model: l.Model, Effort: l.Effort,
		Data: map[string]any{"agent": l.Name, "runtime": "dsh", "pid": p.PID, "log": log}})
	return sid, nil
}

func taskOf(run *Run) string {
	if run == nil {
		return ""
	}
	return run.Task
}

func goalOf(run *Run) string {
	if run == nil {
		return ""
	}
	return run.Goal
}

// waitDsh reaps the process and records its exit, so a crash is told from a finished run even without the exit line.
func (r *Runner) waitDsh(p *dshProc, cmd *exec.Cmd) {
	err := cmd.Wait()
	code := 0
	if err != nil {
		code = -1
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		}
	}
	p.Exit = &code
	_ = r.writeDshProc(p)
	r.finalizeDsh(p.Name) // the runner process may exit first: Advance finalizes too, and the flag keeps it once
}

func (r *Runner) writeDshProc(p *dshProc) error {
	if err := os.MkdirAll(r.dshDir(), 0o700); err != nil {
		return err
	}
	b, _ := json.Marshal(p)
	return writeFile(r.dshProcPath(p.Name), string(b)+"\n", 0o600)
}

// killDsh stops a session's process group (a headless run may have started tools of its own).
func (r *Runner) killDsh(name string) {
	p := r.dshProcOf(name)
	if p == nil || p.PID <= 0 || p.Exit != nil {
		return
	}
	_ = syscall.Kill(-p.PID, syscall.SIGTERM)
	time.Sleep(200 * time.Millisecond)
	_ = syscall.Kill(-p.PID, syscall.SIGKILL)
}

// mergeEnv is os.Environ with the session's own values on top: the session keeps PATH, the Cline key and the rest,
// and the runner's HOME/TMPDIR do not leak in.
func mergeEnv(base []string, over map[string]string) []string {
	out := make([]string, 0, len(base)+len(over))
	for _, kv := range base {
		k, _, ok := strings.Cut(kv, "=")
		if ok {
			if _, set := over[k]; set {
				continue
			}
		}
		out = append(out, kv)
	}
	for k, v := range over {
		out = append(out, k+"="+v)
	}
	return out
}

// finishDshWorking is the Stop hook of a dsh task session: run the gate, pass the run on, or send the problems back
// into a new process with the same dsh session. Blocks are bounded the way the hook bounds them.
func (r *Runner) finishDshWorking(run *Run) {
	t, err := r.Store.Task(run.Task)
	if err != nil {
		r.fail(run, "cannot read the task: "+err.Error())
		return
	}
	if _, _, why := dshFinal(r.dshLog(run.Agent)); why != "" && r.findPR(run, t) == "" {
		r.fail(run, "the dsh session failed: "+truncate(why, 300))
		return
	}
	if r.findPR(run, t) == "" {
		if run.Resumes >= cfgInt(r.Store, "resume_max") {
			r.fail(run, "the dsh session ended without opening a PR")
			return
		}
		run.Resumes++
		r.resumeDsh(run, "You stopped before your task was finished. Continue the role steps from where you are: finish "+
			"the review, write .hivemill/findings.json and .hivemill/evidence.json, push, open the PR with "+
			"`hivemill pr create`, then stop.")
		return
	}
	rec := r.Gate(run)
	if len(rec.Problems) == 0 {
		r.gatePassed(run, rec, "")
		return
	}
	run.GateBlocksTotal++
	if run.GateBlocksTotal > 3*max(1, cfgInt(r.Store, "gate_max_blocks")) {
		r.fail(run, "the dsh session did not pass the gate after "+strconv.Itoa(run.GateBlocksTotal)+" blocks: "+
			strings.Join(rec.Problems, "; "))
		return
	}
	run.LastGate = rec
	run.LastBlock = strings.Join(rec.Problems, "\n")
	_ = r.Log.Emit("gate.blocked", run, Event{Role: "task", Data: map[string]any{"problems": rec.Problems,
		"block": run.GateBlocksTotal}})
	r.resumeDsh(run, "The factory gate blocked your stop:\n- "+strings.Join(rec.Problems, "\n- ")+
		"\n\nFix every line, commit, push, and then stop.")
}

// finishDshJudging reads the verdict from the judge's final message and records it like the judge hook does.
func (r *Runner) finishDshJudging(run *Run) {
	name := last(run.Judges)
	text, kind, why := dshFinal(r.dshLog(name))
	if strings.TrimSpace(text) == "" {
		if why != "" {
			r.fail(run, "the judge session failed: "+truncate(why, 300))
			return
		}
		if kind != "" {
			run.failJudge(fmt.Sprintf("the judge gave no final message (final reason %s)", kind))
			return
		}
	}
	if err := r.recordJudgeText(run, text, dshSessionID(r.dshLog(name)), name); err != nil {
		r.fail(run, "cannot record the verdict: "+err.Error())
	}
}

// failJudge writes the invalid-verdict REJECT the hook writes when a second stop has no verdict.
func (run *Run) failJudge(why string) {
	v := &Verdict{Verdict: VerdictReject, Reasons: []string{why}, Invalid: true, Changes: []Change{}}
	run.Verdicts = append(run.Verdicts, *v)
	run.State = Judged
}

func (r *Runner) dshLog(name string) string {
	p := r.dshProcOf(name)
	if p == nil {
		return ""
	}
	return p.Log
}

// dshReviewRan is the dsh stand-in for ReviewRan: a headless session has no Claude Code forked-skill record, so it
// writes .hivemill/review.json with the head it reviewed and the factory checks that head. One check replaced, no other
// gate check relaxed.
func dshReviewRan(at place, run *Run, head string) (bool, string) {
	b, err := at.read(filepath.Join(run.Worktree, ".hivemill", "review.json"))
	if err != nil {
		return false, "no .hivemill/review.json: review the diff yourself, fix what you find, then write {\"head\": \"<git rev-parse HEAD>\", \"reviewed\": true}"
	}
	var d struct {
		Head     string `json:"head"`
		Reviewed bool   `json:"reviewed"`
	}
	if json.Unmarshal(b, &d) != nil {
		return false, ".hivemill/review.json is not valid JSON"
	}
	if !d.Reviewed {
		return false, ".hivemill/review.json does not say \"reviewed\": true"
	}
	if head != "" && d.Head != head {
		return false, fmt.Sprintf(".hivemill/review.json is for head %.9s, not HEAD %.9s: review the current head and rewrite it", d.Head, head)
	}
	return true, "the dsh session reviewed this head (.hivemill/review.json)"
}

// dshSessionName is the session name of a dsh run's current phase.
func dshSessionName(run *Run) string {
	if run.State == Judging {
		return last(run.Judges)
	}
	return run.Agent
}

// resumeDsh continues a dsh session in a new process with the same dsh session id, else with the text alone.
func (r *Runner) resumeDsh(run *Run, text string) {
	name := run.Agent
	if run.State == Judging {
		name = last(run.Judges)
	}
	sid := dshSessionID(r.dshLog(name))
	role, prompt := "task", "task.md"
	if run.State == Judging {
		role, prompt = "task-judge", "task-judge.md"
	}
	_, err := r.StartSession(run, Launch{Role: role, Name: name, Cwd: run.Worktree, Model: run.Model, Effort: run.Effort,
		PromptFile: filepath.Join(r.Env.Home, "roles", "hivemill", prompt), Kickoff: text, Env: r.taskEnv(), Resume: sid,
		Base: run.Base})
	if err != nil {
		r.fail(run, "cannot resume the dsh session: "+err.Error())
		return
	}
	_ = r.Store.Event(r.actor(), "task", run.Task, "run-resume", truncate(text, 300))
}

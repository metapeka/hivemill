package hm

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

// dshPrice is DeepSeek's published price per million tokens for V4.1-Flash-1017 (deepseek-flash), checked 2026-11-29
// against https://api-docs.deepseek.com/quick_start/pricing. Off-peak costs half. Peak hours are UTC, Monday to Friday:
// 01:00–04:00 and 06:00–10:00 (04:00–07:00 and 09:00–13:00 MSK). Chinese public holidays are not modelled.
type dshPrice struct{ Input, CacheRead, Output float64 }

var (
	dshPeak    = dshPrice{Input: 0.30, CacheRead: 0.006, Output: 1.20}
	dshOffPeak = dshPrice{Input: 0.15, CacheRead: 0.003, Output: 0.60}
)

// dshPeakAt reports whether t falls in a DeepSeek peak window.
func dshPeakAt(t time.Time) bool {
	u := t.UTC()
	if u.Weekday() == time.Saturday || u.Weekday() == time.Sunday {
		return false
	}
	h := u.Hour()
	return (h >= 1 && h < 4) || (h >= 6 && h < 10)
}

// dshUsage is a session's spend, cumulative over the processes of one session name (a resume is a new process).
// The NDJSON carries no timestamps, so each process's tokens are priced at the peak rate of its start time: a call that
// runs past a peak boundary is priced with the rest of its process.
type dshUsage struct {
	Input     int64   `json:"input_tokens"`
	Output    int64   `json:"output_tokens"`
	CacheRead int64   `json:"cache_read_tokens"`
	USD       float64 `json:"usd"`
	Processes int     `json:"processes"`
}

func (r *Runner) dshUsagePath(name string) string {
	return filepath.Join(r.dshDir(), name+".usage.json")
}

// dshUsageOf reads a session name's cumulative usage (zero when none was recorded).
func (r *Runner) dshUsageOf(name string) dshUsage {
	var u dshUsage
	if !goodSessionName(name) {
		return u
	}
	if b, err := os.ReadFile(r.dshUsagePath(name)); err == nil {
		_ = json.Unmarshal(b, &u)
	}
	return u
}

// dshTokens sums the usage each step of a headless run reported. dsh prints per-step numbers, not a running total.
func dshTokens(log string) dshUsage {
	var u dshUsage
	f, err := os.Open(log)
	if err != nil {
		return u
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		var ev struct {
			Phase string `json:"phase"`
			Usage *struct {
				Input     int64 `json:"inputTokens"`
				Output    int64 `json:"outputTokens"`
				CacheRead int64 `json:"cacheReadTokens"`
			} `json:"usage"`
		}
		if json.Unmarshal(sc.Bytes(), &ev) != nil || ev.Phase != "step_end" || ev.Usage == nil {
			continue
		}
		u.Input += ev.Usage.Input
		u.Output += ev.Usage.Output
		u.CacheRead += ev.Usage.CacheRead
	}
	return u
}

// dshCost prices one process's tokens.
func dshCost(u dshUsage, started time.Time) float64 {
	p := dshOffPeak
	if dshPeakAt(started) {
		p = dshPeak
	}
	return (float64(u.Input)*p.Input + float64(u.CacheRead)*p.CacheRead + float64(u.Output)*p.Output) / 1e6
}

// finalizeDsh adds one finished process to its session's cumulative usage, once. Both the waiter and the pass that
// notices the process is gone call it: a one-shot `hivemill run` exits before its session does.
func (r *Runner) finalizeDsh(name string) {
	p := r.dshProcOf(name)
	if p == nil || p.UsageDone || p.Log == "" {
		return
	}
	got := dshTokens(p.Log)
	started, err := time.Parse(time.RFC3339, p.Started)
	if err != nil {
		started = time.Now()
	}
	got.USD = dshCost(got, started)
	got.Processes = 1
	cur := r.dshUsageOf(name)
	cur.Input, cur.Output, cur.CacheRead = cur.Input+got.Input, cur.Output+got.Output, cur.CacheRead+got.CacheRead
	cur.USD += got.USD
	cur.Processes += 1
	b, _ := json.MarshalIndent(cur, "", " ")
	_ = os.MkdirAll(r.dshDir(), 0o700)
	if err := writeFile(r.dshUsagePath(name), string(b)+"\n", 0o600); err != nil {
		return
	}
	p.UsageDone = true
	_ = r.writeDshProc(p)
}

// dshUsageBySID maps session ids to their dsh usage: the sessions table holds the agent name the usage file is keyed by.
func (r *Runner) dshUsageBySID(ids []string) map[string]dshUsage {
	want := map[string]bool{}
	for _, id := range ids {
		want[id] = true
	}
	out := map[string]dshUsage{}
	runs, _ := r.Store.Runs()
	for i := range runs {
		sess, _ := r.Store.Sessions(runs[i].Task)
		for _, s := range sess {
			if !want[s.SID] {
				continue
			}
			if u := r.dshUsageOf(s.Agent); u.USD > 0 || u.Input > 0 || u.Output > 0 || u.CacheRead > 0 {
				out[s.SID] = u
			}
		}
	}
	return out
}

// sessionCosts is SessionCosts plus the dsh sessions of this home: their transcripts are in DSH_HOME, not in
// ~/.claude/projects, so their spend is read from the per-session usage files the runner writes at each process exit.
func (r *Runner) sessionCosts(ids []string) map[string]float64 {
	out := SessionCosts(r.Env.UserHome, ids)
	for sid, u := range r.dshUsageBySID(ids) {
		out[sid] = u.USD
	}
	return out
}

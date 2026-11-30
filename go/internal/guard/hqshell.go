package guard

import (
	"path/filepath"
	"regexp"
	"strings"

	"factory/go/internal/shlex"
)

// HQ roles' settings deny these git subcommands. gitHQ parses global options and one-shot aliases so -C or -c
// cannot hide the subcommand; send-pack/http-push are the same push by another name.
var gitHQDeny = set("commit", "push", "merge", "rebase", "reset", "send-pack", "http-push")

var gitHQAliasRE = regexp.MustCompile(`(?is)^alias\.([^=]+)=(.*)$`)

// gitHQ is a port of worker-guard.py:Analyzer.git_hq.
func (a *Analyzer) gitHQ(rest []string) error {
	aliases := map[string]string{}
	i := 0
	for i < len(rest) && strings.HasPrefix(rest[i], "-") {
		o := rest[i]
		val := ""
		hasVal := false
		switch {
		case in(GitValueOpts, o):
			if o == "--exec-path" || o == "--config-env" {
				return &HqDenyBlock{Msg: "git " + o}
			}
			if i+1 < len(rest) {
				val, hasVal = rest[i+1], true
			}
			i += 2
		case strings.HasPrefix(o, "-c") && !strings.HasPrefix(o, "--") && len(o) > 2:
			val, hasVal, o = o[2:], true, "-c"
			i++
		case strings.HasPrefix(o, "--git-dir=") || strings.HasPrefix(o, "--work-tree=") ||
			strings.HasPrefix(o, "--namespace=") || strings.HasPrefix(o, "--exec-path=") ||
			strings.HasPrefix(o, "--super-prefix=") || strings.HasPrefix(o, "--config-env="):
			parts := strings.SplitN(o, "=", 2)
			o, val, hasVal = parts[0], parts[1], true
			if o == "--exec-path" || o == "--config-env" {
				return &HqDenyBlock{Msg: "git " + o}
			}
			i++
		default:
			if o == "--exec-path" || o == "--config-env" {
				return &HqDenyBlock{Msg: "git " + o}
			}
			i++
		}
		if o == "-c" && hasVal {
			if m := gitHQAliasRE.FindStringSubmatch(val); m != nil {
				aliases[m[1]] = m[2]
			}
		}
	}
	if i >= len(rest) {
		return nil
	}
	sub, args := rest[i], rest[i+1:]
	if IsDynamic(sub, true) || hasGlob(sub) || strings.Contains(sub, "{") {
		return &HqDenyBlock{Msg: "git " + sub}
	}
	if body, ok := aliases[sub]; ok {
		if strings.HasPrefix(body, "!") {
			return nil // gitPriv runs the shell text; an inner git call is checked again with --hq
		}
		words, err := shlex.Split(body)
		if err != nil {
			return &HqDenyBlock{Msg: "git alias " + sub}
		}
		j := 0
		for j < len(words) && strings.HasPrefix(words[j], "-") {
			if in(GitValueOpts, words[j]) {
				j += 2
			} else {
				j++
			}
		}
		first := ""
		if j < len(words) {
			first = words[j]
		}
		if in(gitHQDeny, first) || strings.HasPrefix(first, "commit-") ||
			(first == "subtree" && containsStr(words[j+1:], "push")) {
			return &HqDenyBlock{Msg: "git alias " + sub}
		}
	}
	if in(gitHQDeny, sub) || strings.HasPrefix(sub, "commit-") {
		return &HqDenyBlock{Msg: "git " + sub}
	}
	if sub == "subtree" && containsStr(args, "push") {
		return &HqDenyBlock{Msg: "git subtree push"}
	}
	return nil
}

// rmHQ is a port of worker-guard.py:Analyzer.rm_hq: the HQ settings deny removing a live home or anything under it.
func (a *Analyzer) rmHQ(name string, rest []string) error {
	for _, arg := range rest {
		if arg == "--" || strings.HasPrefix(arg, "-") {
			continue
		}
		t := a.cfgExpand(arg)
		if strings.ContainsAny(t, "$`") {
			return &HqDenyBlock{Msg: "`" + name + "` on " + pyRepr(arg)}
		}
		if !filepath.IsAbs(t) {
			if !a.ccwdKnown {
				return &HqDenyBlock{Msg: "`" + name + "` on " + pyRepr(arg)}
			}
			t = filepath.Join(a.ccwd, t)
		}
		cands := []string{pyNormpath(t), pyRealpath(t)}
		homes, err := gitHomes()
		if err != nil {
			return err
		}
		for _, h := range homes {
			hr := pyRealpath(h)
			for _, c := range cands {
				if c == hr || strings.HasPrefix(c, hr+"/") {
					return &HqDenyBlock{Msg: "`" + name + "` on " + pyRepr(arg)}
				}
			}
		}
	}
	return nil
}

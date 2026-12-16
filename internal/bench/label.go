package bench

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/cameronpyne-smith/reviewdo/internal/ollama"
	"github.com/cameronpyne-smith/reviewdo/internal/review"
)

const labelPrompt = `You classify one comment left by an automated code reviewer on a pull request, using the reply the pull request author wrote underneath it. Decide whether the author treated the finding as a real problem.

valid: the author accepted it as a real issue. Fixing it, agreeing with it, saying it will be addressed, or mentioning a commit that addresses it all count, even if the fix was deferred.
invalid: the author rejected it: wrong, not applicable, intentional, already handled elsewhere, or outside the scope the reviewer should have understood from the code.
unclear: the reply does not say either way, or only asks a question, or accepts part and rejects part.

Reply with JSON only: {"verdict": "valid" | "invalid" | "unclear", "reason": "one short sentence"}`

var labelSchema = json.RawMessage(`{"type":"object","properties":{"verdict":{"type":"string","enum":["valid","invalid","unclear"]},"reason":{"type":"string"}},"required":["verdict","reason"]}`)

var commitRef = regexp.MustCompile(`(?i)(/commit/[0-9a-f]{7,40}|\b[0-9a-f]{7,40}\b)`)

var (
	acceptedReply = regexp.MustCompile(`(?im)^@[^:\s]+: \W*(?:fixed|changed|addressed|resolved) in\b[^\n]*?\b([0-9a-f]{7,40})\b`)
	rejectedReply = regexp.MustCompile(`(?im)^@[^:\s]+: \W*not an? `)
)

type LabelOptions struct {
	Since      time.Time
	Relabel    bool
	Only       string
	From       string
	SelfMarker string
	NoModel    bool
	New        bool
}

func marked(body, marker string) bool {
	return marker != "" && strings.HasPrefix(strings.TrimSpace(body), marker)
}

func kindOf(body, marker string) string {
	rest := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(body), marker))
	word, _, ok := strings.Cut(rest, ":")
	if word = strings.ToLower(strings.TrimSpace(word)); ok && (word == "defect" || word == "question") {
		return word
	}
	return ""
}

func BuildGolden(p *PR, existing *Golden, marker string) *Golden {
	g := &Golden{Repo: p.Repo, Number: p.Number, Title: p.Title, Author: p.Author, BaseRef: p.BaseRef, BaseSHA: p.BaseSHA, Size: p.Additions + p.Deletions, Files: p.ChangedFiles}
	keep := map[string]Finding{}
	if existing != nil {
		for _, f := range existing.Findings {
			keep[f.ID] = f
		}
	}
	raised := map[int64]int{}
	for _, t := range p.Threads {
		if len(t.Comments) == 0 {
			continue
		}
		first := t.Comments[0]
		source := ""
		switch {
		case isCopilot(first.Author):
			source = "copilot"
		case marked(first.Body, marker):
			source = "self"
		default:
			continue
		}
		raised[first.ReviewID]++
		f := Finding{ID: t.ID, Source: source, Commit: first.ReviewCommit, Path: t.Path, Line: t.OriginalLine, Body: strings.TrimSpace(first.Body), Reply: authorReplies(t, marker), Resolved: t.Resolved, At: first.ReviewSubmitted}
		if source == "self" {
			f.Kind = kindOf(first.Body, marker)
		}
		if f.Line == 0 {
			f.Line = t.Line
		}
		if old, ok := keep[t.ID]; ok {
			f.Verdict, f.Reason, f.Labelled, f.Locked, f.Dup, f.Fix, f.FixCheck = old.Verdict, old.Reason, old.Labelled, old.Locked, old.Dup, old.Fix, old.FixCheck
			delete(keep, t.ID)
		}
		g.Findings = append(g.Findings, f)
	}
	for _, f := range keep {
		if !f.Reviewed() {
			g.Findings = append(g.Findings, f)
		}
	}
	self := false
	for _, r := range p.Reviews {
		source := ""
		switch {
		case isCopilot(r.Author):
			source = "copilot"
		case marked(r.Body, marker):
			source, self = "self", true
		default:
			continue
		}
		lines, listed := 0, 0
		for _, l := range strings.Split(r.Body, "\n") {
			if strings.TrimSpace(l) != "" {
				lines++
			}
			if strings.HasPrefix(l, "- ") {
				listed++
			}
		}
		n := raised[r.ID]
		g.Rounds = append(g.Rounds, Round{Commit: r.Commit, At: r.SubmittedAt, Source: source, Findings: n, Listed: listed, Clean: n == 0 && (source == "copilot" || lines <= 1)})
	}
	sort.SliceStable(g.Rounds, func(i, j int) bool { return g.Rounds[i].At.Before(g.Rounds[j].At) })
	g.Stage = "copilot"
	if self {
		g.Stage = "self"
		for _, r := range g.Rounds {
			if r.Source == "self" && r.Findings > 0 {
				g.Commit, g.ReviewedAt = r.Commit, r.At
				return g
			}
		}
		for _, r := range g.Rounds {
			if r.Source == "self" && r.Clean {
				g.Commit, g.ReviewedAt = r.Commit, r.At
			}
		}
		if g.Commit != "" {
			return g
		}
	}
	for _, f := range g.Findings {
		if f.Reviewed() && (g.Commit == "" || f.At.Before(g.ReviewedAt)) {
			g.Commit, g.ReviewedAt = f.Commit, f.At
		}
	}
	if g.Commit == "" {
		for _, r := range g.Rounds {
			if g.Commit == "" || r.At.Before(g.ReviewedAt) {
				g.Commit, g.ReviewedAt = r.Commit, r.At
			}
		}
	}
	return g
}

func exportedPRs(root, marker string) ([]*PR, error) {
	var out []*PR
	err := filepath.WalkDir(root, func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if e.IsDir() || e.Name() != "pr.json" {
			return nil
		}
		var p PR
		if err := readJSON(path, &p); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		for _, r := range p.Reviews {
			if isCopilot(r.Author) || marked(r.Body, marker) {
				p.dir = filepath.Dir(path)
				out = append(out, &p)
				break
			}
		}
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out, err
}

func newSide(diff string) map[string]map[int]string {
	out := map[string]map[int]string{}
	var file map[int]string
	n := 0
	for _, l := range strings.Split(diff, "\n") {
		switch {
		case strings.HasPrefix(l, "diff --git "):
			file = nil
		case strings.HasPrefix(l, "+++ "):
			file = map[int]string{}
			out[strings.TrimPrefix(strings.TrimPrefix(l, "+++ "), "b/")] = file
		case strings.HasPrefix(l, "@@ "):
			if _, rest, ok := strings.Cut(l, "+"); ok {
				fmt.Sscanf(rest, "%d", &n)
			}
		case file == nil || strings.HasPrefix(l, "-") || strings.HasPrefix(l, "\\"):
		case len(l) > 0:
			file[n] = l[1:]
			n++
		}
	}
	return out
}

func fixCheck(p *PR, f *Finding) string {
	read := func(commit string) map[int]string {
		name := p.Diffs[commit]
		if name == "" || p.dir == "" {
			return nil
		}
		b, err := os.ReadFile(filepath.Join(p.dir, name))
		if err != nil {
			return nil
		}
		side := newSide(string(b))[f.Path]
		if side == nil {
			side = map[int]string{}
		}
		return side
	}
	if f.Commit == p.HeadSHA {
		return "unknown"
	}
	before, after := read(f.Commit), read(p.HeadSHA)
	if before == nil || after == nil {
		return "unknown"
	}
	left := map[string]int{}
	for _, text := range after {
		left[strings.TrimSpace(text)]++
	}
	seen := false
	for n := f.Line - 3; n <= f.Line+3; n++ {
		text, ok := before[n]
		if text = strings.TrimSpace(text); !ok || text == "" {
			continue
		}
		seen = true
		if left[text] == 0 {
			return "near"
		}
	}
	if !seen {
		return "unknown"
	}
	if len(before) != len(after) {
		return "file"
	}
	for n, text := range before {
		if after[n] != text {
			return "file"
		}
	}
	return "elsewhere"
}

func ruleLabel(f *Finding) bool {
	reply := strings.TrimSpace(f.Reply)
	if reply == "" {
		f.Verdict, f.Reason, f.Labelled = "unclear", "no reply", "rule:no-reply"
		return true
	}
	if f.Source == "copilot" {
		if !commitRef.MatchString(reply) {
			return false
		}
		f.Verdict, f.Reason, f.Labelled = "valid", "reply references a commit", "rule:commit"
		return true
	}
	accepted, rejected := acceptedReply.FindAllStringSubmatchIndex(reply, -1), rejectedReply.FindAllStringIndex(reply, -1)
	switch {
	case len(accepted) > 0 && (len(rejected) == 0 || accepted[len(accepted)-1][0] > rejected[len(rejected)-1][0]):
		last := accepted[len(accepted)-1]
		f.Verdict, f.Reason, f.Labelled, f.Fix = "valid", "reply names the commit that fixed it", "rule:fixed-in", reply[last[2]:last[3]]
	case len(rejected) > 0:
		f.Verdict, f.Reason, f.Labelled = "invalid", "reply rejects the finding", "rule:rejected"
	default:
		return false
	}
	return true
}

func Label(ctx context.Context, llm *ollama.Client, dir Dir, opt LabelOptions, log *slog.Logger) error {
	var prs []*PR
	var err error
	if opt.From != "" {
		prs, err = exportedPRs(opt.From, opt.SelfMarker)
	} else {
		prs, err = dir.PRs()
	}
	if err != nil {
		return err
	}
	stats := struct{ prs, rule, model, noreply, skipped, pending int }{}
	defer func() {
		log.Info("labelling finished", "prs", stats.prs, "rule", stats.rule, "model", stats.model, "no_reply", stats.noreply, "kept", stats.skipped, "left_for_model", stats.pending)
	}()
	for _, p := range prs {
		if opt.Only != "" && p.Ref() != opt.Only {
			continue
		}
		existing, _ := dir.LoadGolden(p.Repo, p.Number)
		if opt.New && existing != nil {
			continue
		}
		g := BuildGolden(p, existing, opt.SelfMarker)
		if !opt.Since.IsZero() && g.ReviewedAt.Before(opt.Since) {
			continue
		}
		stats.prs++
		for i := range g.Findings {
			f := &g.Findings[i]
			if !f.Reviewed() || f.Locked || (f.Verdict != "" && !opt.Relabel) {
				stats.skipped++
				continue
			}
			f.Fix, f.FixCheck = "", ""
			switch {
			case ruleLabel(f):
				if f.Labelled == "rule:no-reply" {
					stats.noreply++
				} else {
					stats.rule++
				}
				if f.Fix != "" {
					f.FixCheck = fixCheck(p, f)
				}
			case opt.NoModel:
				f.Verdict, f.Reason, f.Labelled = "", "", ""
				stats.pending++
			default:
				v, reason, err := labelOne(ctx, llm, f)
				if err != nil {
					log.Warn("label failed", "pr", g.Ref(), "thread", f.ID, "err", err)
					continue
				}
				f.Verdict, f.Reason, f.Labelled = v, reason, "model:"+llm.Model()
				stats.model++
			}
		}
		if err := dir.SaveGolden(g); err != nil {
			return err
		}
		log.Info("labelled", "pr", g.Ref(), "valid", g.Count("valid"), "invalid", g.Count("invalid"), "unclear", g.Count("unclear"), "reviewed", g.ReviewedAt.Format("2006-01-02"))
	}
	return nil
}

func labelOne(ctx context.Context, llm *ollama.Client, f *Finding) (string, string, error) {
	user := fmt.Sprintf("Reviewer comment at %s line %d:\n%s\n\nAuthor's reply:\n%s\n\nThread resolved: %v", f.Path, f.Line, truncate(f.Body, 3000), truncate(f.Reply, 3000), f.Resolved)
	raw, _, err := review.RunSingle(ctx, llm, labelPrompt, user, labelSchema)
	if err != nil {
		return "", "", err
	}
	var out struct {
		Verdict string `json:"verdict"`
		Reason  string `json:"reason"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", "", fmt.Errorf("bad label output %q: %w", truncate(string(raw), 200), err)
	}
	switch out.Verdict {
	case "valid", "invalid", "unclear":
		return out.Verdict, out.Reason, nil
	}
	return "", "", fmt.Errorf("unexpected verdict %q", out.Verdict)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

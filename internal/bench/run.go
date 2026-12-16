package bench

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/cameronpyne-smith/reviewdo/internal/config"
	"github.com/cameronpyne-smith/reviewdo/internal/github"
	"github.com/cameronpyne-smith/reviewdo/internal/ollama"
	"github.com/cameronpyne-smith/reviewdo/internal/poller"
	"github.com/cameronpyne-smith/reviewdo/internal/review"
)

type RunFinding struct {
	ID       string `json:"id"`
	Path     string `json:"path"`
	Line     int    `json:"line"`
	Severity string `json:"severity"`
	Body     string `json:"body"`
	Dropped  bool   `json:"dropped,omitempty"`
	Draw     int    `json:"draw,omitempty"`
	Draws    int    `json:"draws,omitempty"`
	OfDraws  int    `json:"of_draws,omitempty"`
}

type RunResult struct {
	Repo         string         `json:"repo"`
	Number       int            `json:"number"`
	Commit       string         `json:"commit"`
	Model        string         `json:"model"`
	Error        string         `json:"error,omitempty"`
	DiffOnly     bool           `json:"diff_only,omitempty"`
	Verdict      string         `json:"verdict"`
	Summary      string         `json:"summary"`
	Body         string         `json:"body"`
	Findings     []RunFinding   `json:"findings"`
	Rejected     []RunFinding   `json:"rejected,omitempty"`
	Unverified   int            `json:"unverified,omitempty"`
	Parts        int            `json:"parts"`
	Rounds       int            `json:"rounds"`
	ToolCalls    int            `json:"tool_calls"`
	PromptTokens int            `json:"prompt_tokens"`
	OutputTokens int            `json:"output_tokens"`
	Took         time.Duration  `json:"took"`
	StartedAt    time.Time      `json:"started_at"`
	Phase        string         `json:"phase,omitempty"`
	Timing       *poller.Timing `json:"timing,omitempty"`
	BudgetHit    bool           `json:"budget_hit,omitempty"`
	Calls        []ollama.Call  `json:"calls,omitempty"`
	Deep         []DeepFinding  `json:"deep,omitempty"`
	UnitsPhase   *RunResult     `json:"units_phase,omitempty"`
}

type DeepFinding struct {
	Path     string `json:"path"`
	Line     int    `json:"line"`
	Quote    string `json:"quote,omitempty"`
	Title    string `json:"title,omitempty"`
	Severity string `json:"severity"`
	Body     string `json:"body"`
	Source   string `json:"source"`
	Draws    int    `json:"draws,omitempty"`
	OfDraws  int    `json:"of_draws,omitempty"`
	First    int    `json:"first_draw,omitempty"`
}

func (r *RunResult) Ref() string { return fmt.Sprintf("%s#%d", r.Repo, r.Number) }

type RunOptions struct {
	Set       string
	Label     string
	Only      string
	Units     []string
	Budget    time.Duration
	DeepOnly  bool
	Phase     string
	UnitsFrom string
	Chains    *poller.ChainSettings
}

func runPath(dir Dir, label, repo string, number int) string {
	return filepath.Join(dir.RunsDir(), label, strings.ReplaceAll(repo, "/", "__")+fmt.Sprintf("__%d.json", number))
}

func Run(ctx context.Context, cfg *config.Config, gh *github.Client, llm *ollama.Client, dir Dir, slug string, opt RunOptions, log *slog.Logger) error {
	set, err := dir.LoadSet(opt.Set)
	if err != nil {
		return err
	}
	bcfg := *cfg
	bcfg.CloneDir = filepath.Join(dir.Root, "clones")
	if opt.Budget > 0 {
		bcfg.Review.TimeBudget.Duration = opt.Budget
		bcfg.Review.Timeout.Duration = 3 * opt.Budget
	}
	if err := os.MkdirAll(filepath.Join(dir.RunsDir(), opt.Label), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir.RunsDir(), opt.Label, "set"), []byte(opt.Set+"\n"), 0o644); err != nil {
		return err
	}
	p := poller.New(&bcfg, gh, llm, nil, false, slug, log)
	p.Units = opt.Units
	p.Chains = opt.Chains
	p.DryRun = true
	p.DeepOnly = opt.DeepOnly
	p.DeepStop = opt.Phase == "units"
	for _, e := range set {
		ref := fmt.Sprintf("%s#%d", e.Repo, e.Number)
		if opt.Only != "" && ref != opt.Only {
			continue
		}
		out := runPath(dir, opt.Label, e.Repo, e.Number)
		if _, err := os.Stat(out); err == nil {
			log.Info("already run, skipping", "pr", ref)
			continue
		}
		g, err := dir.LoadGolden(e.Repo, e.Number)
		if err != nil {
			return fmt.Errorf("%s: golden: %w", ref, err)
		}
		var pre *RunResult
		if opt.Phase == "rest" {
			pre = &RunResult{}
			if err := readJSON(runPath(dir, opt.UnitsFrom, e.Repo, e.Number), pre); err != nil {
				return fmt.Errorf("%s: units phase: %w", ref, err)
			}
			if pre.Error != "" {
				return fmt.Errorf("%s: units phase failed: %s", ref, pre.Error)
			}
			p.PreDeep = &poller.PreDeep{Comments: fromDeep(pre.Deep)}
		}
		res := runOne(ctx, p, &bcfg, gh, llm, g, log.With("pr", ref))
		res.Phase = opt.Phase
		if pre != nil {
			mergeUnitsPhase(res, pre)
		}
		if err := writeJSON(out, res); err != nil {
			return err
		}
		if res.Error != "" {
			log.Warn("review failed", "pr", ref, "err", res.Error)
		} else {
			log.Info("review done", "pr", ref, "findings", len(res.Findings), "took", res.Took.Round(time.Second))
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	return nil
}

func runOne(ctx context.Context, p *poller.Poller, cfg *config.Config, gh *github.Client, llm *ollama.Client, g *Golden, log *slog.Logger) *RunResult {
	res := &RunResult{Repo: g.Repo, Number: g.Number, Commit: g.Commit, Model: llm.Model(), StartedAt: time.Now()}
	repoCfg := config.Repo{Name: g.Repo}
	for _, r := range cfg.Repos {
		if strings.EqualFold(r.Name, g.Repo) {
			repoCfg = r
		}
	}
	pull, err := gh.Pull(ctx, g.Repo, g.Number)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	release := p.AcquireTurn()
	defer release()
	rec := &ollama.Recorder{}
	res.StartedAt = time.Now()
	rctx, cancel := context.WithTimeout(ollama.WithRecorder(ctx, rec), cfg.Review.Timeout.Duration)
	defer cancel()
	oc, err := p.ReviewAt(rctx, repoCfg, pull, g.Commit, g.BaseSHA, "", log)
	res.Took = time.Since(res.StartedAt)
	res.Calls = rec.Calls()
	if err != nil {
		res.Error = err.Error()
		return res
	}
	res.Timing = &oc.Timing
	res.BudgetHit = oc.Timing.BudgetHit()
	res.OutputTokens = oc.Stats.OutputTokens
	if p.DeepStop {
		res.Verdict, res.Summary = "units-only", "units phase"
		res.Deep = toDeep(oc.Deep)
		return res
	}
	if oc.Empty {
		res.Verdict, res.Summary = "empty", "nothing reviewable"
		return res
	}
	res.DiffOnly = oc.DiffOnly
	res.Verdict, res.Summary, res.Body = oc.Result.Verdict, oc.Result.Summary, oc.Output.Body
	res.Parts, res.Rounds, res.ToolCalls = oc.Parts, oc.Stats.Rounds, oc.Stats.ToolCalls
	res.PromptTokens, res.OutputTokens, res.Unverified = oc.Stats.PromptTokens, oc.Stats.OutputTokens, oc.Result.Unverified
	posted := map[string]bool{}
	for _, e := range oc.Output.Entries {
		posted[fmt.Sprintf("%s:%d", e.Path, e.Line)] = true
	}
	n := 0
	seen := map[string]bool{}
	for _, c := range oc.Result.Comments {
		key := fmt.Sprintf("%s:%d", c.Path, c.Line)
		if seen[key] {
			continue
		}
		seen[key] = true
		n++
		res.Findings = append(res.Findings, RunFinding{ID: fmt.Sprintf("rd-%d", n), Path: c.Path, Line: c.Line, Severity: c.Severity, Body: c.Body, Dropped: !posted[key], Draw: c.FirstDraw, Draws: c.Draws, OfDraws: c.OfDraws})
	}
	for i, c := range oc.Rejected {
		res.Rejected = append(res.Rejected, RunFinding{ID: fmt.Sprintf("rej-%d", i+1), Path: c.Path, Line: c.Line, Severity: c.Severity, Body: c.Body})
	}
	return res
}

type PRScore struct {
	Ref        string   `json:"ref"`
	Valid      int      `json:"valid"`
	Hit        int      `json:"hit"`
	HitDet     int      `json:"hit_det"`
	Invalid    int      `json:"invalid"`
	Reproduced int      `json:"reproduced"`
	Posted     int      `json:"posted"`
	Unmatched  int      `json:"unmatched"`
	FalseAlarm int      `json:"false_alarm"`
	Quality    int      `json:"quality"`
	QualityHit int      `json:"quality_hit"`
	Unscored   int      `json:"unscored"`
	Unjudged   int      `json:"unjudged,omitempty"`
	Dropped    int      `json:"dropped"`
	Took       string   `json:"took"`
	ToolCalls  int      `json:"tool_calls"`
	Output     int      `json:"output_tokens"`
	Error      string   `json:"error,omitempty"`
	DiffOnly   bool     `json:"diff_only,omitempty"`
	Hits       []string `json:"hits,omitempty"`
	Misses     []string `json:"misses,omitempty"`
}

type Score struct {
	Label string    `json:"label"`
	Model string    `json:"model"`
	Judge string    `json:"judge,omitempty"`
	PRs   []PRScore `json:"prs"`
	Total PRScore   `json:"total"`
}

func LoadRun(dir Dir, label string) ([]*RunResult, error) {
	var out []*RunResult
	root := filepath.Join(dir.RunsDir(), label)
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") || e.Name() == "score.json" {
			continue
		}
		var r RunResult
		if err := readJSON(filepath.Join(root, e.Name()), &r); err != nil {
			return nil, err
		}
		out = append(out, &r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Ref() < out[j].Ref() })
	return out, nil
}

func scoredFindings(dir Dir, label, setName string) (map[string]map[string]bool, error) {
	if setName == "" {
		b, err := os.ReadFile(filepath.Join(dir.RunsDir(), label, "set"))
		if err != nil {
			return nil, nil
		}
		setName = strings.TrimSpace(string(b))
	}
	set, err := dir.LoadSet(setName)
	if err != nil {
		return nil, err
	}
	out := map[string]map[string]bool{}
	for _, e := range set {
		if len(e.Findings) == 0 {
			continue
		}
		ids := map[string]bool{}
		for _, id := range e.Findings {
			ids[id] = true
		}
		out[fmt.Sprintf("%s#%d", e.Repo, e.Number)] = ids
	}
	return out, nil
}

func ScoreRun(ctx context.Context, llm *ollama.Client, dir Dir, label, setName string, log *slog.Logger) (*Score, error) {
	runs, err := LoadRun(dir, label)
	if err != nil {
		return nil, err
	}
	chosen, err := scoredFindings(dir, label, setName)
	if err != nil {
		return nil, err
	}
	judged, haveMatches, err := loadMatches(dir, label)
	if err != nil {
		return nil, err
	}
	sc := &Score{Label: label}
	if haveMatches {
		sc.Judge = "matches"
	} else if llm != nil {
		sc.Judge = llm.Model()
	}
	var triage strings.Builder
	for _, r := range runs {
		sc.Model = r.Model
		g, err := dir.LoadGolden(r.Repo, r.Number)
		if err != nil {
			return nil, err
		}
		ps := PRScore{Ref: r.Ref(), Error: r.Error, DiffOnly: r.DiffOnly, Took: r.Took.Round(time.Second).String(), ToolCalls: r.ToolCalls, Output: r.OutputTokens}
		reads, err := dir.LoadReads(r.Repo, r.Number)
		if err != nil {
			return nil, err
		}
		kn := knownBugs(g, reads)
		golden := kn.findings
		var posted []RunFinding
		for _, f := range r.Findings {
			if f.Dropped {
				ps.Dropped++
			}
			posted = append(posted, f)
		}
		ps.Posted = len(posted)
		matched := map[string]string{}
		also := map[string][]string{}
		var pairs []pair
		switch {
		case haveMatches:
			for _, p := range candidatePairs(r.Ref(), kn, posted) {
				same, ok := judged[matchKey(p.PR, p.Reference, p.Candidate)]
				if !ok {
					ps.Unjudged++
				}
				if same {
					pairs = append(pairs, pair{Reference: p.Reference, Candidate: p.Candidate})
				}
			}
		case llm != nil:
			pairs, err = judge(ctx, llm, golden, posted)
			if err != nil {
				log.Warn("judge failed, using deterministic matches only", "pr", r.Ref(), "err", err)
			}
		}
		for _, p := range pairs {
			if _, ok := matched[p.Reference]; !ok {
				matched[p.Reference] = p.Candidate
			} else if haveMatches {
				also[p.Reference] = append(also[p.Reference], p.Candidate)
			}
		}
		det := map[string]string{}
		for _, gf := range golden {
			for _, rf := range posted {
				if kn.near(gf, rf.Path, rf.Line) {
					det[gf.ID] = rf.ID
					break
				}
			}
		}
		usedCandidates := map[string]bool{}
		for _, group := range groupGolden(golden) {
			hit, hitDet := false, false
			for _, gf := range group {
				if cand, ok := matched[gf.ID]; ok {
					usedCandidates[cand] = true
					for _, c := range also[gf.ID] {
						usedCandidates[c] = true
					}
					hit = true
				}
				if _, ok := det[gf.ID]; ok {
					hitDet = true
				}
			}
			if ids := chosen[r.Ref()]; ids != nil && group[0].Verdict == "valid" && !ids[group[0].ID] {
				ps.Unscored++
				continue
			}
			switch group[0].Verdict {
			case "valid":
				ps.Valid++
				quality := kn.severity[group[0].ID] == "quality"
				if quality {
					ps.Quality++
				}
				title := firstLine(group[0].Body)
				if hit {
					ps.Hit++
					if quality {
						ps.QualityHit++
					}
					ps.Hits = append(ps.Hits, title)
				} else {
					ps.Misses = append(ps.Misses, title)
				}
				if hitDet {
					ps.HitDet++
				}
			case "invalid":
				ps.Invalid++
				if hit {
					ps.Reproduced++
				}
			}
		}
		for _, rf := range posted {
			if !usedCandidates[rf.ID] {
				ps.Unmatched++
				if kn.inClean(rf.Path, rf.Line) {
					ps.FalseAlarm++
				}
				fmt.Fprintf(&triage, "## %s %s:%d (%s) [%s]\n\n%s\n\n", r.Ref(), rf.Path, rf.Line, rf.Severity, rf.ID, rf.Body)
			}
		}
		sc.PRs = append(sc.PRs, ps)
		sc.Total.Valid += ps.Valid
		sc.Total.Hit += ps.Hit
		sc.Total.HitDet += ps.HitDet
		sc.Total.Invalid += ps.Invalid
		sc.Total.Reproduced += ps.Reproduced
		sc.Total.Posted += ps.Posted
		sc.Total.Unmatched += ps.Unmatched
		sc.Total.FalseAlarm += ps.FalseAlarm
		sc.Total.Quality += ps.Quality
		sc.Total.QualityHit += ps.QualityHit
		sc.Total.Unscored += ps.Unscored
		sc.Total.Unjudged += ps.Unjudged
		sc.Total.Dropped += ps.Dropped
		sc.Total.ToolCalls += ps.ToolCalls
		sc.Total.Output += ps.Output
	}
	var took time.Duration
	for _, r := range runs {
		took += r.Took
	}
	sc.Total.Ref = "total"
	sc.Total.Took = took.Round(time.Second).String()
	if err := writeJSON(filepath.Join(dir.RunsDir(), label, "score.json"), sc); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(dir.RunsDir(), label, "triage.md"), []byte(triage.String()), 0o644); err != nil {
		return nil, err
	}
	return sc, nil
}

func LoadScore(dir Dir, label string) (*Score, error) {
	var sc Score
	err := readJSON(filepath.Join(dir.RunsDir(), label, "score.json"), &sc)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("run %s has not been scored", label)
	}
	return &sc, err
}

func PrintScore(w io.Writer, sc *Score) {
	fmt.Fprintf(w, "run %s  model %s  judge %s\n\n", sc.Label, sc.Model, sc.Judge)
	fmt.Fprintf(w, "%-40s %5s %5s %5s %6s %6s %6s %5s %8s %6s\n", "pr", "valid", "hit", "det", "inval", "repro", "posted", "unmat", "took", "tools")
	rows := append(append([]PRScore{}, sc.PRs...), sc.Total)
	for _, p := range rows {
		ref := p.Ref
		if p.Error != "" {
			ref += " (failed)"
		} else if p.DiffOnly {
			ref += " (diff only)"
		}
		fmt.Fprintf(w, "%-40s %5d %5d %5d %6d %6d %6d %5d %8s %6d\n", ref, p.Valid, p.Hit, p.HitDet, p.Invalid, p.Reproduced, p.Posted, p.Unmatched, p.Took, p.ToolCalls)
	}
	if sc.Total.Valid > 0 {
		fmt.Fprintf(w, "\nrecall %.0f%% (%d/%d valid findings)", 100*float64(sc.Total.Hit)/float64(sc.Total.Valid), sc.Total.Hit, sc.Total.Valid)
	}
	if d := sc.Total.Valid - sc.Total.Quality; sc.Total.Quality > 0 && d > 0 {
		fmt.Fprintf(w, "  defects %.0f%% (%d/%d)  quality %d/%d", 100*float64(sc.Total.Hit-sc.Total.QualityHit)/float64(d), sc.Total.Hit-sc.Total.QualityHit, d, sc.Total.QualityHit, sc.Total.Quality)
	}
	if sc.Total.Invalid > 0 {
		fmt.Fprintf(w, "  reproduced noise %d/%d", sc.Total.Reproduced, sc.Total.Invalid)
	}
	fmt.Fprintf(w, "  unmatched %d of %d posted", sc.Total.Unmatched, sc.Total.Posted)
	if sc.Total.FalseAlarm > 0 {
		fmt.Fprintf(w, "  (%d in code a reader confirmed clean)", sc.Total.FalseAlarm)
	}
	fmt.Fprintln(w)
	if sc.Total.Unjudged > 0 {
		fmt.Fprintf(w, "%d same-file pairs have no judgement and count as no match; run bench pairs\n", sc.Total.Unjudged)
	}
}

func PrintCompare(w io.Writer, a, b *Score) {
	fmt.Fprintf(w, "%-40s %-16s %-16s\n", "pr", a.Label, b.Label)
	bm := map[string]PRScore{}
	for _, p := range b.PRs {
		bm[p.Ref] = p
	}
	cell := func(p PRScore) string {
		return fmt.Sprintf("%d/%d +%d ~%d %s", p.Hit, p.Valid, p.Unmatched, p.Reproduced, p.Took)
	}
	for _, p := range a.PRs {
		fmt.Fprintf(w, "%-40s %-16s %-16s\n", p.Ref, cell(p), cell(bm[p.Ref]))
	}
	fmt.Fprintf(w, "%-40s %-16s %-16s\n", "total", cell(a.Total), cell(b.Total))
	fmt.Fprintln(w, "\ncells: hit/valid +unmatched ~reproduced-noise took")
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return truncate(strings.TrimLeft(s, "#* "), 100)
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

func toDeep(cs []review.Comment) []DeepFinding {
	var out []DeepFinding
	for _, c := range cs {
		out = append(out, DeepFinding{Path: c.Path, Line: c.Line, Quote: c.Quote, Title: c.Title, Severity: c.Severity, Body: c.Body, Source: c.Source, Draws: c.Draws, OfDraws: c.OfDraws, First: c.FirstDraw})
	}
	return out
}

func fromDeep(ds []DeepFinding) []review.Comment {
	var out []review.Comment
	for _, d := range ds {
		out = append(out, review.Comment{Path: d.Path, Line: d.Line, Quote: d.Quote, Title: d.Title, Severity: d.Severity, Body: d.Body, Source: d.Source, Draws: d.Draws, OfDraws: d.OfDraws, FirstDraw: d.First})
	}
	return out
}

func mergeUnitsPhase(res, pre *RunResult) {
	res.Calls = append(append([]ollama.Call{}, pre.Calls...), res.Calls...)
	res.Took += pre.Took
	res.OutputTokens += pre.OutputTokens
	if res.Timing != nil && pre.Timing != nil {
		res.Timing.Units = pre.Timing.Units
		res.Timing.UnitsSkipped = pre.Timing.UnitsSkipped
		res.Timing.UnitsCount, res.Timing.UnitsCalls = pre.Timing.UnitsCount, pre.Timing.UnitsCalls
		res.Timing.UnitsFound = pre.Timing.UnitsFound
		res.BudgetHit = res.Timing.BudgetHit()
	}
	pre.Calls, pre.Deep = nil, nil
	res.UnitsPhase = pre
}

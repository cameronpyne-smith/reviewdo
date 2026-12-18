package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/cameronpyne-smith/reviewdo/internal/bench"
	"github.com/cameronpyne-smith/reviewdo/internal/chains"
	"github.com/cameronpyne-smith/reviewdo/internal/config"
	"github.com/cameronpyne-smith/reviewdo/internal/ollama"
	"github.com/cameronpyne-smith/reviewdo/internal/poller"
)

const benchUsage = `Usage: reviewdo bench [-dir bench] <command>

Commands:
  mine -authors a,b [-org o]       collect pull requests with Copilot reviews into the pool
  label [-since d] [-relabel] [-from dir] [-self-marker text] [-no-model] [-new]
                                   build golden files and label review findings from the author's replies
  dedupe [-since d] [-only owner/repo#N]
                                   mark golden findings that repeat an earlier one so each problem scores once
  propose [-since d] [-n 10] [-include owner/repo#N,...] [-write]
                                   propose a smoke set from the labelled pool
  run -label l [-set smoke.json] [-only owner/repo#N] [-units path:line,...] [-budget d] [-model m] [-think v]
      [-overlay review.json] [-deep-only] [-phase units|rest] [-units-from l] [-no-score]
      [-chains] [-chain-cap 60000] [-chain-siblings=false] [-chain-sandbox docker|none]
                                   review every PR in the set at the commit Copilot reviewed
  score -label l [-set s.json]     score a run against the golden files, counting only the findings the set names
  pairs -label l                   write the same-file pairs of known findings and posted comments that have no judgement in matches.jsonl
  verify -from l1,l2 -label l [-sample 40] [-seed 1] [-prompt file] [-only owner/repo#N] [-list]
                                   run the verifier over a run's findings and score its verdicts against the golden files
  export -out dir [-since d] [-refresh]
                                   write every pull request since a date, with reviews, threads, commits and diffs, to a directory
  fetch [-set smoke.json] [-repos owner/repo,...] [-labelled]
                                   clone the set's repositories and fetch each pull request's reviewed commit, or fetch every branch of the named repositories
  report -label l [-against l2]    print a run's score, optionally beside another run
`

func benchCmd(ctx context.Context, cfgPath string, args []string, log *slog.Logger) error {
	fs := flag.NewFlagSet("bench", flag.ExitOnError)
	dirFlag := fs.String("dir", "bench", "benchmark data directory")
	runsFlag := fs.String("runs", "", "directory for run results (default <dir>/runs)")
	fs.Usage = func() { fmt.Fprint(os.Stderr, benchUsage) }
	fs.Parse(args)
	if fs.NArg() == 0 {
		fs.Usage()
		return errors.New("bench: command required")
	}
	dir := bench.Dir{Root: *dirFlag, Runs: *runsFlag}
	sub, rest := fs.Arg(0), fs.Args()[1:]
	switch sub {
	case "mine":
		return benchMine(ctx, cfgPath, dir, rest, log)
	case "label":
		return benchLabel(ctx, cfgPath, dir, rest, log)
	case "dedupe":
		return benchDedupe(ctx, cfgPath, dir, rest, log)
	case "propose":
		return benchPropose(dir, rest)
	case "run":
		return benchRun(ctx, cfgPath, dir, rest, log)
	case "verify":
		return benchVerify(ctx, cfgPath, dir, rest, log)
	case "export":
		return benchExport(ctx, cfgPath, rest, log)
	case "fetch":
		return benchFetch(ctx, cfgPath, dir, rest, log)
	case "score":
		return benchScore(ctx, cfgPath, dir, rest, log)
	case "pairs":
		return benchPairs(dir, rest)
	case "report":
		return benchReport(dir, rest)
	}
	fs.Usage()
	return fmt.Errorf("bench: unknown command %q", sub)
}

func llmFlags(fs *flag.FlagSet) (model, think *string) {
	return fs.String("model", "", "override ollama.model"), fs.String("think", "", "override ollama.think")
}

func withOverrides(a *app, model, think string) *ollama.Client {
	if model == "" && think == "" {
		return a.llm
	}
	o := a.cfg.Ollama
	if model != "" {
		o.Model = model
	}
	if think != "" {
		o.Think = config.ParseThink(think)
	}
	return ollama.New(o.URL, o.Model, o.NumCtx, o.NumPredict, o.Temperature, o.Think.Value(), o.Timeout.Duration)
}

func parseDate(s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	return time.Parse("2006-01-02", s)
}

func benchMine(ctx context.Context, cfgPath string, dir bench.Dir, args []string, log *slog.Logger) error {
	fs := flag.NewFlagSet("bench mine", flag.ExitOnError)
	authors := fs.String("authors", "", "comma-separated GitHub logins whose PRs to mine")
	prs := fs.String("prs", "", "comma-separated owner/repo#N to mine regardless of author")
	org := fs.String("org", "", "organisation to search (default: owner of the first configured repo)")
	refresh := fs.Bool("refresh", false, "refetch PRs already in the pool")
	fs.Parse(args)
	if *authors == "" && *prs == "" {
		return errors.New("bench mine: -authors or -prs is required")
	}
	var entries []bench.SetEntry
	for _, ref := range strings.Split(*prs, ",") {
		if ref == "" {
			continue
		}
		repo, num, err := poller.ParseRef(ref)
		if err != nil {
			return err
		}
		entries = append(entries, bench.SetEntry{Repo: repo, Number: num})
	}
	var logins []string
	for _, a := range strings.Split(*authors, ",") {
		if a != "" {
			logins = append(logins, a)
		}
	}
	a, err := setup(ctx, cfgPath)
	if err != nil {
		return err
	}
	if *org == "" {
		*org, _, _ = strings.Cut(a.cfg.Repos[0].Name, "/")
	}
	return bench.Mine(ctx, a.gh, dir, bench.MineOptions{Org: *org, Authors: logins, PRs: entries, Refresh: *refresh}, log)
}

func benchVerify(ctx context.Context, cfgPath string, dir bench.Dir, args []string, log *slog.Logger) error {
	fs := flag.NewFlagSet("bench verify", flag.ExitOnError)
	from := fs.String("from", "", "comma-separated run labels whose findings to verify")
	label := fs.String("label", "", "name for this verification run")
	only := fs.String("only", "", "only this PR (owner/repo#N)")
	sample := fs.Int("sample", 40, "how many findings that match no golden finding to include")
	seed := fs.Int64("seed", 1, "seed for the sample")
	prompt := fs.String("prompt", "", "file whose text replaces the verifier system prompt")
	list := fs.Bool("list", false, "print the selected findings and exit")
	model, think := llmFlags(fs)
	fs.Parse(args)
	if *from == "" || *label == "" {
		return errors.New("bench verify: -from and -label are required")
	}
	a, err := setup(ctx, cfgPath)
	if err != nil {
		return err
	}
	return bench.Verify(ctx, a.cfg, a.gh, withOverrides(a, *model, *think), dir, a.slug, bench.VerifyOptions{From: strings.Split(*from, ","), Label: *label, Only: *only, Sample: *sample, Seed: *seed, Prompt: *prompt, List: *list}, log)
}

func benchExport(ctx context.Context, cfgPath string, args []string, log *slog.Logger) error {
	fs := flag.NewFlagSet("bench export", flag.ExitOnError)
	out := fs.String("out", "", "directory to write the export to")
	since := fs.String("since", "", "only PRs created on or after this date (YYYY-MM-DD)")
	refresh := fs.Bool("refresh", false, "refetch PRs already exported")
	fs.Parse(args)
	if *out == "" {
		return errors.New("bench export: -out is required")
	}
	s, err := parseDate(*since)
	if err != nil {
		return err
	}
	a, err := setup(ctx, cfgPath)
	if err != nil {
		return err
	}
	return bench.Export(ctx, a.gh, bench.ExportOptions{Out: *out, Since: s, Refresh: *refresh}, log)
}

func benchFetch(ctx context.Context, cfgPath string, dir bench.Dir, args []string, log *slog.Logger) error {
	fs := flag.NewFlagSet("bench fetch", flag.ExitOnError)
	set := fs.String("set", "smoke.json", "set file in the bench directory")
	repos := fs.String("repos", "", "instead of a set, fetch every branch of these repositories (owner/repo,...)")
	labelled := fs.Bool("labelled", false, "instead of a set, fetch the commit of every valid finding in the labelled files")
	workers := fs.Int("workers", 4, "repositories fetched at once with -labelled")
	fs.Parse(args)
	a, err := setup(ctx, cfgPath)
	if err != nil {
		return err
	}
	if *labelled {
		return bench.FetchLabelled(ctx, a.gh, dir, *workers, log)
	}
	if *repos != "" {
		return bench.FetchRepos(ctx, a.gh, dir, splitList(*repos), log)
	}
	return bench.Fetch(ctx, a.gh, dir, *set, log)
}

func benchLabel(ctx context.Context, cfgPath string, dir bench.Dir, args []string, log *slog.Logger) error {
	fs := flag.NewFlagSet("bench label", flag.ExitOnError)
	since := fs.String("since", "", "only PRs reviewed on or after this date (YYYY-MM-DD)")
	relabel := fs.Bool("relabel", false, "relabel findings that already have a verdict")
	only := fs.String("only", "", "only this PR (owner/repo#N)")
	from := fs.String("from", "", "read pull requests from this export directory, not the pool")
	marker := fs.String("self-marker", "", "text that starts every review and comment written by the authors' own review tool")
	noModel := fs.Bool("no-model", false, "leave findings the rules cannot decide without a verdict")
	fresh := fs.Bool("new", false, "skip pull requests that already have a golden file")
	model, think := llmFlags(fs)
	fs.Parse(args)
	s, err := parseDate(*since)
	if err != nil {
		return err
	}
	a, err := setup(ctx, cfgPath)
	if err != nil {
		return err
	}
	return bench.Label(ctx, withOverrides(a, *model, *think), dir, bench.LabelOptions{Since: s, Relabel: *relabel, Only: *only, From: *from, SelfMarker: *marker, NoModel: *noModel, New: *fresh}, log)
}

func benchPropose(dir bench.Dir, args []string) error {
	fs := flag.NewFlagSet("bench propose", flag.ExitOnError)
	since := fs.String("since", "2026-03-05", "only PRs reviewed on or after this date")
	n := fs.Int("n", 10, "number of PRs")
	include := fs.String("include", "", "comma-separated owner/repo#N to always include")
	write := fs.Bool("write", false, "write the proposal to smoke.json")
	fs.Parse(args)
	s, err := parseDate(*since)
	if err != nil {
		return err
	}
	var inc []bench.SetEntry
	for _, ref := range strings.Split(*include, ",") {
		if ref == "" {
			continue
		}
		repo, num, err := poller.ParseRef(ref)
		if err != nil {
			return err
		}
		inc = append(inc, bench.SetEntry{Repo: repo, Number: num})
	}
	goldens, err := dir.Goldens()
	if err != nil {
		return err
	}
	set := bench.Propose(goldens, bench.ProposeOptions{Since: s, Count: *n, Include: inc}, os.Stdout)
	if *write {
		return dir.SaveSet("smoke.json", set)
	}
	return nil
}

func benchRun(ctx context.Context, cfgPath string, dir bench.Dir, args []string, log *slog.Logger) error {
	fs := flag.NewFlagSet("bench run", flag.ExitOnError)
	label := fs.String("label", "", "run label (directory under runs/)")
	set := fs.String("set", "smoke.json", "set file under the bench directory")
	only := fs.String("only", "", "only this PR (owner/repo#N)")
	budget := fs.Duration("budget", 0, "override review.time_budget")
	units := fs.String("units", "", "deep pass only, on the functions containing these path:line entries")
	overlay := fs.String("overlay", "", "JSON file of review settings applied over the configuration")
	deepOnly := fs.Bool("deep-only", false, "deep pass on every unit, without the whole-PR pass or the synthesis")
	phase := fs.String("phase", "", "units: stop after the units pass and save its findings; rest: skip it and use -units-from")
	unitsFrom := fs.String("units-from", "", "label of a -phase units run to take the units findings from")
	noScore := fs.Bool("no-score", false, "do not score the run")
	def := chains.DefaultOptions()
	useChains := fs.Bool("chains", false, "cut the change into chains of logic for the units pass")
	chainCap := fs.Int("chain-cap", def.Cap, "target size of one chain unit in bytes, 0 for none")
	chainSiblings := fs.Bool("chain-siblings", def.Siblings, "show other changed code that uses a changed field in the unit")
	chainSandbox := fs.String("chain-sandbox", chains.SandboxDocker, "run indexers in docker with networking off, or none to run them directly")
	model, think := llmFlags(fs)
	fs.Parse(args)
	if *label == "" {
		return errors.New("bench run: -label is required")
	}
	a, err := setup(ctx, cfgPath)
	if err != nil {
		return err
	}
	if *phase != "" && *phase != "units" && *phase != "rest" {
		return fmt.Errorf("bench run: -phase must be units or rest, not %q", *phase)
	}
	if *phase == "rest" && *unitsFrom == "" {
		return errors.New("bench run: -phase rest needs -units-from")
	}
	if *overlay != "" {
		if err := a.cfg.ApplyReviewOverlay(*overlay); err != nil {
			return err
		}
	}
	llm := withOverrides(a, *model, *think)
	var chainSet *poller.ChainSettings
	if *useChains {
		x, err := defaultIndexer(*chainSandbox)
		if err != nil {
			return err
		}
		opt := def
		opt.Cap, opt.Siblings = *chainCap, *chainSiblings
		chainSet = &poller.ChainSettings{Options: opt, Indexer: x}
	}
	if err := bench.Run(ctx, a.cfg, a.gh, llm, dir, a.slug, bench.RunOptions{Set: *set, Label: *label, Only: *only, Units: splitList(*units), Budget: *budget, DeepOnly: *deepOnly, Phase: *phase, UnitsFrom: *unitsFrom, Chains: chainSet}, log); err != nil {
		return err
	}
	if *noScore || *phase == "units" {
		return nil
	}
	sc, err := bench.ScoreRun(ctx, llm, dir, *label, *set, log)
	if err != nil {
		return err
	}
	bench.PrintScore(os.Stdout, sc)
	return nil
}

func benchDedupe(ctx context.Context, cfgPath string, dir bench.Dir, args []string, log *slog.Logger) error {
	fs := flag.NewFlagSet("bench dedupe", flag.ExitOnError)
	since := fs.String("since", "", "only PRs reviewed on or after this date (YYYY-MM-DD)")
	only := fs.String("only", "", "only this PR (owner/repo#N)")
	model, think := llmFlags(fs)
	fs.Parse(args)
	t, err := parseDate(*since)
	if err != nil {
		return err
	}
	a, err := setup(ctx, cfgPath)
	if err != nil {
		return err
	}
	return bench.Dedupe(ctx, withOverrides(a, *model, *think), dir, bench.DedupeOptions{Since: t, Only: *only}, log)
}

func benchScore(ctx context.Context, cfgPath string, dir bench.Dir, args []string, log *slog.Logger) error {
	fs := flag.NewFlagSet("bench score", flag.ExitOnError)
	label := fs.String("label", "", "run label")
	set := fs.String("set", "", "set file naming the findings to score (default: the set the run used)")
	model, think := llmFlags(fs)
	fs.Parse(args)
	if *label == "" {
		return errors.New("bench score: -label is required")
	}
	a, err := setup(ctx, cfgPath)
	if err != nil {
		return err
	}
	sc, err := bench.ScoreRun(ctx, withOverrides(a, *model, *think), dir, *label, *set, log)
	if err != nil {
		return err
	}
	bench.PrintScore(os.Stdout, sc)
	return nil
}

func benchPairs(dir bench.Dir, args []string) error {
	fs := flag.NewFlagSet("bench pairs", flag.ExitOnError)
	label := fs.String("label", "", "run label")
	fs.Parse(args)
	if *label == "" {
		return errors.New("bench pairs: -label is required")
	}
	total, unjudged, err := bench.WritePairs(dir, *label)
	if err != nil {
		return err
	}
	fmt.Printf("%d same-file pairs, %d without a judgement written to pairs.jsonl\n", total, unjudged)
	return nil
}

func benchReport(dir bench.Dir, args []string) error {
	fs := flag.NewFlagSet("bench report", flag.ExitOnError)
	label := fs.String("label", "", "run label")
	against := fs.String("against", "", "second run label to compare with")
	fs.Parse(args)
	if *label == "" {
		return errors.New("bench report: -label is required")
	}
	sc, err := bench.LoadScore(dir, *label)
	if err != nil {
		return err
	}
	if *against == "" {
		bench.PrintScore(os.Stdout, sc)
		return nil
	}
	other, err := bench.LoadScore(dir, *against)
	if err != nil {
		return err
	}
	bench.PrintCompare(os.Stdout, sc, other)
	return nil
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

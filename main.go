package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/cameronpyne-smith/reviewdo/internal/chains"
	"github.com/cameronpyne-smith/reviewdo/internal/config"
	"github.com/cameronpyne-smith/reviewdo/internal/diff"
	"github.com/cameronpyne-smith/reviewdo/internal/github"
	"github.com/cameronpyne-smith/reviewdo/internal/gitrepo"
	"github.com/cameronpyne-smith/reviewdo/internal/ollama"
	"github.com/cameronpyne-smith/reviewdo/internal/poller"
	"github.com/cameronpyne-smith/reviewdo/internal/review"
	"github.com/cameronpyne-smith/reviewdo/internal/state"
)

const usage = `Usage: reviewdo [-config path] [-v] <command>

Commands:
  run                      poll configured repositories and review pull requests (default)
  check                    verify key, GitHub access, installation repos and Ollama
  clone                    clone every configured repository into clone_dir now
  pulls owner/repo         list open pull requests
  reviews owner/repo#N     print the reviews already on a pull request
  review owner/repo#N      review one pull request and print the result
  review -post owner/repo#N
                           review one pull request and post it to GitHub
  review -model m -think v owner/repo#N
                           review with a different model or thinking setting
  units -dir checkout -base sha -head sha [-question contract|inputs|exits]
                           print each unit call for a local checkout as a line of JSON, without the model
  chains -dir checkout -base sha -head sha [-cap bytes] [-callers n] [-bridge] [-sandbox docker|none]
                           print the change cut into chains of logic as lines of JSON, without the model
`

func main() {
	fs := flag.NewFlagSet("reviewdo", flag.ExitOnError)
	cfgPath := fs.String("config", "/etc/reviewdo/config.json", "config file")
	verbose := fs.Bool("v", false, "debug logging")
	fs.Usage = func() { fmt.Fprint(os.Stderr, usage) }
	fs.Parse(os.Args[1:])

	level := slog.LevelInfo
	if *verbose {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))

	cmd := "run"
	if fs.NArg() > 0 {
		cmd = fs.Arg(0)
	}
	args := fs.Args()
	if len(args) > 0 {
		args = args[1:]
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	var err error
	switch cmd {
	case "run":
		err = run(ctx, *cfgPath, log)
	case "check":
		err = check(ctx, *cfgPath)
	case "clone":
		err = cloneAll(ctx, *cfgPath, log)
	case "pulls":
		err = listPulls(ctx, *cfgPath, args)
	case "reviews":
		err = showReviews(ctx, *cfgPath, args)
	case "review":
		err = reviewOne(ctx, *cfgPath, args, log)
	case "units":
		err = exportUnits(ctx, args)
	case "chains":
		err = exportChains(ctx, args, log)
	case "bench":
		err = benchCmd(ctx, *cfgPath, args, log)
	default:
		fs.Usage()
		os.Exit(2)
	}
	if err != nil && !errors.Is(err, context.Canceled) {
		log.Error("fatal", "err", err)
		os.Exit(1)
	}
}

type app struct {
	cfg  *config.Config
	gh   *github.Client
	llm  *ollama.Client
	slug string
}

func setup(ctx context.Context, cfgPath string) (*app, error) {
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return nil, err
	}
	key, err := github.LoadPrivateKey(cfg.PrivateKeyPath)
	if err != nil {
		return nil, err
	}
	gh := github.New(key, cfg.AppID, cfg.InstallationID)
	ga, err := gh.App(ctx)
	if err != nil {
		return nil, fmt.Errorf("authenticate as app: %w", err)
	}
	o := cfg.Ollama
	llm := ollama.New(o.URL, o.Model, o.NumCtx, o.NumPredict, o.Temperature, o.Think.Value(), o.Timeout.Duration)
	return &app{cfg: cfg, gh: gh, llm: llm, slug: ga.Slug}, nil
}

func run(ctx context.Context, cfgPath string, log *slog.Logger) error {
	a, err := setup(ctx, cfgPath)
	if err != nil {
		return err
	}
	st, existed, err := state.Load(a.cfg.StatePath)
	if err != nil {
		return fmt.Errorf("load state: %w", err)
	}
	cs, err := chainSettings(a.cfg)
	if err != nil {
		return err
	}
	log.Info("starting", "app", a.slug, "model", a.cfg.Ollama.Model, "repos", len(a.cfg.Repos), "interval", a.cfg.PollInterval.Duration, "state", a.cfg.StatePath)
	return poller.New(a.cfg, a.gh, a.llm, st, !existed, a.slug, cs, log).Run(ctx)
}

func cloneAll(ctx context.Context, cfgPath string, log *slog.Logger) error {
	a, err := setup(ctx, cfgPath)
	if err != nil {
		return err
	}
	store := &gitrepo.Store{Dir: a.cfg.CloneDir, Token: a.gh.Token}
	repos := a.cfg.Repos
	if a.cfg.HasWildcard() {
		all, err := a.gh.InstallationRepositories(ctx)
		if err != nil {
			return err
		}
		var names []string
		for _, r := range all {
			if !r.Archived {
				names = append(names, r.FullName)
			}
		}
		repos = a.cfg.Resolve(names)
	}
	done, failed := 0, 0
	for _, r := range repos {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if store.Cloned(r.Name) {
			continue
		}
		start := time.Now()
		if _, err := store.Clone(ctx, r.Name); err != nil {
			failed++
			log.Error("clone failed", "repo", r.Name, "err", err)
			continue
		}
		done++
		log.Info("cloned", "repo", r.Name, "took", time.Since(start).Round(time.Second))
	}
	fmt.Printf("cloned %d of %d repositories, %d already present, %d failed\n", done, len(repos), len(repos)-done-failed, failed)
	if failed > 0 {
		return fmt.Errorf("%d clones failed", failed)
	}
	return nil
}

func check(ctx context.Context, cfgPath string) error {
	a, err := setup(ctx, cfgPath)
	if err != nil {
		return err
	}
	fmt.Printf("app:            %s (id %d)\n", a.slug, a.cfg.AppID)
	repos, err := a.gh.InstallationRepositories(ctx)
	if err != nil {
		return fmt.Errorf("installation %d: %w", a.cfg.InstallationID, err)
	}
	have := map[string]bool{}
	for _, r := range repos {
		have[strings.ToLower(r.FullName)] = true
	}
	fmt.Printf("installation:   %d, %d repositories accessible\n", a.cfg.InstallationID, len(repos))
	var problems []error
	for _, r := range a.cfg.Repos {
		if r.Wildcard() {
			n, archived, excluded := 0, 0, 0
			for _, ir := range repos {
				if strings.EqualFold(strings.SplitN(ir.FullName, "/", 2)[0], strings.SplitN(r.Name, "/", 2)[0]) {
					switch {
					case ir.Archived:
						archived++
					case a.cfg.Excluded(ir.FullName):
						excluded++
					default:
						n++
					}
				}
			}
			fmt.Printf("repo:           %s matches %d repositories (%d archived, %d excluded)\n", r.Name, n, archived, excluded)
			if n == 0 {
				problems = append(problems, fmt.Errorf("repo %s matches nothing", r.Name))
			}
			continue
		}
		if have[strings.ToLower(r.Name)] {
			fmt.Printf("repo:           %s ok\n", r.Name)
		} else {
			fmt.Printf("repo:           %s NOT accessible to this installation\n", r.Name)
			problems = append(problems, fmt.Errorf("repo %s not accessible", r.Name))
		}
	}
	mctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	models, err := a.llm.Models(mctx)
	if err != nil {
		return err
	}
	found := false
	for _, m := range models {
		if m == a.cfg.Ollama.Model || m == a.cfg.Ollama.Model+":latest" {
			found = true
		}
	}
	if found {
		fmt.Printf("ollama:         %s, model %s present\n", a.cfg.Ollama.URL, a.cfg.Ollama.Model)
	} else {
		fmt.Printf("ollama:         %s reachable, model %s NOT found (have: %s)\n", a.cfg.Ollama.URL, a.cfg.Ollama.Model, strings.Join(models, ", "))
		problems = append(problems, fmt.Errorf("model %s not found", a.cfg.Ollama.Model))
	}
	fmt.Printf("state:          %s\n", a.cfg.StatePath)
	if _, err := exec.LookPath("git"); err != nil {
		fmt.Printf("clone_dir:      %s but git is not installed\n", a.cfg.CloneDir)
		problems = append(problems, errors.New("git not found"))
	} else if err := os.MkdirAll(a.cfg.CloneDir, 0o755); err != nil {
		fmt.Printf("clone_dir:      %s not writable: %v\n", a.cfg.CloneDir, err)
		problems = append(problems, err)
	} else {
		fmt.Printf("clone_dir:      %s\n", a.cfg.CloneDir)
	}
	cs, err := chainSettings(a.cfg)
	if err != nil {
		return err
	}
	for _, t := range []struct{ name, file string }{{"index-cs", "bin/index-cs.dll"}, {"index-ts", "node_modules"}} {
		if _, err := os.Stat(filepath.Join(cs.Indexer.Tools, t.name, t.file)); err != nil {
			fmt.Printf("indexer:        %s NOT ready under %s, its files get the function-boundary cut\n", t.name, cs.Indexer.Tools)
		} else {
			fmt.Printf("indexer:        %s ready\n", t.name)
		}
	}
	if cs.Indexer.Sandbox == chains.SandboxDocker {
		dctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if err := exec.CommandContext(dctx, "docker", "info").Run(); err != nil {
			fmt.Printf("sandbox:        docker NOT reachable, no file is indexed\n")
			problems = append(problems, errors.New("docker not reachable"))
		} else {
			fmt.Printf("sandbox:        docker\n")
		}
	} else {
		fmt.Printf("sandbox:        none, indexers run directly\n")
	}
	return errors.Join(problems...)
}

func listPulls(ctx context.Context, cfgPath string, args []string) error {
	if len(args) != 1 || strings.Count(args[0], "/") != 1 {
		return errors.New("usage: reviewdo pulls owner/repo")
	}
	a, err := setup(ctx, cfgPath)
	if err != nil {
		return err
	}
	pulls, err := a.gh.ListOpenPulls(ctx, args[0])
	if err != nil {
		return err
	}
	for _, p := range pulls {
		draft := ""
		if p.Draft {
			draft = " (draft)"
		}
		fmt.Printf("#%-5d %-8s %-20s %s%s\n", p.Number, p.Head.SHA[:7], p.User.Login, p.Title, draft)
	}
	return nil
}

func showReviews(ctx context.Context, cfgPath string, args []string) error {
	if len(args) != 1 {
		return errors.New("usage: reviewdo reviews owner/repo#N")
	}
	repo, number, err := poller.ParseRef(args[0])
	if err != nil {
		return err
	}
	a, err := setup(ctx, cfgPath)
	if err != nil {
		return err
	}
	reviews, err := a.gh.ListReviews(ctx, repo, number)
	if err != nil {
		return err
	}
	comments, err := a.gh.ListReviewComments(ctx, repo, number)
	if err != nil {
		return err
	}
	for _, r := range reviews {
		if r.State == "COMMENTED" && strings.TrimSpace(r.Body) == "" {
			continue
		}
		fmt.Printf("=== %s  %s  %s  %s\n\n%s\n", r.User.Login, r.State, r.SubmittedAt.Local().Format("2006-01-02 15:04"), r.CommitID[:7], strings.TrimSpace(r.Body))
		for _, c := range comments {
			if c.PullRequestReviewID == r.ID {
				fmt.Printf("\n--- %s:%d\n%s\n", c.Path, c.Line, strings.TrimSpace(c.Body))
			}
		}
		fmt.Println()
	}
	return nil
}

func exportUnits(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("units", flag.ExitOnError)
	dir := fs.String("dir", "", "git checkout to read")
	base := fs.String("base", "", "base commit")
	head := fs.String("head", "", "head commit")
	question := fs.String("question", "contract", "contract, inputs or exits")
	fs.Parse(args)
	if *dir == "" || *base == "" || *head == "" || fs.NArg() != 0 {
		return errors.New("usage: reviewdo units -dir checkout -base sha -head sha [-question contract|inputs|exits]")
	}
	switch *question {
	case "contract", "inputs", "exits":
	default:
		return fmt.Errorf("unknown question %q", *question)
	}
	repo := gitrepo.Open(*dir, *head, *base)
	raw, err := repo.Diff(ctx)
	if err != nil {
		return fmt.Errorf("diff: %w", err)
	}
	units := review.Units(ctx, repo, diff.Parse(raw), config.DefaultIgnore, nil)
	enc := json.NewEncoder(os.Stdout)
	enc.SetEscapeHTML(false)
	for _, c := range review.UnitCalls(units, review.DrawSpec{Question: *question}) {
		if err := enc.Encode(c); err != nil {
			return err
		}
	}
	return nil
}

func reviewOne(ctx context.Context, cfgPath string, args []string, log *slog.Logger) error {
	fs := flag.NewFlagSet("review", flag.ExitOnError)
	post := fs.Bool("post", false, "post the review to GitHub instead of printing it")
	model := fs.String("model", "", "override ollama.model")
	think := fs.String("think", "", "override ollama.think (true, false or a level such as low)")
	fs.Parse(args)
	if fs.NArg() != 1 {
		return errors.New("usage: reviewdo review [-post] owner/repo#N")
	}
	repoName, number, err := poller.ParseRef(fs.Arg(0))
	if err != nil {
		return err
	}
	a, err := setup(ctx, cfgPath)
	if err != nil {
		return err
	}
	if *model != "" || *think != "" {
		o := a.cfg.Ollama
		if *model != "" {
			o.Model = *model
		}
		if *think != "" {
			o.Think = config.ParseThink(*think)
		}
		a.llm = ollama.New(o.URL, o.Model, o.NumCtx, o.NumPredict, o.Temperature, o.Think.Value(), o.Timeout.Duration)
	}
	repo := a.cfg.RepoFor(repoName)
	pull, err := a.gh.Pull(ctx, repoName, number)
	if err != nil {
		return err
	}
	cs, err := chainSettings(a.cfg)
	if err != nil {
		return err
	}
	p := poller.New(a.cfg, a.gh, a.llm, &state.State{}, false, a.slug, cs, log)
	p.DryRun = !*post
	return p.Review(ctx, repo, pull, "")
}

type stringList []string

func (l *stringList) String() string     { return strings.Join(*l, ",") }
func (l *stringList) Set(v string) error { *l = append(*l, v); return nil }

func defaultToolsDir() string {
	if v := os.Getenv("REVIEWDO_TOOLS"); v != "" {
		return v
	}
	if exe, err := os.Executable(); err == nil {
		if d := filepath.Join(filepath.Dir(exe), "tools"); dirExists(d) {
			return d
		}
	}
	return "tools"
}

func defaultIndexer(sandbox string) (chains.Indexer, error) {
	c, err := os.UserCacheDir()
	if err != nil {
		return chains.Indexer{}, err
	}
	x := chains.Indexer{Tools: defaultToolsDir(), Cache: filepath.Join(c, "reviewdo", "index"), Sandbox: sandbox}
	if home, err := os.UserHomeDir(); err == nil {
		x.Packages = []string{filepath.Join(home, ".nuget", "packages")}
	}
	return x, nil
}

func chainSettings(cfg *config.Config) (poller.ChainSettings, error) {
	c := cfg.Review.Chains
	x, err := defaultIndexer(c.Sandbox)
	if err != nil {
		return poller.ChainSettings{}, err
	}
	if c.Tools != "" {
		x.Tools = c.Tools
	}
	if c.Cache != "" {
		x.Cache = c.Cache
	}
	if len(c.Packages) > 0 {
		x.Packages = c.Packages
	}
	opt := chains.DefaultOptions()
	if c.Cap != nil {
		opt.Cap = *c.Cap
	}
	return poller.ChainSettings{Options: opt, Indexer: x}, nil
}

func dirExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

func exportChains(ctx context.Context, args []string, log *slog.Logger) error {
	def := chains.DefaultOptions()
	fs := flag.NewFlagSet("chains", flag.ExitOnError)
	dir := fs.String("dir", "", "git checkout to read")
	base := fs.String("base", "", "base commit")
	head := fs.String("head", "", "head commit")
	limit := fs.Int("cap", def.Cap, "target size of one unit in bytes, 0 for none")
	callers := fs.Int("callers", def.Callers, "levels of unchanged callers shown in full: 0, 1 or 2")
	callerLimit := fs.Int("caller-limit", def.CallerLimit, "unchanged callers shown in full per changed symbol")
	bridge := fs.Bool("bridge", false, "join two changed symbols that have one unchanged function between them")
	siblings := fs.Bool("siblings", def.Siblings, "show other changed code that reads or writes a changed field in the unit")
	sandbox := fs.String("sandbox", chains.SandboxDocker, "run indexers in docker with networking off, or none to run them directly")
	tools := fs.String("tools", defaultToolsDir(), "directory holding the indexers")
	cache := fs.String("cache", "", "directory for built indexes (default: the user cache directory)")
	noIndex := fs.Bool("no-index", false, "do not build or read an index; every file gets the plain cut")
	var packages, indexes stringList
	fs.Var(&packages, "packages", "directory of library packages for the C# indexer, repeatable (default ~/.nuget/packages)")
	fs.Var(&indexes, "index", "read this index file instead of building one, repeatable")
	fs.Parse(args)
	if *dir == "" || *base == "" || *head == "" || fs.NArg() != 0 {
		return errors.New("usage: reviewdo chains -dir checkout -base sha -head sha [-cap bytes] [-callers n] [-bridge] [-sandbox docker|none]")
	}
	repo := gitrepo.Open(*dir, *head, *base)
	raw, err := repo.Diff(ctx)
	if err != nil {
		return fmt.Errorf("diff: %w", err)
	}
	var files []*diff.File
	var paths []string
	for _, f := range diff.Parse(raw) {
		if !diff.Ignored(f.Path, config.DefaultIgnore) {
			files = append(files, f)
			paths = append(paths, f.Path)
		}
	}
	var loaded []*chains.Index
	switch {
	case *noIndex:
	case len(indexes) > 0:
		for _, p := range indexes {
			ix, err := chains.Load(p)
			if err != nil {
				return err
			}
			loaded = append(loaded, ix)
		}
	default:
		x, err := defaultIndexer(*sandbox)
		if err != nil {
			return err
		}
		x.Tools, x.Log = *tools, log.Info
		if *cache != "" {
			x.Cache = *cache
		}
		if len(packages) > 0 {
			x.Packages = packages
		}
		loaded = x.Indexes(ctx, *dir, *head, paths)
	}
	read := func(p string) (string, error) { return repo.ReadFile(ctx, p) }
	units, rest := chains.Build(chains.NewGraph(loaded...), files, read, review.TestPath, chains.Options{Cap: *limit, Callers: *callers, CallerLimit: *callerLimit, Bridge: *bridge, Siblings: *siblings})
	for _, p := range review.PlainUnits(ctx, repo, rest, nil) {
		label := fmt.Sprintf("### %s lines %d-%d\n", p.Path, p.Start, p.End)
		if p.Name != "" {
			label = fmt.Sprintf("### %s in %s lines %d-%d\n", p.Name, p.Path, p.Start, p.End)
		}
		text := label + p.Text
		units = append(units, chains.Unit{Kind: chains.KindPlain, Name: p.Name, Symbols: []chains.SymbolRef{{Path: p.Path, Name: p.Name, Start: p.Start, End: p.End, Changed: true}}, Seams: []chains.Seam{}, ChangedLines: p.Changed, Text: text, Bytes: len(text)})
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetEscapeHTML(false)
	for _, u := range units {
		if err := enc.Encode(u); err != nil {
			return err
		}
	}
	return nil
}

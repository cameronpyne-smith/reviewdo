package poller

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cameronpyne-smith/reviewdo/internal/config"
	"github.com/cameronpyne-smith/reviewdo/internal/diff"
	"github.com/cameronpyne-smith/reviewdo/internal/github"
	"github.com/cameronpyne-smith/reviewdo/internal/gitrepo"
	"github.com/cameronpyne-smith/reviewdo/internal/ollama"
	"github.com/cameronpyne-smith/reviewdo/internal/review"
	"github.com/cameronpyne-smith/reviewdo/internal/state"
)

type Poller struct {
	cfg      *config.Config
	gh       *github.Client
	llm      *ollama.Client
	store    *gitrepo.Store
	st       *state.State
	fresh    bool
	botSlug  string
	botLogin string
	mention  *regexp.Regexp
	log      *slog.Logger
	repos    []config.Repo
	private  map[string]bool
	lock     *turnLock
	DryRun   bool
	Units    []string
	Chains   *ChainSettings
	DeepOnly bool
	DeepStop bool
	PreDeep  *PreDeep
}

type PreDeep struct {
	Comments []review.Comment
}

type Timing struct {
	Units           time.Duration `json:"units"`
	Whole           time.Duration `json:"whole"`
	Rules           time.Duration `json:"rules"`
	Triage          time.Duration `json:"triage"`
	Verify          time.Duration `json:"verify"`
	Synthesis       time.Duration `json:"synthesis"`
	UnitsSkipped    int           `json:"units_calls_skipped"`
	PartsSkipped    int           `json:"parts_skipped"`
	PartsTimeForced int           `json:"parts_time_forced"`
	Unverified      int           `json:"unverified"`
	UnitsFound      int           `json:"units_found"`
	UnitsAfterTri   int           `json:"units_after_triage"`
	UnitsAfterVer   int           `json:"units_after_verify"`
	TriageIn        int           `json:"triage_in"`
	VerifyIn        int           `json:"verify_in"`
	UnitsCount      int           `json:"units_total"`
	UnitsCalls      int           `json:"units_calls"`
}

func (p *Poller) AcquireTurn() func() {
	return p.lock.acquire()
}

func (t Timing) BudgetHit() bool {
	return t.UnitsSkipped > 0 || t.PartsSkipped > 0 || t.PartsTimeForced > 0 || t.Unverified > 0
}

func countUnits(comments []review.Comment) int {
	n := 0
	for _, c := range comments {
		if c.Source == "units" {
			n++
		}
	}
	return n
}

var trustedAssociations = map[string]bool{"OWNER": true, "MEMBER": true, "COLLABORATOR": true}

func New(cfg *config.Config, gh *github.Client, llm *ollama.Client, st *state.State, fresh bool, botSlug string, log *slog.Logger) *Poller {
	var store *gitrepo.Store
	if cfg.CloneDir != "" {
		store = &gitrepo.Store{Dir: cfg.CloneDir, Token: gh.Token}
	}
	return &Poller{
		cfg:      cfg,
		gh:       gh,
		llm:      llm,
		store:    store,
		st:       st,
		fresh:    fresh,
		botSlug:  botSlug,
		botLogin: botSlug + "[bot]",
		mention:  regexp.MustCompile(`(?i)(^|\s)@` + regexp.QuoteMeta(botSlug) + `\s+review\b`),
		log:      log,
		lock:     &turnLock{path: cfg.Lock, log: log},
	}
}

func (p *Poller) Run(ctx context.Context) error {
	if !*p.cfg.AutoReview {
		p.log.Info("auto review is off: pull requests are reviewed only on a comment or label")
	}
	t := time.NewTicker(p.cfg.PollInterval.Duration)
	defer t.Stop()
	for {
		p.tick(ctx)
		p.fresh = false
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
}

func (p *Poller) resolveRepos(ctx context.Context) []config.Repo {
	all, err := p.gh.InstallationRepositories(ctx)
	if err != nil {
		p.log.Error("list installation repositories failed, using the last known list", "known", len(p.repos), "err", err)
		if !p.cfg.HasWildcard() {
			return p.cfg.Repos
		}
		return p.repos
	}
	private := map[string]bool{}
	var names []string
	for _, r := range all {
		private[strings.ToLower(r.FullName)] = r.Private
		if !r.Archived {
			names = append(names, r.FullName)
		}
	}
	p.private = private
	if !p.cfg.HasWildcard() {
		return p.cfg.Repos
	}
	repos := p.cfg.Resolve(names)
	if len(repos) != len(p.repos) {
		p.log.Info("repositories resolved", "repos", len(repos), "accessible", len(all))
	}
	p.repos = repos
	return repos
}

type job struct {
	repo config.Repo
	pull github.Pull
	tr   trigger
	ps   *state.Pull
}

func (j job) key() string { return j.repo.Name + "#" + strconv.Itoa(j.pull.Number) }

var reasonRank = map[string]int{"comment": 0, "label": 1, "opened": 2}

func before(a, b job) bool {
	if reasonRank[a.tr.reason] != reasonRank[b.tr.reason] {
		return reasonRank[a.tr.reason] < reasonRank[b.tr.reason]
	}
	if !a.tr.at.Equal(b.tr.at) {
		return a.tr.at.Before(b.tr.at)
	}
	return a.key() < b.key()
}

func (p *Poller) tick(ctx context.Context) {
	queue := map[string]job{}
	for {
		if ctx.Err() != nil {
			return
		}
		for _, repo := range p.resolveRepos(ctx) {
			jobs, err := p.scanRepo(ctx, repo)
			if err != nil {
				p.log.Error("poll failed", "repo", repo.Name, "err", err)
			}
			for _, j := range jobs {
				if q, ok := queue[j.key()]; !ok || q.pull.Head.SHA != j.pull.Head.SHA {
					queue[j.key()] = j
				}
			}
		}
		if err := p.st.Save(p.cfg.StatePath); err != nil {
			p.log.Error("save state failed", "err", err)
		}
		if len(queue) == 0 {
			return
		}
		var next job
		first := true
		for _, j := range queue {
			if first || before(j, next) {
				next, first = j, false
			}
		}
		delete(queue, next.key())
		if len(queue) > 0 {
			p.log.Info("review queue", "next", next.key(), "reason", next.tr.reason, "waiting", len(queue))
		}
		p.runJob(ctx, next)
		if err := p.st.Save(p.cfg.StatePath); err != nil {
			p.log.Error("save state failed", "err", err)
		}
	}
}

type trigger struct {
	reason    string
	commentID int64
	at        time.Time
}

func (p *Poller) scanRepo(ctx context.Context, repo config.Repo) ([]job, error) {
	log := p.log.With("repo", repo.Name)
	pulls, err := p.gh.ListOpenPulls(ctx, repo.Name)
	if err != nil {
		return nil, fmt.Errorf("list pulls: %w", err)
	}
	rs, known := p.st.Repo(repo.Name)
	baseline := !known
	if baseline {
		rs.CommentsSince = time.Now()
		if p.fresh {
			log.Info("first run: existing open pull requests will not be auto-reviewed, use a comment or label to review them", "open", len(pulls))
		}
	}

	open := map[int]*github.Pull{}
	for i := range pulls {
		open[pulls[i].Number] = &pulls[i]
	}
	for key := range rs.Pulls {
		n, _ := strconv.Atoi(key)
		if _, ok := open[n]; !ok {
			delete(rs.Pulls, key)
		}
	}

	triggers, err := p.commentTriggers(ctx, repo.Name, rs, open)
	if err != nil {
		log.Error("comment scan failed", "err", err)
	}

	auto := *p.cfg.AutoReview
	var jobs []job
	for _, pull := range pulls {
		key := strconv.Itoa(pull.Number)
		ps := rs.Pulls[key]
		if ps == nil {
			ps = &state.Pull{Baselined: (baseline && !pull.Draft) || !auto}
			rs.Pulls[key] = ps
		}
		ps.HeadSHA = pull.Head.SHA

		var tr trigger
		switch {
		case triggers[pull.Number].commentID != 0:
			tr = triggers[pull.Number]
			ps.PendingComment = tr.commentID
		case ps.PendingComment != 0:
			tr = trigger{reason: "comment", commentID: ps.PendingComment, at: pull.UpdatedAt}
		case pull.HasLabel(p.cfg.Label) && ps.LabelSHA != pull.Head.SHA:
			tr = trigger{reason: "label", at: pull.UpdatedAt}
			ps.LabelSHA = pull.Head.SHA
		case auto && ps.ReviewedSHA == "" && !ps.Baselined && !pull.Draft && ps.FailedSHA != pull.Head.SHA && pull.User.Type != "Bot":
			tr = trigger{reason: "opened", at: pull.CreatedAt}
		default:
			if p.cfg.Status.Applies(pull.User.Login) {
				carryStatus(ctx, p.gh, repo.Name, &pull, ps, log)
			}
			continue
		}
		jobs = append(jobs, job{repo: repo, pull: pull, tr: tr, ps: ps})
	}
	return jobs, nil
}

func (p *Poller) runJob(ctx context.Context, j job) {
	pull, ps := j.pull, j.ps
	log := p.log.With("repo", j.repo.Name)
	if fresh, err := p.gh.Pull(ctx, j.repo.Name, pull.Number); err != nil {
		log.Warn("could not refresh pull request; reviewing it as queued", "pr", pull.Number, "err", err)
	} else if fresh.State != "open" {
		log.Info("pull request closed since it was queued; skipping", "pr", pull.Number)
		ps.PendingComment = 0
		return
	} else {
		if fresh.Head.SHA != pull.Head.SHA {
			log.Info("head moved since it was queued", "pr", pull.Number, "from", short(pull.Head.SHA), "to", short(fresh.Head.SHA))
		}
		pull = *fresh
	}
	plog := log.With("pr", pull.Number, "reason", j.tr.reason, "head", short(pull.Head.SHA))
	release := p.lock.acquire()
	plog.Info("reviewing")
	start := time.Now()
	status, err := p.review(ctx, j.repo, &pull, ps.ReviewedSHA)
	release()
	if ctx.Err() != nil {
		plog.Info("review interrupted by shutdown; it will run again on the next start", "took", time.Since(start).Round(time.Second))
		return
	}
	if j.tr.reason == "label" && !p.DryRun {
		if err := p.gh.RemoveLabel(ctx, j.repo.Name, pull.Number, p.cfg.Label); err != nil {
			log.Warn("could not remove label; the app may need Issues write permission", "pr", pull.Number, "err", err)
		}
	}
	ps.PendingComment = 0
	if err != nil {
		ps.FailedSHA = pull.Head.SHA
		plog.Error("review failed; it will run again on a new commit, comment or label", "err", err)
		return
	}
	ps.ReviewedSHA = pull.Head.SHA
	ps.ReviewedAt = time.Now()
	ps.Status = status
	plog.Info("review posted", "took", time.Since(start).Round(time.Second))
}

func (p *Poller) commentTriggers(ctx context.Context, repo string, rs *state.Repo, open map[int]*github.Pull) (map[int]trigger, error) {
	out := map[int]trigger{}
	comments, err := p.gh.IssueCommentsSince(ctx, repo, rs.CommentsSince)
	if err != nil {
		return out, err
	}
	for _, c := range comments {
		if c.UpdatedAt.After(rs.CommentsSince) {
			rs.CommentsSince = c.UpdatedAt
		}
		if c.ID <= rs.LastCommentID {
			continue
		}
		rs.LastCommentID = c.ID
		if c.User.Type == "Bot" || c.User.Login == p.botLogin || !p.mention.MatchString(c.Body) {
			continue
		}
		n := c.IssueNumber()
		if _, ok := open[n]; !ok {
			continue
		}
		if !trustedAssociations[c.AuthorAssociation] && !p.private[strings.ToLower(repo)] {
			p.log.Warn("ignoring review request from untrusted commenter on a public repository", "repo", repo, "pr", n, "user", c.User.Login, "association", c.AuthorAssociation)
			continue
		}
		out[n] = trigger{reason: "comment", commentID: c.ID, at: c.CreatedAt}
		if !p.DryRun {
			if err := p.gh.ReactToComment(ctx, repo, c.ID, "eyes"); err != nil {
				p.log.Warn("could not react to comment", "repo", repo, "pr", n, "err", err)
			}
		}
	}
	return out, nil
}

type Outcome struct {
	Result   *review.Result
	Output   review.Output
	Files    []*diff.File
	Scope    review.Scope
	Rejected []review.Comment
	Stats    review.Stats
	Parts    int
	Took     time.Duration
	Empty    bool
	DiffOnly bool
	Timing   Timing
	Deep     []review.Comment
}

func (p *Poller) Review(ctx context.Context, repoCfg config.Repo, pull *github.Pull, previousSHA string) error {
	_, err := p.review(ctx, repoCfg, pull, previousSHA)
	return err
}

func (p *Poller) review(ctx context.Context, repoCfg config.Repo, pull *github.Pull, previousSHA string) (*state.Status, error) {
	ctx, cancel := context.WithTimeout(ctx, p.cfg.Review.Timeout.Duration)
	defer cancel()
	log := p.log.With("pr", pull.Number)
	base := pull.Base.SHA
	if base == "" {
		base = pull.Base.Ref
	}
	oc, err := p.ReviewAt(ctx, repoCfg, pull, pull.Head.SHA, base, previousSHA, log)
	if err != nil {
		return nil, err
	}
	if oc.Empty {
		log.Info("nothing reviewable in diff")
		if p.DryRun {
			return nil, nil
		}
		rv, err := p.gh.CreateReview(ctx, repoCfg.Name, pull.Number, github.ReviewRequest{
			CommitID: pull.Head.SHA,
			Event:    "COMMENT",
			Body:     fmt.Sprintf("%s\n## 🟢 Ready to merge ✅\n\nNo reviewable changes %s. All changed files are ignored or binary.", review.Marker("ready"), oc.Scope),
		})
		if err != nil {
			return nil, err
		}
		return p.setStatus(ctx, repoCfg.Name, pull, "ready", rv.HTMLURL, log), nil
	}
	out := oc.Output
	if p.DryRun {
		fmt.Printf("=== %s#%d (%s) ===\n\n%s\n", repoCfg.Name, pull.Number, oc.Scope, out.Body)
		for _, c := range out.Comments {
			fmt.Printf("--- %s:%d\n%s\n\n", c.Path, c.Line, c.Body)
		}
		return nil, nil
	}

	req := github.ReviewRequest{CommitID: pull.Head.SHA, Body: out.Body, Event: "COMMENT", Comments: out.Comments}
	rv, err := p.gh.CreateReview(ctx, repoCfg.Name, pull.Number, req)
	if github.IsStatus(err, http.StatusUnprocessableEntity) && len(out.Comments) > 0 {
		log.Warn("inline comments rejected, posting them in the review body", "err", err)
		req.Comments = nil
		req.Body = out.Linked(nil, true)
		rv, err = p.gh.CreateReview(ctx, repoCfg.Name, pull.Number, req)
	}
	if err != nil {
		return nil, fmt.Errorf("post review: %w", err)
	}
	log.Info("review url", "url", rv.HTMLURL, "inline", len(req.Comments))
	if len(req.Comments) > 0 {
		if err := p.linkFindings(ctx, repoCfg.Name, pull.Number, rv.ID, out); err != nil {
			log.Warn("could not link findings to inline comments", "err", err)
		}
	}
	return p.setStatus(ctx, repoCfg.Name, pull, review.ParseVerdict(out.Body), rv.HTMLURL, log), nil
}

func (p *Poller) setStatus(ctx context.Context, repo string, pull *github.Pull, verdict, url string, log *slog.Logger) *state.Status {
	if !p.cfg.Status.Applies(pull.User.Login) {
		return nil
	}
	st := github.CommitStatus{State: "success", Context: p.cfg.Status.Context, Description: review.StatusText[verdict], TargetURL: url}
	if verdict == "blocked" {
		st.State = "failure"
	}
	if verdict == "" {
		log.Warn("no verdict in the review body, not setting the commit status", "context", st.Context)
		return nil
	}
	if err := p.gh.CreateStatus(ctx, repo, pull.Head.SHA, st); err != nil {
		log.Warn("could not set the commit status", "context", st.Context, "state", st.State, "err", err)
		return nil
	}
	log.Info("commit status set", "context", st.Context, "state", st.State)
	return &state.Status{SHA: pull.Head.SHA, Context: st.Context, State: st.State, Description: st.Description, TargetURL: st.TargetURL}
}

func (p *Poller) linkFindings(ctx context.Context, repo string, number int, reviewID int64, out review.Output) error {
	comments, err := p.gh.ListReviewComments(ctx, repo, number)
	if err != nil {
		return err
	}
	ids := map[string]int64{}
	for _, c := range comments {
		if c.PullRequestReviewID == reviewID {
			ids[fmt.Sprintf("%s:%d", c.Path, c.Line)] = c.ID
		}
	}
	if len(ids) == 0 {
		return errors.New("no comments found for the review")
	}
	return p.gh.UpdateReview(ctx, repo, number, reviewID, out.Linked(ids, false))
}

func mustRead(group []*diff.File, ignore []string, max int) []string {
	type sized struct {
		path  string
		lines int
	}
	var files []sized
	for _, f := range group {
		if f.Added || f.Deleted || f.Binary || diff.Ignored(f.Path, ignore) {
			continue
		}
		n := 0
		for _, h := range f.Hunks {
			n += len(h.Lines)
		}
		files = append(files, sized{f.Path, n})
	}
	sort.SliceStable(files, func(i, j int) bool { return files[i].lines > files[j].lines })
	var out []string
	for i, f := range files {
		if i >= max {
			break
		}
		out = append(out, f.path)
	}
	return out
}

func (p *Poller) Facts(ctx context.Context, repoCfg config.Repo, pull *github.Pull, showUnits bool) (string, error) {
	if p.store == nil {
		return "", errors.New("clone_dir is not set")
	}
	raw, err := p.gh.PullDiff(ctx, repoCfg.Name, pull.Number)
	if err != nil {
		return "", fmt.Errorf("fetch diff: %w", err)
	}
	files := diff.Parse(raw)
	repo, err := p.store.Ensure(ctx, repoCfg.Name, pull.Number, pull.Head.SHA, pull.Base.SHA)
	if err != nil {
		return "", err
	}
	start := time.Now()
	sets := review.SiblingSets(ctx, repo, files)
	checks, timing := review.Checks(ctx, repo, files, sets)
	units := review.Units(ctx, repo, files, p.cfg.Review.Ignore, nil)
	var b strings.Builder
	for _, s := range []string{review.Symbols(ctx, repo, files), review.Siblings(ctx, repo, files, sets), review.Dependencies(ctx, repo, files), checks, review.DescribeUnits(units, review.PackUnits(units, 10<<10))} {
		if s != "" {
			b.WriteString(s)
			b.WriteString("\n")
		}
	}
	if showUnits {
		for i, call := range review.PackUnits(units, 10<<10) {
			fmt.Fprintf(&b, "\n===== call %d =====\n%s", i+1, review.UnitInput(call))
		}
	}
	fmt.Fprintf(&b, "[%d files, %s; checks: %s]\n", len(files), time.Since(start).Round(time.Millisecond), timing)
	return b.String(), nil
}

func (p *Poller) ReviewAt(ctx context.Context, repoCfg config.Repo, pull *github.Pull, head, base, previousSHA string, log *slog.Logger) (*Outcome, error) {
	var fullDiff []byte
	var err error
	if head == pull.Head.SHA {
		fullDiff, err = p.gh.PullDiff(ctx, repoCfg.Name, pull.Number)
	} else {
		fullDiff, err = p.gh.CompareDiff(ctx, repoCfg.Name, base, head)
	}
	if err != nil {
		return nil, fmt.Errorf("fetch diff: %w", err)
	}
	files := diff.Parse(fullDiff)
	promptFiles := files
	scope := review.Scope{ToSHA: head}
	if previousSHA != "" && previousSHA != head {
		if inc := p.incrementalDiff(ctx, repoCfg.Name, previousSHA, head); inc != nil {
			promptFiles = inc
			scope = review.Scope{Incremental: true, FromSHA: previousSHA, ToSHA: head}
		}
	}

	var repo *gitrepo.Repo
	if p.store != nil {
		repo, err = p.store.Ensure(ctx, repoCfg.Name, pull.Number, head, base)
		if err != nil {
			log.Warn("repository unavailable, reviewing from the diff alone", "err", err)
		}
	}
	var changed, promptPaths []string
	for _, f := range files {
		changed = append(changed, f.Path)
	}
	for _, f := range promptFiles {
		promptPaths = append(promptPaths, f.Path)
	}
	var repoInstructions []review.Instruction
	var layout string
	if repo != nil {
		layout = review.Layout(ctx, repo, promptPaths)
		repoInstructions = review.RepoInstructions(ctx, repo, repo.Base(), changed)
		for _, ins := range repoInstructions {
			log.Debug("using repository instructions", "file", ins.Source, "bytes", len(ins.Text))
		}
	}
	guidance := review.RenderInstructions(p.cfg.Instructions, repoCfg.Instructions, repoInstructions)
	header := review.Header(repoCfg.Name, pull)
	var dependencies string
	if repo != nil {
		dependencies = review.Dependencies(ctx, repo, files)
	}
	maxContext := p.cfg.Ollama.NumCtx * 4 / 5
	lim := review.Limits{MaxToolCalls: p.cfg.Review.MaxToolCalls, MaxOutput: p.cfg.Review.MaxOutput, MaxContext: maxContext}

	partBytes := p.cfg.Review.PartBytes
	if room := p.cfg.Ollama.NumCtx*3*35/100 - len(guidance); room < partBytes {
		partBytes = max(room, 20<<10)
		log.Debug("part size reduced to leave room for reading", "part_bytes", partBytes, "guidance_bytes", len(guidance))
	}
	groups := review.Groups(promptFiles, p.cfg.Review.Ignore, partBytes)
	if len(groups) == 0 {
		return &Outcome{Files: files, Scope: scope, Empty: true}, nil
	}

	var parts []*review.Result
	var total review.Stats
	start := time.Now()
	budget := p.cfg.Review.TimeBudget.Duration
	reserve := budget * 2 / 5
	deep := repo != nil && p.PreDeep == nil && (len(p.Units) > 0 || p.Chains != nil || p.cfg.Review.Units != nil && *p.cfg.Review.Units)
	var tm Timing
	hard := start.Add(p.cfg.Review.Timeout.Duration)
	if d, ok := ctx.Deadline(); ok && d.Before(hard) {
		hard = d
	}
	var deepComments []review.Comment
	if deep {
		deadline := start.Add(p.cfg.Review.UnitsTime.Duration)
		if last := hard.Add(-budget); deadline.After(last) {
			deadline = last
		}
		units := review.Units(ctx, repo, promptFiles, p.cfg.Review.Ignore, p.Units)
		if p.Chains != nil {
			units = p.Chains.units(ctx, repo, promptFiles, p.cfg.Review.Ignore, log)
		}
		var draws []review.DrawSpec
		for _, d := range p.cfg.Review.UnitsDraws {
			spec := review.DrawSpec{Question: d.Question, Temperature: d.Temperature, Model: d.Model}
			if d.Think != nil {
				spec.Think = d.Think.Value()
			}
			draws = append(draws, spec)
		}
		tm.UnitsCount = len(units)
		if len(units) > 0 {
			oc := review.ReviewUnits(ollama.WithPass(ctx, "units"), p.llm, units, draws, deadline, log)
			total.Merge(oc.Stats)
			deepComments = append(deepComments, oc.Comments...)
			tm.UnitsSkipped += oc.Skipped
			tm.UnitsCalls = oc.Calls
			log.Info("deep pass", "units", oc.Units, "calls", oc.Calls, "draws", oc.Draws, "reviewed", oc.Reviewed, "findings", len(oc.Comments), "agreed", oc.Agreed, "took", time.Since(start).Round(time.Second))
		}
	}
	if p.PreDeep != nil {
		deepComments = append(deepComments, p.PreDeep.Comments...)
	}
	tm.Units = time.Since(start)
	tm.UnitsFound = countUnits(deepComments)
	if p.DeepStop {
		return &Outcome{Files: files, Scope: scope, Stats: total, Took: time.Since(start), Timing: tm, Deep: deepComments}, nil
	}
	finderStart := time.Now()
	finder := budget - reserve
	perPart := finder / time.Duration(len(groups))
	skipped := 0
	wholePass := len(p.Units) == 0 && !p.DeepOnly
	wctx := ollama.WithPass(ctx, "whole")
	for i, group := range groups {
		if !wholePass {
			break
		}
		partStart := time.Now()
		if i > 0 && partStart.After(hard.Add(-reserve-20*time.Second)) {
			skipped = len(groups) - i
			log.Warn("no time left, skipping remaining parts", "reviewed", i, "skipped", skipped)
			break
		}
		lim.Deadline = finderStart.Add(perPart * time.Duration(i+1))
		if floor := partStart.Add(p.cfg.Review.PartTime.Duration); floor.After(lim.Deadline) {
			lim.Deadline = floor
		}
		if last := hard.Add(-reserve); lim.Deadline.After(last) {
			lim.Deadline = last
		}
		lim.Deadline = lim.Deadline.Add(-20 * time.Second)
		lim.MustRead = mustRead(group, p.cfg.Review.Ignore, 6)
		lim.Changed = review.ChangedSpans(group)
		var symbols, siblings, checks string
		if repo != nil {
			sets := review.SiblingSets(ctx, repo, group)
			var wg sync.WaitGroup
			wg.Add(3)
			go func() { defer wg.Done(); symbols = review.Symbols(ctx, repo, group) }()
			go func() { defer wg.Done(); siblings = review.Siblings(ctx, repo, group, sets) }()
			var timing string
			go func() { defer wg.Done(); checks, timing = review.Checks(ctx, repo, group, sets) }()
			wg.Wait()
			log.Debug("checks", "part", i+1, "bytes", len(checks), "took", timing)
		}
		prompt := review.BuildPrompt(review.Input{
			Repo:         repoCfg.Name,
			Pull:         pull,
			Guidance:     guidance,
			Scope:        scope,
			Layout:       layout,
			Symbols:      symbols,
			Siblings:     siblings,
			Dependencies: dependencies,
			Checks:       checks,
			Files:        group,
			AllFiles:     promptPaths,
			Ignore:       p.cfg.Review.Ignore,
			MaxBytes:     p.cfg.Review.MaxDiffBytes,
		})
		log.Debug("prompt built", "part", i+1, "of", len(groups), "files", len(prompt.Shown), "bytes", len(prompt.Text))
		var res *review.Result
		var st review.Stats
		if repo != nil {
			res, st, err = review.RunAgent(wctx, p.llm, repo, review.SystemPrompt, prompt.Text, lim, log.With("part", i+1))
		} else {
			var raw json.RawMessage
			raw, st, err = review.RunSingle(wctx, p.llm, review.SystemPrompt, prompt.Text, review.Schema)
			if err == nil {
				res, err = review.ParseResult(raw)
			}
		}
		if err != nil {
			total.Merge(st)
			log.Warn("part failed, continuing without it", "part", i+1, "of", len(groups), "err", err)
			continue
		}
		total.Merge(st)
		log.Info("part reviewed", "part", i+1, "of", len(groups), "verdict", res.Verdict, "findings", len(res.Comments), "rounds", st.Rounds, "tool_calls", st.ToolCalls, "took", st.Duration.Round(time.Second))
		parts = append(parts, res)
	}
	if len(parts) == 0 && wholePass {
		return nil, errors.New("every part of the review failed")
	}
	tm.Whole = time.Since(finderStart)
	tm.PartsSkipped = skipped
	res := review.Merge(parts)
	for i := range res.Comments {
		res.Comments[i].Source = "whole"
	}
	res.SkippedParts = skipped
	var rejected []review.Comment
	adjusted := false

	if len(deepComments) > 0 {
		var added int
		res.Comments, added = review.AddComments(res.Comments, deepComments)
		log.Info("deep pass findings merged", "findings", len(deepComments), "added", added)
	}

	stageStart := time.Now()
	if repo != nil && (p.cfg.Review.Rules == nil || *p.cfg.Review.Rules) && time.Now().Before(hard.Add(-reserve/2)) {
		docs := repoInstructions
		if strings.TrimSpace(repoCfg.Instructions) != "" {
			docs = append([]review.Instruction{{Source: "review guidance for this repository", Text: repoCfg.Instructions}}, docs...)
		}
		violations, st, err := review.Rules(ollama.WithPass(ctx, "rules"), p.llm, docs, promptFiles, p.cfg.Review.Ignore)
		total.Merge(st)
		if err != nil {
			log.Warn("rule check failed", "err", err)
		}
		var added int
		res.Comments, added = review.AddViolations(res.Comments, violations)
		if len(docs) > 0 {
			log.Info("rule check", "documents", len(docs), "violations", len(violations), "added", added, "took", st.Duration.Round(time.Second))
		}
	}

	for i := range res.Comments {
		if res.Comments[i].Source == "" {
			res.Comments[i].Source = "rules"
		}
	}
	tm.Rules = time.Since(stageStart)

	if len(res.Comments) > 0 {
		var reader review.Repo
		if repo != nil {
			reader = repo
		}
		kept, dropped := review.Anchor(ctx, reader, files, res.Comments, log)
		res.Comments = kept
		rejected = append(rejected, dropped...)
	}

	stageStart = time.Now()
	tm.TriageIn = len(res.Comments)
	if p.cfg.Review.Triage != nil && *p.cfg.Review.Triage && len(res.Comments) > 0 {
		t, st, err := review.Triage(ollama.WithPass(ctx, "triage"), p.llm, header, res.Comments)
		total.Merge(st)
		if err != nil {
			log.Warn("triage failed, keeping all findings", "err", err)
		}
		for i, c := range t.Dropped {
			log.Info("triage dropped finding", "path", c.Path, "line", c.Line, "severity", c.Severity, "reason", t.Reasons[i])
		}
		log.Info("triaged", "kept", len(t.Kept), "dropped", len(t.Dropped), "rerated", t.Rerated, "reworded", t.Reworded, "took", st.Duration.Round(time.Second))
		res.Comments = t.Kept
		rejected = append(rejected, t.Dropped...)
	}

	tm.Triage = time.Since(stageStart)
	tm.UnitsAfterTri = countUnits(res.Comments)
	stageStart = time.Now()
	tm.VerifyIn = len(res.Comments)
	vctx := ollama.WithPass(ctx, "verify")
	if repo != nil && p.cfg.Review.Verify != nil && *p.cfg.Review.Verify {
		fileDiffs := map[string]string{}
		for _, f := range files {
			fileDiffs[f.Path] = f.Render()
		}
		changed := review.ChangedSpans(files)
		var kept []review.Comment
		unverified := 0
		verifyDeadline := finderStart.Add(budget)
		if floor := time.Now().Add(reserve); floor.After(verifyDeadline) {
			verifyDeadline = floor
		}
		if verifyDeadline.After(hard) {
			verifyDeadline = hard
		}
		verifyDeadline = verifyDeadline.Add(-20 * time.Second)
		review.SortBySeverity(res.Comments)
		for _, c := range res.Comments {
			if time.Now().After(verifyDeadline) {
				log.Warn("no time left to verify, posting as unverified", "path", c.Path, "line", c.Line, "severity", c.Severity, "title", c.Title)
				c.Unverified = true
				kept = append(kept, c)
				unverified++
				continue
			}
			v, st, err := review.VerifyFinding(vctx, p.llm, repo, header+"\n"+dependencies, c, fileDiffs[c.Path], review.Limits{MaxToolCalls: 12, MaxOutput: p.cfg.Review.MaxOutput / 2, MaxContext: maxContext, Deadline: verifyDeadline, Changed: changed}, log.With("verify", c.Path))
			total.Merge(st)
			if err != nil {
				log.Warn("verification failed, keeping finding", "path", c.Path, "line", c.Line, "err", err)
				kept = append(kept, c)
				continue
			}
			log.Info("verified finding", "path", c.Path, "line", c.Line, "was", c.Severity, "verdict", v.Verdict, "now", v.Severity, "basis", v.Basis, "reason", v.Reason, "took", st.Duration.Round(time.Second))
			if v.Verdict == "rejected" {
				rejected = append(rejected, c)
				continue
			}
			if v.Verdict == "downgraded" || v.Severity != c.Severity {
				adjusted = true
				c.Severity = v.Severity
				if strings.TrimSpace(v.Body) != "" {
					c.Body = v.Body
				}
			}
			kept = append(kept, c)
		}
		res.Comments = kept
		if unverified > 0 {
			res.Unverified = unverified
		}
	}

	tm.Verify = time.Since(stageStart)
	tm.Unverified = res.Unverified
	tm.UnitsAfterVer = countUnits(res.Comments)
	stageStart = time.Now()
	if (len(parts) > 1 || len(rejected) > 0 || adjusted) && !p.DeepOnly {
		raw, st, err := review.RunSingle(ollama.WithPass(ctx, "synthesis"), p.llm, review.SynthesisPrompt, review.SynthesisInput(header, parts, res.Comments, rejected), review.SynthesisSchema)
		total.Merge(st)
		if err != nil {
			return nil, err
		}
		var syn struct {
			Verdict string `json:"verdict"`
			Summary string `json:"summary"`
		}
		if err := json.Unmarshal(raw, &syn); err != nil {
			return nil, fmt.Errorf("synthesis output invalid: %w", err)
		}
		res.Verdict, res.Summary = syn.Verdict, syn.Summary
	}
	log.Info("review complete", "model", p.llm.Model(), "parts", len(parts), "findings", len(res.Comments), "rounds", total.Rounds, "tool_calls", total.ToolCalls, "context_tokens", total.PromptTokens, "output_tokens", total.OutputTokens, "model_time", total.Duration.Round(time.Second), "took", time.Since(start).Round(time.Second))

	out := review.Render(res, files, scope, p.cfg.Review.MaxComments, p.botSlug, p.cfg.Label)
	tm.Synthesis = time.Since(stageStart)
	tm.PartsTimeForced = total.TimeForced
	return &Outcome{Result: res, Output: out, Files: files, Scope: scope, Rejected: rejected, Stats: total, Parts: len(parts), Took: time.Since(start), DiffOnly: repo == nil, Timing: tm}, nil
}

func (p *Poller) incrementalDiff(ctx context.Context, repo, from, to string) []*diff.File {
	cmp, err := p.gh.Compare(ctx, repo, from, to)
	if err != nil {
		p.log.Info("compare unavailable, reviewing full diff", "repo", repo, "err", err)
		return nil
	}
	if cmp.Status != "ahead" {
		p.log.Info("history rewritten, reviewing full diff", "repo", repo, "status", cmp.Status)
		return nil
	}
	for _, c := range cmp.Commits {
		if len(c.Parents) > 1 {
			p.log.Info("merge commit since last review, reviewing full diff", "repo", repo, "commit", short(c.SHA))
			return nil
		}
	}
	d, err := p.gh.CompareDiff(ctx, repo, from, to)
	if err != nil {
		p.log.Info("compare diff unavailable, reviewing full diff", "repo", repo, "err", err)
		return nil
	}
	files := diff.Parse(d)
	if len(files) == 0 {
		return nil
	}
	return files
}

func short(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

func ParseRef(s string) (repo string, number int, err error) {
	repo, numStr, ok := strings.Cut(s, "#")
	if !ok || strings.Count(repo, "/") != 1 {
		return "", 0, errors.New("expected owner/repo#number")
	}
	number, err = strconv.Atoi(numStr)
	return repo, number, err
}

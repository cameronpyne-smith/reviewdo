package poller

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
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
	chains   ChainSettings
}

type Timing struct {
	Units        time.Duration `json:"units"`
	Rules        time.Duration `json:"rules"`
	UnitsSkipped int           `json:"units_calls_skipped"`
	UnitsFound   int           `json:"units_found"`
	UnitsCount   int           `json:"units_total"`
	UnitsCalls   int           `json:"units_calls"`
}

func (p *Poller) AcquireTurn() func() {
	return p.lock.acquire()
}

func (t Timing) BudgetHit() bool {
	return t.UnitsSkipped > 0
}

var trustedAssociations = map[string]bool{"OWNER": true, "MEMBER": true, "COLLABORATOR": true}

func New(cfg *config.Config, gh *github.Client, llm *ollama.Client, st *state.State, fresh bool, botSlug string, chains ChainSettings, log *slog.Logger) *Poller {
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
		chains:   chains,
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
	Took     time.Duration
	Empty    bool
	Timing   Timing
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

func (p *Poller) ReviewAt(ctx context.Context, repoCfg config.Repo, pull *github.Pull, head, base, previousSHA string, log *slog.Logger) (*Outcome, error) {
	if p.store == nil {
		return nil, errors.New("clone_dir is not set")
	}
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
	reviewable := 0
	for _, f := range promptFiles {
		if !f.Binary && !diff.Ignored(f.Path, p.cfg.Review.Ignore) {
			reviewable++
		}
	}
	if reviewable == 0 {
		return &Outcome{Files: files, Scope: scope, Empty: true}, nil
	}
	repo, err := p.store.Ensure(ctx, repoCfg.Name, pull.Number, head, base)
	if err != nil {
		return nil, fmt.Errorf("repository unavailable: %w", err)
	}
	var changed []string
	for _, f := range files {
		changed = append(changed, f.Path)
	}

	var total review.Stats
	var tm Timing
	start := time.Now()
	hard := start.Add(p.cfg.Review.Timeout.Duration)
	if d, ok := ctx.Deadline(); ok && d.Before(hard) {
		hard = d
	}
	deadline := start.Add(p.cfg.Review.TimeBudget.Duration)
	if deadline.After(hard) {
		deadline = hard
	}
	res := &review.Result{}
	units := p.chains.units(ctx, repo, promptFiles, p.cfg.Review.Ignore, log)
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
		res.Comments = oc.Comments
		res.SkippedCalls = oc.Skipped
		tm.UnitsSkipped = oc.Skipped
		tm.UnitsCalls = oc.Calls
		if oc.Calls > 0 && oc.Reviewed == 0 {
			return nil, errors.New("every call of the review failed")
		}
		log.Info("units pass", "units", oc.Units, "calls", oc.Calls, "draws", oc.Draws, "reviewed", oc.Reviewed, "findings", len(oc.Comments), "agreed", oc.Agreed, "took", time.Since(start).Round(time.Second))
	}
	tm.Units = time.Since(start)
	tm.UnitsFound = len(res.Comments)

	stageStart := time.Now()
	violations := 0
	if (p.cfg.Review.Rules == nil || *p.cfg.Review.Rules) && time.Now().Before(hard.Add(-time.Minute)) {
		docs := review.RepoInstructions(ctx, repo, repo.Base(), changed)
		if strings.TrimSpace(repoCfg.Instructions) != "" {
			docs = append([]review.Instruction{{Source: "review guidance for this repository", Text: repoCfg.Instructions}}, docs...)
		}
		if strings.TrimSpace(p.cfg.Instructions) != "" {
			docs = append([]review.Instruction{{Source: "review guidance", Text: p.cfg.Instructions}}, docs...)
		}
		found, st, err := review.Rules(ollama.WithPass(ctx, "rules"), p.llm, docs, promptFiles, p.cfg.Review.Ignore)
		total.Merge(st)
		if err != nil {
			log.Warn("rule check failed", "err", err)
		}
		res.Comments, violations = review.AddViolations(res.Comments, found)
		if len(docs) > 0 {
			log.Info("rule check", "documents", len(docs), "violations", len(found), "added", violations, "took", st.Duration.Round(time.Second))
		}
	}
	tm.Rules = time.Since(stageStart)

	var rejected []review.Comment
	if len(res.Comments) > 0 {
		res.Comments, rejected = review.Anchor(ctx, repo, files, res.Comments, log)
	}
	res.Summary = review.Summary(len(units), reviewable, len(res.Comments))
	log.Info("review complete", "model", p.llm.Model(), "units", len(units), "findings", len(res.Comments), "context_tokens", total.PromptTokens, "output_tokens", total.OutputTokens, "model_time", total.Duration.Round(time.Second), "took", time.Since(start).Round(time.Second))

	out := review.Render(res, files, scope, p.cfg.Review.MaxComments, p.botSlug, p.cfg.Label)
	return &Outcome{Result: res, Output: out, Files: files, Scope: scope, Rejected: rejected, Stats: total, Took: time.Since(start), Timing: tm}, nil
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

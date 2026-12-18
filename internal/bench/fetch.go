package bench

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"sort"
	"sync"

	"github.com/cameronpyne-smith/reviewdo/internal/github"
	"github.com/cameronpyne-smith/reviewdo/internal/gitrepo"
)

func FetchRepos(ctx context.Context, gh *github.Client, dir Dir, repos []string, log *slog.Logger) error {
	store := &gitrepo.Store{Dir: filepath.Join(dir.Root, "clones"), Token: gh.Token}
	for _, r := range repos {
		if err := store.Update(ctx, r); err != nil {
			return err
		}
		log.Info("fetched", "repo", r)
	}
	return nil
}

func Fetch(ctx context.Context, gh *github.Client, dir Dir, setName string, log *slog.Logger) error {
	set, err := dir.LoadSet(setName)
	if err != nil {
		return err
	}
	store := &gitrepo.Store{Dir: filepath.Join(dir.Root, "clones"), Token: gh.Token}
	failed := 0
	for _, e := range set {
		ref := fmt.Sprintf("%s#%d", e.Repo, e.Number)
		g, err := dir.LoadGolden(e.Repo, e.Number)
		if err != nil {
			return fmt.Errorf("%s: golden: %w", ref, err)
		}
		if _, err := store.Ensure(ctx, e.Repo, e.Number, g.Commit, g.BaseSHA); err != nil {
			failed++
			log.Warn("fetch failed", "pr", ref, "err", err)
			continue
		}
		log.Info("fetched", "pr", ref)
	}
	log.Info("fetch done", "prs", len(set), "failed", failed)
	if failed > 0 {
		return fmt.Errorf("%d of %d pull requests could not be fetched", failed, len(set))
	}
	return nil
}

func FetchLabelled(ctx context.Context, gh *github.Client, dir Dir, workers int, log *slog.Logger) error {
	goldens, err := dir.Goldens()
	if err != nil {
		return err
	}
	store := &gitrepo.Store{Dir: filepath.Join(dir.Root, "clones"), Token: gh.Token}
	type want struct {
		number     int
		head, base string
	}
	byRepo := map[string][]want{}
	for _, g := range goldens {
		seen := map[string]bool{}
		for _, f := range g.Findings {
			if f.Verdict != "valid" {
				continue
			}
			head := f.Commit
			if head == "" {
				head = g.Commit
			}
			if head == "" || g.BaseSHA == "" || seen[head] {
				continue
			}
			seen[head] = true
			byRepo[g.Repo] = append(byRepo[g.Repo], want{g.Number, head, g.BaseSHA})
		}
	}
	repos := make([]string, 0, len(byRepo))
	for r := range byRepo {
		repos = append(repos, r)
	}
	sort.Strings(repos)
	if workers < 1 {
		workers = 1
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	total, present, fetched, failed := 0, 0, 0, 0
	sem := make(chan struct{}, workers)
	for _, r := range repos {
		wg.Add(1)
		sem <- struct{}{}
		go func(r string) {
			defer wg.Done()
			defer func() { <-sem }()
			p, f, x := 0, 0, 0
			for _, w := range byRepo[r] {
				if ctx.Err() != nil {
					break
				}
				if store.Has(ctx, r, w.head) && store.Has(ctx, r, w.base) {
					p++
					continue
				}
				if _, err := store.Ensure(ctx, r, w.number, w.head, w.base); err != nil {
					x++
					log.Warn("fetch failed", "pr", fmt.Sprintf("%s#%d", r, w.number), "commit", w.head, "err", err)
					continue
				}
				f++
			}
			log.Info("repository done", "repo", r, "commits", len(byRepo[r]), "present", p, "fetched", f, "failed", x)
			mu.Lock()
			total += len(byRepo[r])
			present += p
			fetched += f
			failed += x
			mu.Unlock()
		}(r)
	}
	wg.Wait()
	log.Info("fetch done", "commits", total, "present", present, "fetched", fetched, "failed", failed)
	return ctx.Err()
}

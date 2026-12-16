package bench

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"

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

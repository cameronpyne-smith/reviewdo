package poller

import (
	"context"
	"log/slog"

	"github.com/cameronpyne-smith/reviewdo/internal/chains"
	"github.com/cameronpyne-smith/reviewdo/internal/diff"
	"github.com/cameronpyne-smith/reviewdo/internal/gitrepo"
	"github.com/cameronpyne-smith/reviewdo/internal/review"
)

type ChainSettings struct {
	Options chains.Options
	Indexer chains.Indexer
}

func (c *ChainSettings) units(ctx context.Context, repo *gitrepo.Repo, files []*diff.File, ignore []string, log *slog.Logger) []*review.Unit {
	var kept []*diff.File
	var paths []string
	for _, f := range files {
		if !diff.Ignored(f.Path, ignore) {
			kept = append(kept, f)
			paths = append(paths, f.Path)
		}
	}
	x := c.Indexer
	x.Log = log.Info
	indexes := x.Indexes(ctx, repo.Dir(), repo.Head(), paths)
	read := func(p string) (string, error) { return repo.ReadFile(ctx, p) }
	built, rest := chains.Build(chains.NewGraph(indexes...), kept, read, review.TestPath, c.Options)
	var out []*review.Unit
	oversize := 0
	for _, u := range built {
		var spans []review.ChainSpan
		for _, s := range u.Symbols {
			if s.Changed {
				spans = append(spans, review.ChainSpan{Path: s.Path, Name: s.Name, Start: s.Start, End: s.End})
			}
		}
		if len(spans) == 0 {
			continue
		}
		if u.Oversize {
			oversize++
		}
		out = append(out, review.WholeUnit(spans, u.ChangedLines, u.Text))
	}
	plain := review.Units(ctx, repo, rest, ignore, nil)
	log.Info("chain units", "indexes", len(indexes), "chains", len(out), "oversize", oversize, "plain", len(plain), "files", len(kept), "unindexed_files", len(rest))
	return append(out, plain...)
}

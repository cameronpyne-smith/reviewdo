package review

import (
	"context"
	"errors"
)

type treeRepo map[string]string

func (r treeRepo) ReadFile(_ context.Context, p string) (string, error) {
	if s, ok := r[p]; ok {
		return s, nil
	}
	return "", errors.New("not found")
}

func (r treeRepo) Outline(ctx context.Context, p string) (string, error) { return r.ReadFile(ctx, p) }

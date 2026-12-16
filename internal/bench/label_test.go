package bench

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cameronpyne-smith/reviewdo/internal/github"
)

const marker = "**own-review**"

func thread(id string, review int64, commit, path string, line int, at time.Time, bodies ...string) github.ReviewThread {
	t := github.ReviewThread{ID: id, Path: path, OriginalLine: line}
	for i, b := range bodies {
		c := github.ThreadComment{Author: "ann", Body: b}
		if i == 0 {
			c.ReviewID, c.ReviewCommit, c.ReviewSubmitted = review, commit, at
		}
		t.Comments = append(t.Comments, c)
	}
	return t
}

func TestLabelSelfReviewRounds(t *testing.T) {
	export, root := t.TempDir(), t.TempDir()
	dir := filepath.Join(export, "acme", "shop", "7")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	first := "diff --git a/cart.go b/cart.go\n--- a/cart.go\n+++ b/cart.go\n@@ -1,2 +1,3 @@\n package shop\n+func Total() int { return 1 }\n+func Count() int { return 2 }\ndiff --git a/note.md b/note.md\n--- a/note.md\n+++ b/note.md\n@@ -1 +1,2 @@\n # Note\n+Totals are whole numbers.\n"
	head := "diff --git a/cart.go b/cart.go\n--- a/cart.go\n+++ b/cart.go\n@@ -1,2 +1,3 @@\n package shop\n+func Total() int { return 3 }\n+func Count() int { return 2 }\ndiff --git a/note.md b/note.md\n--- a/note.md\n+++ b/note.md\n@@ -1 +1,2 @@\n # Note\n+Totals are whole numbers.\n"
	os.WriteFile(filepath.Join(dir, "review-aaaaaaa.diff"), []byte(first), 0o644)
	os.WriteFile(filepath.Join(dir, "head.diff"), []byte(head), 0o644)
	at := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	p := PR{
		Repo: "acme/shop", Number: 7, Author: "ann", HeadSHA: "ccccccc1", CreatedAt: at,
		Diffs: map[string]string{"aaaaaaa1": "review-aaaaaaa.diff", "ccccccc1": "head.diff"},
		Reviews: []github.PullReviewSummary{
			{ID: 1, Author: "ann", Commit: "aaaaaaa1", SubmittedAt: at, Body: marker + " on aaaaaaa1: 3 defects, 1 question.\n- cart.go line 9 (unchanged line): defect."},
			{ID: 2, Author: "ann", Commit: "ccccccc1", SubmittedAt: at.Add(time.Hour), Body: marker + " on ccccccc1: no findings."},
			{ID: 3, Author: "bob", Commit: "ccccccc1", SubmittedAt: at.Add(2 * time.Hour), Body: "Looks good"},
		},
		Threads: []github.ReviewThread{
			thread("t1", 1, "aaaaaaa1", "cart.go", 2, at, marker+" defect: Total is wrong.", "Fixed in bbbbbbb1."),
			thread("t2", 1, "aaaaaaa1", "cart.go", 3, at, marker+" question: Is Count meant to be 2?", "Not a defect, see bbbbbbb1 for the reason."),
			thread("t3", 1, "aaaaaaa1", "note.md", 2, at, marker+" defect: The note is out of date.", "Fixed in bbbbbbb1."),
			thread("t4", 1, "aaaaaaa1", "cart.go", 1, at, marker+" defect: Package name.", "Intended, the folder is named this way."),
			thread("t5", 3, "ccccccc1", "cart.go", 1, at, "A person's comment", "ok"),
		},
	}
	if err := writeJSON(filepath.Join(dir, "pr.json"), p); err != nil {
		t.Fatal(err)
	}
	d := Dir{Root: root}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	if err := Label(context.Background(), nil, d, LabelOptions{From: export, SelfMarker: marker, NoModel: true}, log); err != nil {
		t.Fatal(err)
	}
	g, err := d.LoadGolden("acme/shop", 7)
	if err != nil {
		t.Fatal(err)
	}
	if g.Stage != "self" || g.Commit != "aaaaaaa1" || len(g.Rounds) != 2 || g.Rounds[0].Findings != 4 || g.Rounds[0].Listed != 1 || g.Rounds[0].Clean || !g.Rounds[1].Clean {
		t.Fatalf("commit %s rounds %+v", g.Commit, g.Rounds)
	}
	want := map[string][4]string{
		"t1": {"valid", "defect", "bbbbbbb1", "near"},
		"t2": {"invalid", "question", "", ""},
		"t3": {"valid", "defect", "bbbbbbb1", "elsewhere"},
		"t4": {"", "defect", "", ""},
	}
	if len(g.Findings) != len(want) {
		t.Fatalf("findings %+v", g.Findings)
	}
	for _, f := range g.Findings {
		if got := [4]string{f.Verdict, f.Kind, f.Fix, f.FixCheck}; f.Source != "self" || got != want[f.ID] {
			t.Errorf("%s: %s %v, want %v", f.ID, f.Source, got, want[f.ID])
		}
	}
	if g.Count("valid") != 2 || g.Count("invalid") != 1 {
		t.Errorf("counts %d %d", g.Count("valid"), g.Count("invalid"))
	}
	g.Title = "kept"
	d.SaveGolden(g)
	if err := Label(context.Background(), nil, d, LabelOptions{From: export, SelfMarker: marker, NoModel: true, New: true}, log); err != nil {
		t.Fatal(err)
	}
	if g, _ = d.LoadGolden("acme/shop", 7); g.Title != "kept" {
		t.Error("existing file was rewritten")
	}
}

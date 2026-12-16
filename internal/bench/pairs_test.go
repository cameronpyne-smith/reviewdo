package bench

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestScoreUsesSavedMatches(t *testing.T) {
	root := t.TempDir()
	dir := Dir{Root: root}
	g := &Golden{Repo: "o/r", Number: 1, Commit: "c", Findings: []Finding{
		{ID: "F1", Source: "copilot", Commit: "c", Path: "a.go", Line: 10, Body: "nil map write", Verdict: "valid"},
		{ID: "F2", Source: "copilot", Commit: "c", Path: "b.go", Line: 5, Body: "off by one", Verdict: "valid"},
	}}
	if err := dir.SaveGolden(g); err != nil {
		t.Fatal(err)
	}
	res := &RunResult{Repo: "o/r", Number: 1, Commit: "c", Findings: []RunFinding{
		{ID: "C1", Path: "a.go", Line: 11, Body: "rename this"},
		{ID: "C2", Path: "a.go", Line: 90, Body: "the map is never made"},
		{ID: "C3", Path: "a.go", Line: 12, Body: "write to a nil map"},
		{ID: "C4", Path: "c.go", Line: 1, Body: "elsewhere"},
	}}
	if err := writeJSON(runPath(dir, "x", "o/r", 1), res); err != nil {
		t.Fatal(err)
	}
	total, unjudged, err := WritePairs(dir, "x")
	if err != nil || total != 3 || unjudged != 3 {
		t.Fatalf("pairs %d unjudged %d err %v", total, unjudged, err)
	}
	lines := `{"pr":"o/r#1","reference":"F1","candidate":"C1","same":false}
{"pr":"o/r#1","reference":"F1","candidate":"C2","same":true}
`
	if err := os.WriteFile(filepath.Join(root, "runs", "x", "matches.jsonl"), []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, unjudged, _ = WritePairs(dir, "x"); unjudged != 1 {
		t.Fatalf("unjudged %d after two judgements", unjudged)
	}
	sc, err := ScoreRun(context.Background(), nil, dir, "x", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if sc.Total.Valid != 2 || sc.Total.Hit != 1 || sc.Total.HitDet != 1 || sc.Total.Unmatched != 3 || sc.Total.Unjudged != 1 {
		t.Fatalf("score %+v", sc.Total)
	}
	lines += `{"pr":"o/r#1","reference":"F1","candidate":"C3","same":true}
`
	os.WriteFile(filepath.Join(root, "runs", "x", "matches.jsonl"), []byte(lines), 0o644)
	sc, err = ScoreRun(context.Background(), nil, dir, "x", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if sc.Total.Hit != 1 || sc.Total.Unmatched != 2 || sc.Total.Unjudged != 0 || sc.Judge != "matches" {
		t.Fatalf("score %+v judge %s", sc.Total, sc.Judge)
	}
}

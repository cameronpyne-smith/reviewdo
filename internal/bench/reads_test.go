package bench

import (
	"os"
	"path/filepath"
	"testing"
)

func TestKnownBugsFromReads(t *testing.T) {
	root := t.TempDir()
	dir := Dir{Root: root}
	g := &Golden{Repo: "o/r", Number: 7, Commit: "c1", Findings: []Finding{
		{ID: "F1", Source: "copilot", Commit: "c1", Path: "a.go", Line: 10, Verdict: "valid"},
		{ID: "F2", Source: "copilot", Commit: "c1", Path: "a.go", Line: 50, Verdict: "valid"},
		{ID: "F3", Source: "copilot", Commit: "c1", Path: "b.go", Line: 5, Verdict: "unclear"},
	}}
	if err := dir.SaveGolden(g); err != nil {
		t.Fatal(err)
	}
	lines := `{"kind":"verdict","subject":"F1","finding":"F1","commit":"c1","path":"a.go","line":10,"start":1,"end":30,"verdict":"valid","reader":"x"}
{"kind":"verdict","subject":"F2","finding":"F2","commit":"c1","path":"a.go","line":50,"verdict":"valid","reader":"x"}
{"kind":"verdict","subject":"F2","finding":"F2","commit":"c1","path":"a.go","line":50,"verdict":"invalid","reader":"y"}
{"kind":"verdict","subject":"F3","finding":"F3","commit":"c1","path":"b.go","line":5,"verdict":"valid","reader":"x"}
{"kind":"missed","subject":"M1","commit":"c1","path":"c.go","start":40,"end":60,"verdict":"valid","text":"off by one","reader":"x"}
{"kind":"missed","subject":"M2","commit":"other","path":"c.go","start":1,"end":9,"verdict":"valid","text":"elsewhere","reader":"x"}
{"kind":"model","subject":"X1","commit":"c1","path":"d.go","start":1,"end":9,"verdict":"valid","text":"new bug","reader":"x"}
{"kind":"model","subject":"X2","commit":"c1","path":"a.go","start":1,"end":30,"finding":"F1","verdict":"valid","text":"same function","reader":"x"}
{"kind":"model","subject":"X3","commit":"c1","path":"e.go","start":1,"end":9,"verdict":"invalid","text":"wrong","reader":"x"}
{"kind":"clean","subject":"C1","commit":"c1","path":"e.go","start":1,"end":9,"reader":"x"}
{"kind":"clean","subject":"C2","commit":"c1","path":"c.go","start":35,"end":45,"reader":"x"}
{"kind":"clean","subject":"C3","commit":"other","path":"f.go","start":1,"end":9,"reader":"x"}
`
	if err := os.WriteFile(filepath.Join(root, "golden", "o", "r", "7.reads.jsonl"), []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}
	reads, err := dir.LoadReads("o/r", 7)
	if err != nil {
		t.Fatal(err)
	}
	if len(reads) != 11 {
		t.Fatalf("reads = %d, want 11 after the repeated subject collapses", len(reads))
	}
	k := knownBugs(g, reads)
	got := map[string]string{}
	for _, f := range k.findings {
		got[f.ID] = f.Verdict
	}
	want := map[string]string{"F1": "valid", "F2": "invalid", "F3": "valid", "M1": "valid", "X1": "valid"}
	if len(got) != len(want) {
		t.Fatalf("findings = %v, want %v", got, want)
	}
	for id, v := range want {
		if got[id] != v {
			t.Errorf("%s = %q, want %q", id, got[id], v)
		}
	}
	var f1, m1 Finding
	for _, f := range k.findings {
		switch f.ID {
		case "F1":
			f1 = f
		case "M1":
			m1 = f
		}
	}
	if !k.near(f1, "a.go", 28) || k.near(f1, "a.go", 40) {
		t.Error("F1 should match anywhere in its function span and not beyond")
	}
	if !k.near(m1, "c.go", 55) {
		t.Error("M1 should match inside its span")
	}
	if !k.inClean("e.go", 4) {
		t.Error("e.go 4 is in a span confirmed clean")
	}
	if k.inClean("c.go", 42) {
		t.Error("a clean span that overlaps a known defect is not clean")
	}
	if k.inClean("f.go", 4) {
		t.Error("a clean span at another commit does not count")
	}
	if rs, err := dir.LoadReads("o/r", 8); err != nil || rs != nil {
		t.Errorf("no sidecar: got %v, %v", rs, err)
	}
}

func TestSaveSetKeepsSymlink(t *testing.T) {
	root, held := t.TempDir(), t.TempDir()
	real := filepath.Join(held, "smoke.json")
	if err := os.WriteFile(real, []byte("[]"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "smoke.json")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	dir := Dir{Root: root}
	if err := dir.SaveSet("smoke.json", []SetEntry{{Repo: "o/r", Number: 1}}); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Lstat(link); err != nil || st.Mode()&os.ModeSymlink == 0 {
		t.Fatal("the set file is no longer a symlink")
	}
	set, err := Dir{Root: held}.LoadSet("smoke.json")
	if err != nil || len(set) != 1 {
		t.Fatalf("set behind the link = %v, %v", set, err)
	}
}

func TestScoredFindingsFromSet(t *testing.T) {
	root := t.TempDir()
	dir := Dir{Root: root}
	if err := dir.SaveSet("main.json", []SetEntry{{Repo: "o/r", Number: 1, Findings: []string{"F1", "F2"}}, {Repo: "o/r", Number: 2}}); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "runs", "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got, err := scoredFindings(dir, "x", ""); err != nil || got != nil {
		t.Fatalf("no recorded set: %v, %v", got, err)
	}
	os.WriteFile(filepath.Join(root, "runs", "x", "set"), []byte("main.json\n"), 0o644)
	got, err := scoredFindings(dir, "x", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || !got["o/r#1"]["F1"] || !got["o/r#1"]["F2"] || got["o/r#2"] != nil {
		t.Fatalf("got %v", got)
	}
}

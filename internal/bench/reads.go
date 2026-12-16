package bench

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
)

type Read struct {
	Kind      string `json:"kind"`
	Subject   string `json:"subject"`
	Commit    string `json:"commit"`
	Path      string `json:"path"`
	Line      int    `json:"line,omitempty"`
	Start     int    `json:"start,omitempty"`
	End       int    `json:"end,omitempty"`
	Finding   string `json:"finding,omitempty"`
	Verdict   string `json:"verdict,omitempty"`
	Contained *bool  `json:"contained,omitempty"`
	Text      string `json:"text,omitempty"`
	Model     string `json:"model,omitempty"`
	Reader    string `json:"reader"`
	At        string `json:"at,omitempty"`
	Evidence  string `json:"evidence,omitempty"`
	Note      string `json:"note,omitempty"`
	Severity  string `json:"severity,omitempty"`
	Origin    any    `json:"origin,omitempty"`
}

func (d Dir) readsPath(repo string, number int) string {
	return strings.TrimSuffix(d.path("golden", repo, number), ".json") + ".reads.jsonl"
}

func (d Dir) LoadReads(repo string, number int) ([]Read, error) {
	f, err := os.Open(d.readsPath(repo, number))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	at := map[string]int{}
	var out []Read
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1<<20), 1<<26)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var r Read
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			return nil, fmt.Errorf("%s line %d: %w", d.readsPath(repo, number), n, err)
		}
		key := r.Kind + "\x00" + r.Subject
		if i, ok := at[key]; ok && r.Subject != "" {
			out[i] = r
			continue
		}
		at[key] = len(out)
		out = append(out, r)
	}
	return out, sc.Err()
}

type span struct {
	path       string
	start, end int
}

func (s span) holds(path string, line int) bool {
	return s.path == path && s.end > 0 && line >= s.start && line <= s.end
}

type known struct {
	findings []Finding
	spans    map[string]span
	severity map[string]string
	clean    []span
}

func knownBugs(g *Golden, reads []Read) known {
	k := known{spans: map[string]span{}, severity: map[string]string{}}
	verdict := map[string]Read{}
	for _, r := range reads {
		if r.Kind == "verdict" && r.Finding != "" {
			verdict[r.Finding] = r
		}
	}
	for _, f := range g.Scored() {
		if r, ok := verdict[f.ID]; ok {
			f.Verdict = r.Verdict
			k.severity[f.ID] = r.Severity
			if r.End > 0 && r.Commit == f.Commit && r.Path == f.Path {
				k.spans[f.ID] = span{r.Path, r.Start, r.End}
			}
		}
		if f.Verdict == "valid" || f.Verdict == "invalid" {
			k.findings = append(k.findings, f)
		}
	}
	for _, r := range reads {
		if r.Commit != g.Commit {
			continue
		}
		switch {
		case r.Kind == "clean":
			k.clean = append(k.clean, span{r.Path, r.Start, r.End})
		case r.Verdict != "valid" || r.Kind == "model" && r.Finding != "":
		case r.Kind == "missed" || r.Kind == "model":
			line := r.Line
			if line == 0 {
				line = r.Start
			}
			k.findings = append(k.findings, Finding{ID: r.Subject, Source: "reader", Commit: r.Commit, Path: r.Path, Line: line, Body: r.Text, Verdict: "valid", Labelled: "reader"})
			k.spans[r.Subject] = span{r.Path, r.Start, r.End}
			k.severity[r.Subject] = r.Severity
		}
	}
	var clean []span
	for _, c := range k.clean {
		defect := false
		for _, f := range k.findings {
			if f.Verdict == "valid" && (c.holds(f.Path, f.Line) || overlaps(c, k.spans[f.ID])) {
				defect = true
				break
			}
		}
		if !defect {
			clean = append(clean, c)
		}
	}
	k.clean = clean
	return k
}

func overlaps(a, b span) bool {
	return a.path == b.path && b.end > 0 && a.start <= b.end && b.start <= a.end
}

func (k known) near(f Finding, path string, line int) bool {
	if path == f.Path && abs(line-f.Line) <= 5 {
		return true
	}
	return k.spans[f.ID].holds(path, line)
}

func (k known) inClean(path string, line int) bool {
	for _, c := range k.clean {
		if c.holds(path, line) {
			return true
		}
	}
	return false
}

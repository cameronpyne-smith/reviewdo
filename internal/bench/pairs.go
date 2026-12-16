package bench

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

type Pair struct {
	PR            string `json:"pr"`
	Reference     string `json:"reference"`
	Candidate     string `json:"candidate"`
	Path          string `json:"path"`
	ReferenceLine int    `json:"reference_line"`
	CandidateLine int    `json:"candidate_line"`
	Near          bool   `json:"near"`
	ReferenceBody string `json:"reference_body"`
	CandidateBody string `json:"candidate_body"`
}

type Match struct {
	PR        string `json:"pr"`
	Reference string `json:"reference"`
	Candidate string `json:"candidate"`
	Same      bool   `json:"same"`
	Note      string `json:"note,omitempty"`
}

type matches map[string]bool

func matchKey(pr, reference, candidate string) string {
	return pr + "\x00" + reference + "\x00" + candidate
}

func pairsPath(dir Dir, label string) string {
	return filepath.Join(dir.RunsDir(), label, "pairs.jsonl")
}

func matchesPath(dir Dir, label string) string {
	return filepath.Join(dir.RunsDir(), label, "matches.jsonl")
}

func candidatePairs(ref string, kn known, posted []RunFinding) []Pair {
	var out []Pair
	for _, gf := range kn.findings {
		for _, rf := range posted {
			if rf.Path != gf.Path {
				continue
			}
			out = append(out, Pair{PR: ref, Reference: gf.ID, Candidate: rf.ID, Path: gf.Path, ReferenceLine: gf.Line, CandidateLine: rf.Line, Near: kn.near(gf, rf.Path, rf.Line), ReferenceBody: gf.Body, CandidateBody: rf.Body})
		}
	}
	return out
}

func WritePairs(dir Dir, label string) (total, unjudged int, err error) {
	runs, err := LoadRun(dir, label)
	if err != nil {
		return 0, 0, err
	}
	judged, _, err := loadMatches(dir, label)
	if err != nil {
		return 0, 0, err
	}
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	for _, r := range runs {
		g, err := dir.LoadGolden(r.Repo, r.Number)
		if err != nil {
			return 0, 0, err
		}
		reads, err := dir.LoadReads(r.Repo, r.Number)
		if err != nil {
			return 0, 0, err
		}
		for _, p := range candidatePairs(r.Ref(), knownBugs(g, reads), r.Findings) {
			total++
			if _, ok := judged[matchKey(p.PR, p.Reference, p.Candidate)]; ok {
				continue
			}
			unjudged++
			if err := enc.Encode(p); err != nil {
				return 0, 0, err
			}
		}
	}
	return total, unjudged, os.WriteFile(pairsPath(dir, label), []byte(b.String()), 0o644)
}

func loadMatches(dir Dir, label string) (matches, bool, error) {
	f, err := os.Open(matchesPath(dir, label))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	out := matches{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1<<20), 1<<26)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var m Match
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			return nil, false, fmt.Errorf("%s line %d: %w", matchesPath(dir, label), n, err)
		}
		out[matchKey(m.PR, m.Reference, m.Candidate)] = m.Same
	}
	return out, true, sc.Err()
}

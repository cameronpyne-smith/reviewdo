package gitrepo

import (
	"context"
	"fmt"
	"regexp"
	"strings"
)

const maxOutline = 300

var outlinePatterns = []*regexp.Regexp{
	regexp.MustCompile(`^\s*(export\s+(default\s+)?|pub(\([^)]*\))?\s+)?(public|private|protected|internal|static|abstract|sealed|partial|async|override|virtual|readonly|final|unsafe|extern|const|declare)?[\w\s<>\[\],.?*&]*\b(class|interface|struct|enum|record|trait|impl|type|func|fn|def|function|namespace|module|macro_rules!)\b`),
	regexp.MustCompile(`^\s*(public|private|protected|internal)\b[^;]*\)\s*(\{|=>|where\b|$)`),
	regexp.MustCompile(`^\s*(public|private|protected|internal)\b[^=;(]*\{\s*(get|set|init)\b`),
	regexp.MustCompile(`^\s+(public|private|protected|static|async|get|set|readonly)?\s*[A-Za-z_$][\w$]*\s*(<[^>]*>)?\([^)]*\)\s*(:\s*[^{;]+)?\{\s*$`),
	regexp.MustCompile(`^\s*(export\s+)?(const|let|var)\s+[A-Za-z_$][\w$]*\s*(:[^=]+)?=\s*(async\s*)?(\(|function\b|class\b)`),
	regexp.MustCompile(`^\s*(resource|data|module|variable|output|locals|provider|terraform)\b`),
	regexp.MustCompile(`^#{1,4}\s+\S`),
	regexp.MustCompile(`^[A-Za-z_][\w.-]*:(\s|$)`),
	regexp.MustCompile(`^\s*(@[A-Za-z_][\w.]*|\[[A-Z][\w.]*(\(.*\))?\])\s*$`),
}

func Outline(text string) string {
	var b strings.Builder
	n := 0
	for i, l := range strings.Split(text, "\n") {
		t := strings.TrimRight(l, " \t\r")
		if strings.TrimSpace(t) == "" {
			continue
		}
		for _, p := range outlinePatterns {
			if p.MatchString(t) {
				if n >= maxOutline {
					b.WriteString("[more omitted]\n")
					return b.String()
				}
				fmt.Fprintf(&b, "%d: %s\n", i+1, truncateLine(t, 140))
				n++
				break
			}
		}
	}
	if n == 0 {
		return "(no declarations recognised; use read_file)\n"
	}
	return b.String()
}

func (r *Repo) Outline(ctx context.Context, p string) (string, error) {
	text, err := r.ReadFile(ctx, p)
	if err != nil {
		return "", err
	}
	return Outline(text), nil
}

func truncateLine(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

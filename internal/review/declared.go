package review

import (
	"regexp"
	"strings"
)

type Span struct{ Start, End int }

var declarations = []*regexp.Regexp{
	regexp.MustCompile(`\b(?:class|interface|struct|enum|record|trait|type|func|fn|def|function)\s+(?:\([^)]*\)\s+)?([A-Za-z_]\w*)`),
	regexp.MustCompile(`^\s*(?:(?:public|private|protected|internal|static|async|override|virtual|abstract|sealed|partial|unsafe|extern|new|readonly|export|default)\s+)+[\w<>\[\],.?*&]+\s+([A-Za-z_]\w*)\s*(?:<[^>]*>)?\s*[({=]`),
	regexp.MustCompile(`^(?:export\s+)?(?:const|let)\s+([A-Za-z_$][\w$]*)\s*(?::[^=]+)?=\s*(?:async\s*)?(?:\(|function\b|class\b|new\b|writable\b|derived\b|readable\b)`),
	regexp.MustCompile(`^\s+(?:(?:public|private|protected|static|async|readonly|get|set)\s+)*([A-Za-z_$][\w$]*)\s*(?:<[^>]*>)?\([^)]*\)\s*(?::\s*[^{;]+)?\{\s*$`),
	regexp.MustCompile(`\b(?:resource|data|module|variable|output)\s+(?:"[^"]+"\s+)?"([A-Za-z_][\w-]*)"`),
}

var notSymbols = map[string]bool{
	"if": true, "for": true, "while": true, "switch": true, "return": true, "new": true, "else": true,
	"catch": true, "function": true, "class": true, "async": true, "await": true, "get": true, "set": true,
	"init": true, "main": true, "Main": true, "default": true, "constructor": true, "this": true, "self": true,
	"super": true, "string": true, "int": true, "var": true, "let": true, "const": true, "void": true,
	"bool": true, "true": true, "false": true, "null": true, "type": true, "func": true, "def": true,
	"ToString": true, "Equals": true, "GetHashCode": true, "Dispose": true, "toString": true, "using": true,
	"import": true, "export": true, "from": true, "with": true, "when": true, "where": true, "then": true,
}

func declaredName(line string) string {
	t := strings.TrimRight(line, " \t\r")
	lead := strings.TrimSpace(t)
	if lead == "" || strings.HasPrefix(lead, "//") || strings.HasPrefix(lead, "#") || strings.HasPrefix(lead, "*") || strings.HasPrefix(lead, "/*") {
		return ""
	}
	for _, p := range declarations {
		if m := p.FindStringSubmatch(t); m != nil {
			name := m[1]
			if len(name) < 3 || notSymbols[name] || len(name) > 30 && strings.Count(name, "_") >= 3 {
				return ""
			}
			return name
		}
	}
	return ""
}

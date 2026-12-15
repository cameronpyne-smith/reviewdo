package chains

import (
	"fmt"
	"sort"
	"strings"
)

const (
	maxNamed      = 30
	excerptMargin = 12
	listRoom      = 800
)

func header(path, name string, start, end int, note string) string {
	var b strings.Builder
	b.WriteString("### ")
	if name != "" {
		b.WriteString(name)
		b.WriteString(" in ")
	}
	fmt.Fprintf(&b, "%s lines %d-%d", path, start, end)
	if note != "" {
		b.WriteString(" (")
		b.WriteString(note)
		b.WriteString(")")
	}
	b.WriteString("\n")
	return b.String()
}

func (b *builder) render(path string, start, end int) string {
	lines := b.file(path)
	added, removed := b.added[path], b.removed[path]
	var out strings.Builder
	gone := func(n int) {
		for _, t := range removed[n] {
			fmt.Fprintf(&out, "      - %s\n", t)
		}
	}
	end = min(end, len(lines))
	for n := start; n <= end; n++ {
		gone(n)
		mark := ' '
		if added[n] {
			mark = '+'
		}
		fmt.Fprintf(&out, "%5d %c %s\n", n, mark, lines[n-1])
	}
	if end == len(lines) {
		gone(end + 1)
	}
	return out.String()
}

func (b *builder) symbolText(id int, role, note string) string {
	s := b.g.Syms[id]
	end := b.g.headEnd(id)
	text := header(s.Path, s.Name, s.Start, s.End, note) + b.render(s.Path, s.Start, end)
	if end < s.End {
		text += "      ...\n"
	}
	return text
}

type pending struct {
	name  string
	entry string
	seam  Seam
}

type contract struct {
	id     int
	rank   int
	forced bool
}

func edgeRank(kind string) int {
	switch kind {
	case "calls", EdgeConstructs:
		return 0
	case "reads", "writes":
		return 1
	}
	return 2
}

func (b *builder) contracts(shown []int, in map[int]bool, whole map[int]bool) []contract {
	rank := map[int]int{}
	forced := map[int]bool{}
	for _, id := range shown {
		for _, e := range b.g.out[id] {
			for i, t := range b.targets(e.To) {
				if in[t] || i > 0 && !whole[t] {
					continue
				}
				if b.g.Syms[t].Contract == "" && !whole[t] {
					continue
				}
				r := edgeRank(e.Kind)
				if old, ok := rank[t]; !ok || r < old {
					rank[t] = r
				}
				if whole[t] {
					forced[t] = true
				}
			}
		}
	}
	out := make([]contract, 0, len(rank))
	for id, r := range rank {
		out = append(out, contract{id: id, rank: r, forced: forced[id]})
	}
	sort.Slice(out, func(i, j int) bool {
		x, y := out[i], out[j]
		if x.forced != y.forced {
			return x.forced
		}
		if x.rank != y.rank {
			return x.rank < y.rank
		}
		return b.g.less(x.id, y.id)
	})
	return out
}

func (b *builder) touched(path string, start, end int) bool {
	for n := start; n <= end; n++ {
		if b.added[path][n] || len(b.removed[path][n]) > 0 {
			return true
		}
	}
	return false
}

func (b *builder) memberChanged(id int) bool {
	for _, c := range b.g.children[id] {
		if b.isChanged(c) || b.memberChanged(c) {
			return true
		}
	}
	return false
}

func names(list []string) string {
	if len(list) > maxNamed {
		return strings.Join(list[:maxNamed], ", ") + fmt.Sprintf(" and %d more", len(list)-maxNamed)
	}
	return strings.Join(list, ", ")
}

func (b *builder) unit(role string, changed []int, whole, shared map[int]bool) Unit {
	u := Unit{Kind: KindChain, Role: role, Name: b.g.Syms[changed[0]].Name, Symbols: []SymbolRef{}, Seams: []Seam{}}
	in := map[int]bool{}
	refs, unresolved := 0, 0
	show := func(id int, kind string) {
		s := b.g.Syms[id]
		in[id] = true
		refs += s.Refs
		unresolved += s.Unresolved
		u.Symbols = append(u.Symbols, SymbolRef{Path: s.Path, Name: s.Name, Start: s.Start, End: s.End, Changed: kind == SymChanged || kind == SymSibling, Role: kind})
	}
	var core strings.Builder
	core.WriteString("## Changed code\n\n")
	for _, id := range changed {
		in[id] = true
	}
	var bridges []int
	for _, a := range changed {
		for _, t := range b.links[a] {
			if m, ok := b.via[[2]int{a, t}]; ok && in[t] && !in[m] {
				in[m] = true
				bridges = append(bridges, m)
			}
		}
	}
	for _, id := range changed {
		show(id, SymChanged)
		core.WriteString(b.symbolText(id, SymChanged, ""))
		core.WriteString("\n")
		u.ChangedLines += b.changed[id]
	}
	if len(bridges) > 0 {
		core.WriteString("## Unchanged code between the changes\n\n")
		for _, id := range bridges {
			show(id, SymBridge)
			core.WriteString(b.symbolText(id, SymBridge, ""))
			core.WriteString("\n")
		}
	}
	if b.o.Cap > 0 && core.Len() > b.o.Cap {
		u.Oversize = true
	}

	shown := append(append([]int(nil), changed...), bridges...)
	var used strings.Builder
	var unnamed []string
	var later []pending
	named := map[string]bool{}
	for _, id := range shown {
		named[b.g.Syms[id].Name] = true
	}
	budget := b.o.Cap / 5
	for _, c := range b.contracts(shown, in, whole) {
		s := b.g.Syms[c.id]
		kind := SeamContract
		note := "not changed"
		switch {
		case c.forced:
			kind = SeamSplit
			note = "changed, shown in full in another unit"
		case s.Abstract:
			kind = SeamInterface
			note = "interface, not changed"
		case b.memberChanged(c.id):
			note = "declaration not changed"
		}
		text := s.Contract
		if text == "" {
			text = s.Name
		}
		entry := header(s.Path, s.Name, s.Start, s.End, note) + strings.TrimRight(text, "\n") + "\n\n"
		if b.o.Cap > 0 && !c.forced && used.Len()+len(entry) > budget {
			later = append(later, pending{name: s.Name, entry: entry, seam: Seam{Path: s.Path, Name: s.Name, Line: s.Start, Kind: kind}})
			continue
		}
		used.WriteString(entry)
		named[s.Name] = true
		u.Seams = append(u.Seams, Seam{Path: s.Path, Name: s.Name, Line: s.Start, Kind: kind, Forced: c.forced})
	}

	room := b.o.Cap - core.Len() - used.Len() - listRoom
	var beside strings.Builder
	if b.o.Siblings {
		for _, id := range changed {
			if b.g.Syms[id].Kind != KindField {
				continue
			}
			for _, e := range b.g.in[id] {
				if in[e.From] || !b.isChanged(e.From) {
					continue
				}
				text := b.symbolText(e.From, SymSibling, fmt.Sprintf("changed, also uses %s at line %d", b.g.Syms[id].Name, e.Line)) + "\n"
				if b.o.Cap > 0 && len(text) > room {
					continue
				}
				room -= len(text)
				show(e.From, SymSibling)
				beside.WriteString(text)
			}
		}
	}

	var above strings.Builder
	var omitted []string
	if b.o.Callers > 0 {
		level := changed
		for depth := 1; depth <= b.o.Callers; depth++ {
			var lists [][]caller
			for _, id := range level {
				if depth == 1 && role == RoleEntry && shared[id] {
					continue
				}
				lists = append(lists, b.callers(id))
			}
			var next []int
			for round := 0; ; round++ {
				any := false
				for _, list := range lists {
					if round >= len(list) {
						continue
					}
					any = true
					c := list[round]
					if in[c.id] {
						continue
					}
					s := b.g.Syms[c.id]
					of := b.g.Syms[c.of]
					note := fmt.Sprintf("uses %s at line %d", of.Name, c.line)
					if !b.touched(s.Path, s.Start, b.g.headEnd(c.id)) {
						note = "not changed, " + note
					}
					text := b.symbolText(c.id, SymCaller, note) + "\n"
					limited := round >= b.o.CallerLimit && b.o.CallerLimit > 0
					if !limited && (b.o.Cap > 0 && len(text) > room || c.line > b.g.headEnd(c.id)) {
						from, to := max(s.Start, c.line-excerptMargin), min(s.End, c.line+excerptMargin)
						text = header(s.Path, s.Name, s.Start, s.End, note+"; only lines "+fmt.Sprintf("%d-%d", from, to)+" shown") + b.render(s.Path, from, to) + "\n"
					}
					if limited || b.o.Cap > 0 && len(text) > room {
						if depth == 1 {
							omitted = append(omitted, s.Name)
							u.Seams = append(u.Seams, Seam{Path: s.Path, Name: s.Name, Line: c.line, Kind: SeamCaller})
						}
						continue
					}
					room -= len(text)
					show(c.id, SymCaller)
					above.WriteString(text)
					next = append(next, c.id)
				}
				if !any {
					break
				}
			}
			level = next
		}
	}

	for _, p := range later {
		if len(p.entry) <= room {
			room -= len(p.entry)
			used.WriteString(p.entry)
			u.Seams = append(u.Seams, p.seam)
			named[p.name] = true
		}
	}
	for _, p := range later {
		if !named[p.name] {
			named[p.name] = true
			unnamed = append(unnamed, p.name)
		}
	}

	var text strings.Builder
	text.WriteString(core.String())
	if beside.Len() > 0 {
		text.WriteString("## Other changed code that uses the same changed data\n\n")
		text.WriteString(beside.String())
	}
	if above.Len() > 0 || len(omitted) > 0 {
		text.WriteString("## Code outside the chain that uses the changed code\n\n")
		text.WriteString(above.String())
		if len(omitted) > 0 {
			sort.Strings(omitted)
			fmt.Fprintf(&text, "Also used by, not shown: %s\n\n", names(omitted))
		}
	}
	if used.Len() > 0 || len(unnamed) > 0 {
		text.WriteString("## Signatures of code the changed code uses\n\n")
		text.WriteString(used.String())
		if len(unnamed) > 0 {
			fmt.Fprintf(&text, "Also uses, not shown: %s\n", names(unnamed))
		}
	}
	u.Text = strings.TrimRight(text.String(), "\n") + "\n"
	u.Bytes = len(u.Text)
	if refs > 0 {
		u.Unresolved = float64(unresolved) / float64(refs)
	}
	return u
}

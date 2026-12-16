package chains

import (
	"sort"
	"strings"

	"github.com/cameronpyne-smith/reviewdo/internal/diff"
)

const (
	KindChain    = "chain"
	KindResidual = "residual"
	KindPlain    = "plain"

	RoleEntry = "entry"
	RoleUsers = "users"

	SymChanged = "changed"
	SymCaller  = "caller"
	SymBridge  = "bridge"
	SymSibling = "sibling"

	SeamInterface = "interface"
	SeamContract  = "contract"
	SeamCaller    = "caller"
	SeamSplit     = "split"

	residualMargin = 3
)

type Options struct {
	Cap         int
	Callers     int
	CallerLimit int
	Bridge      bool
	Siblings    bool
}

func DefaultOptions() Options {
	return Options{Cap: 60000, Callers: 1, CallerLimit: 5, Siblings: true}
}

type SymbolRef struct {
	Path    string `json:"path"`
	Name    string `json:"name"`
	Start   int    `json:"start"`
	End     int    `json:"end"`
	Changed bool   `json:"changed"`
	Role    string `json:"role,omitempty"`
}

type Seam struct {
	Path   string `json:"path"`
	Name   string `json:"name"`
	Line   int    `json:"line"`
	Kind   string `json:"kind"`
	Forced bool   `json:"forced"`
}

type Unit struct {
	Kind         string      `json:"kind"`
	Role         string      `json:"role,omitempty"`
	Name         string      `json:"name,omitempty"`
	Symbols      []SymbolRef `json:"symbols"`
	Seams        []Seam      `json:"seams"`
	ChangedLines int         `json:"changed_lines"`
	Unresolved   float64     `json:"unresolved_share"`
	Oversize     bool        `json:"oversize,omitempty"`
	Text         string      `json:"text"`
	Bytes        int         `json:"bytes"`
}

type builder struct {
	g        *Graph
	o        Options
	isTest   func(string) bool
	read     func(string) (string, error)
	lines    map[string][]string
	added    map[string]map[int]bool
	removed  map[string]map[int][]string
	changed  map[int]int
	residual map[string]map[int]bool
	links    map[int][]int
	via      map[[2]int]int
}

func Build(g *Graph, files []*diff.File, read func(string) (string, error), isTest func(string) bool, o Options) ([]Unit, []*diff.File) {
	b := &builder{g: g, o: o, isTest: isTest, read: read, lines: map[string][]string{}, added: map[string]map[int]bool{}, removed: map[string]map[int][]string{}, changed: map[int]int{}, residual: map[string]map[int]bool{}, links: map[int][]int{}, via: map[[2]int]int{}}
	var rest []*diff.File
	for _, f := range files {
		if f.Binary || f.Deleted || !g.Indexed(f.Path) || isTest(f.Path) || b.file(f.Path) == nil {
			rest = append(rest, f)
			continue
		}
		b.classify(f)
	}
	ids := make([]int, 0, len(b.changed))
	for id := range b.changed {
		ids = append(ids, id)
	}
	g.sortIDs(ids)
	for _, id := range ids {
		b.links[id] = b.linked(id)
	}
	chains := b.chains(ids)
	reach := map[int]int{}
	for _, c := range chains {
		for _, id := range c {
			reach[id]++
		}
	}
	shared := map[int]bool{}
	for id, n := range reach {
		if n > 1 {
			shared[id] = true
		}
	}
	var units []Unit
	for _, c := range chains {
		units = append(units, b.split(RoleEntry, c, shared)...)
	}
	for _, id := range ids {
		if shared[id] && o.Callers > 0 && len(b.callers(id)) > 0 {
			units = append(units, b.unit(RoleUsers, []int{id}, nil, nil))
		}
	}
	units = append(units, b.residualUnits()...)
	return units, rest
}

func (b *builder) file(path string) []string {
	if l, ok := b.lines[path]; ok {
		return l
	}
	text, err := b.read(path)
	if err != nil {
		b.lines[path] = nil
		return nil
	}
	l := strings.Split(text, "\n")
	if n := len(l); n > 0 && l[n-1] == "" {
		l = l[:n-1]
	}
	if l == nil {
		l = []string{}
	}
	b.lines[path] = l
	return l
}

func (b *builder) classify(f *diff.File) {
	added, removed := f.LineChanges()
	b.added[f.Path], b.removed[f.Path] = added, removed
	mark := func(line, count int, anchor bool) {
		id := b.g.At(f.Path, line)
		if anchor && id >= 0 && b.g.Syms[id].Start == line {
			id = b.g.parent[id]
		}
		if id >= 0 {
			switch s := b.g.Syms[id]; {
			case s.Kind == KindStyle, s.Kind == KindComponent, s.Kind == KindType && line > b.g.headEnd(id):
				id = -1
			}
		}
		if id < 0 {
			if b.residual[f.Path] == nil {
				b.residual[f.Path] = map[int]bool{}
			}
			b.residual[f.Path][line] = true
			return
		}
		b.changed[id] += count
	}
	for line := range added {
		mark(line, 1, false)
	}
	for line, gone := range removed {
		mark(line, len(gone), !added[line])
	}
}

func (b *builder) targets(id int) []int {
	return append([]int{id}, b.g.closure(id, b.g.fulfilled)...)
}

func (b *builder) isChanged(id int) bool {
	_, ok := b.changed[id]
	return ok
}

func (b *builder) bridgeable(id int) bool {
	s := b.g.Syms[id]
	return (s.Kind == KindFunction || s.Kind == KindBlock) && !s.Abstract && !b.isChanged(id) && !b.isTest(s.Path)
}

func (b *builder) linked(a int) []int {
	set := map[int]bool{}
	if p := b.g.parent[a]; p >= 0 && b.isChanged(p) {
		set[p] = true
	}
	for _, e := range b.g.out[a] {
		for _, t := range b.targets(e.To) {
			if t != a && b.isChanged(t) {
				set[t] = true
			}
		}
	}
	if b.o.Bridge {
		for _, e := range b.g.out[a] {
			if !b.bridgeable(e.To) {
				continue
			}
			for _, e2 := range b.g.out[e.To] {
				for _, t := range b.targets(e2.To) {
					if t != a && b.isChanged(t) && !set[t] {
						set[t] = true
						b.via[[2]int{a, t}] = e.To
					}
				}
			}
		}
	}
	out := make([]int, 0, len(set))
	for t := range set {
		out = append(out, t)
	}
	b.g.sortIDs(out)
	return out
}

func (b *builder) chains(ids []int) [][]int {
	index, low, comp := map[int]int{}, map[int]int{}, map[int]int{}
	onStack := map[int]bool{}
	var stack []int
	var comps [][]int
	var visit func(v int)
	visit = func(v int) {
		index[v] = len(index) + 1
		low[v] = index[v]
		stack = append(stack, v)
		onStack[v] = true
		for _, w := range b.links[v] {
			if index[w] == 0 {
				visit(w)
				low[v] = min(low[v], low[w])
			} else if onStack[w] {
				low[v] = min(low[v], index[w])
			}
		}
		if low[v] != index[v] {
			return
		}
		var c []int
		for {
			w := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			onStack[w] = false
			comp[w] = len(comps)
			c = append(c, w)
			if w == v {
				break
			}
		}
		b.g.sortIDs(c)
		comps = append(comps, c)
	}
	for _, id := range ids {
		if index[id] == 0 {
			visit(id)
		}
	}
	entered := map[int]bool{}
	for _, v := range ids {
		for _, w := range b.links[v] {
			if comp[v] != comp[w] {
				entered[comp[w]] = true
			}
		}
	}
	var roots [][]int
	for i, c := range comps {
		if !entered[i] {
			roots = append(roots, c)
		}
	}
	sort.Slice(roots, func(i, j int) bool { return b.g.less(roots[i][0], roots[j][0]) })
	var out [][]int
	for _, root := range roots {
		seen := map[int]bool{}
		var order []int
		var walk func(v int)
		walk = func(v int) {
			if seen[v] {
				return
			}
			seen[v] = true
			order = append(order, v)
			for _, w := range b.links[v] {
				walk(w)
			}
		}
		for _, v := range root {
			walk(v)
		}
		out = append(out, order)
	}
	return out
}

type caller struct {
	id   int
	of   int
	line int
}

func (b *builder) callers(id int) []caller {
	s := b.g.Syms[id]
	seen := map[int]bool{id: true}
	var out []caller
	add := func(of int, es []Edge, only string) {
		for _, e := range es {
			f := b.g.Syms[e.From]
			if seen[e.From] || only != "" && e.Kind != only || b.isChanged(e.From) || f.Kind == KindStyle || b.isTest(f.Path) {
				continue
			}
			seen[e.From] = true
			out = append(out, caller{id: e.From, of: of, line: e.Line})
		}
	}
	only := ""
	if s.Kind == KindEnum {
		only = EdgeSwitches
	}
	for _, t := range append([]int{id}, b.g.closure(id, b.g.fulfils)...) {
		add(id, b.g.in[t], only)
	}
	direct := len(out)
	if p := b.g.parent[id]; p >= 0 && b.g.Syms[p].Kind == KindComponent {
		add(p, b.g.in[p], EdgeConstructs)
	}
	for _, part := range [][]caller{out[:direct], out[direct:]} {
		sort.SliceStable(part, func(i, j int) bool { return b.g.less(part[i].id, part[j].id) })
	}
	return out
}

func (b *builder) split(role string, chain []int, shared map[int]bool) []Unit {
	limit := b.o.Cap * 6 / 10
	var parts [][]int
	size := 0
	for _, id := range chain {
		n := len(b.symbolText(id, SymChanged, ""))
		if b.o.Cap > 0 && len(parts) > 0 && size+n > limit {
			size = 0
			parts = append(parts, nil)
		}
		if len(parts) == 0 {
			parts = append(parts, nil)
		}
		parts[len(parts)-1] = append(parts[len(parts)-1], id)
		size += n
	}
	whole := map[int]bool{}
	for _, id := range chain {
		whole[id] = true
	}
	var units []Unit
	for _, p := range parts {
		u := b.unit(role, p, whole, shared)
		u.Name = b.g.Syms[chain[0]].Name
		units = append(units, u)
	}
	return units
}

func (b *builder) residualUnits() []Unit {
	paths := make([]string, 0, len(b.residual))
	for p := range b.residual {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	var units []Unit
	cur := Unit{Kind: KindResidual, Symbols: []SymbolRef{}, Seams: []Seam{}}
	var text strings.Builder
	flush := func() {
		if len(cur.Symbols) == 0 {
			return
		}
		cur.Text = text.String()
		cur.Bytes = len(cur.Text)
		units = append(units, cur)
		cur = Unit{Kind: KindResidual, Symbols: []SymbolRef{}, Seams: []Seam{}}
		text.Reset()
	}
	for _, p := range paths {
		lines := b.file(p)
		marked := make([]int, 0, len(b.residual[p]))
		for n := range b.residual[p] {
			marked = append(marked, n)
		}
		sort.Ints(marked)
		var spans [][2]int
		for _, n := range marked {
			s := [2]int{max(1, n-residualMargin), min(len(lines), n+residualMargin)}
			if s[1] < s[0] {
				s[1] = s[0]
			}
			if k := len(spans); k > 0 && s[0] <= spans[k-1][1]+1 {
				spans[k-1][1] = max(spans[k-1][1], s[1])
				continue
			}
			spans = append(spans, s)
		}
		for _, s := range spans {
			body := b.render(p, s[0], s[1])
			if b.o.Cap > 0 && text.Len() > 0 && text.Len()+len(body) > b.o.Cap {
				flush()
			}
			text.WriteString(header(p, "", s[0], s[1], ""))
			text.WriteString(body)
			cur.Symbols = append(cur.Symbols, SymbolRef{Path: p, Start: s[0], End: s[1], Changed: true})
			for n := s[0]; n <= s[1]+1; n++ {
				if b.residual[p][n] {
					if b.added[p][n] {
						cur.ChangedLines++
					}
					cur.ChangedLines += len(b.removed[p][n])
				}
			}
		}
	}
	flush()
	return units
}

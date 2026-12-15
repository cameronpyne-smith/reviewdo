package chains

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
)

const (
	KindFunction  = "function"
	KindType      = "type"
	KindEnum      = "enum"
	KindField     = "field"
	KindBlock     = "block"
	KindComponent = "component"
	KindStyle     = "style"

	EdgeImplements = "implements"
	EdgeOverrides  = "overrides"
	EdgeSwitches   = "switches"
	EdgeConstructs = "constructs"
)

type Symbol struct {
	Path       string `json:"path"`
	Name       string `json:"name"`
	Kind       string `json:"kind"`
	Start      int    `json:"start"`
	End        int    `json:"end"`
	Parent     *int   `json:"parent,omitempty"`
	Abstract   bool   `json:"abstract,omitempty"`
	Contract   string `json:"contract,omitempty"`
	Refs       int    `json:"refs,omitempty"`
	Unresolved int    `json:"unresolved,omitempty"`
}

type Edge struct {
	From int    `json:"from"`
	To   int    `json:"to"`
	Kind string `json:"kind"`
	Line int    `json:"line"`
}

type Skipped struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

type Index struct {
	Version  int       `json:"version"`
	Language string    `json:"language"`
	Files    []string  `json:"files"`
	Skipped  []Skipped `json:"skipped,omitempty"`
	Symbols  []Symbol  `json:"symbols"`
	Edges    []Edge    `json:"edges"`
}

func Load(path string) (*Index, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var ix Index
	if err := json.Unmarshal(b, &ix); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if ix.Version != 1 {
		return nil, fmt.Errorf("%s: index version %d, want 1", path, ix.Version)
	}
	n := len(ix.Symbols)
	for i, s := range ix.Symbols {
		if s.Start < 1 || s.End < s.Start || s.Parent != nil && (*s.Parent < 0 || *s.Parent >= n || *s.Parent == i) {
			return nil, fmt.Errorf("%s: symbol %d is malformed", path, i)
		}
	}
	for i, e := range ix.Edges {
		if e.From < 0 || e.From >= n || e.To < 0 || e.To >= n {
			return nil, fmt.Errorf("%s: edge %d is out of range", path, i)
		}
	}
	return &ix, nil
}

type Graph struct {
	Syms      []Symbol
	parent    []int
	children  [][]int
	out       [][]Edge
	in        [][]Edge
	fulfils   [][]int
	fulfilled [][]int
	byPath    map[string][]int
	files     map[string]bool
}

func NewGraph(indexes ...*Index) *Graph {
	sorted := append([]*Index(nil), indexes...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Language < sorted[j].Language })
	g := &Graph{byPath: map[string][]int{}, files: map[string]bool{}}
	var edges []Edge
	for _, ix := range sorted {
		off := len(g.Syms)
		for _, f := range ix.Files {
			g.files[f] = true
		}
		for _, s := range ix.Symbols {
			p := -1
			if s.Parent != nil {
				p = *s.Parent + off
			}
			s.Parent = nil
			g.Syms = append(g.Syms, s)
			g.parent = append(g.parent, p)
		}
		for _, e := range ix.Edges {
			e.From += off
			e.To += off
			edges = append(edges, e)
		}
	}
	n := len(g.Syms)
	g.children = make([][]int, n)
	g.out = make([][]Edge, n)
	g.in = make([][]Edge, n)
	g.fulfils = make([][]int, n)
	g.fulfilled = make([][]int, n)
	for i, s := range g.Syms {
		g.byPath[s.Path] = append(g.byPath[s.Path], i)
		if p := g.parent[i]; p >= 0 {
			g.children[p] = append(g.children[p], i)
		}
	}
	for _, ids := range g.byPath {
		g.sortIDs(ids)
	}
	for _, ids := range g.children {
		g.sortIDs(ids)
	}
	for _, e := range edges {
		if e.From == e.To {
			continue
		}
		if e.Kind == EdgeImplements || e.Kind == EdgeOverrides {
			g.fulfils[e.From] = append(g.fulfils[e.From], e.To)
			g.fulfilled[e.To] = append(g.fulfilled[e.To], e.From)
			continue
		}
		g.out[e.From] = append(g.out[e.From], e)
		g.in[e.To] = append(g.in[e.To], e)
	}
	for i := range g.Syms {
		g.sortIDs(g.fulfils[i])
		g.sortIDs(g.fulfilled[i])
		g.sortEdges(g.out[i], func(e Edge) int { return e.To })
		g.sortEdges(g.in[i], func(e Edge) int { return e.From })
	}
	return g
}

func (g *Graph) less(a, b int) bool {
	x, y := g.Syms[a], g.Syms[b]
	if x.Path != y.Path {
		return x.Path < y.Path
	}
	if x.Start != y.Start {
		return x.Start < y.Start
	}
	if x.End != y.End {
		return x.End > y.End
	}
	return a < b
}

func (g *Graph) sortIDs(ids []int) {
	sort.Slice(ids, func(i, j int) bool { return g.less(ids[i], ids[j]) })
}

func (g *Graph) sortEdges(es []Edge, end func(Edge) int) {
	sort.SliceStable(es, func(i, j int) bool {
		a, b := end(es[i]), end(es[j])
		if a != b {
			return g.less(a, b)
		}
		if es[i].Line != es[j].Line {
			return es[i].Line < es[j].Line
		}
		return es[i].Kind < es[j].Kind
	})
}

func (g *Graph) Indexed(path string) bool {
	return g != nil && g.files[path]
}

func (g *Graph) At(path string, line int) int {
	best := -1
	for _, id := range g.byPath[path] {
		s := g.Syms[id]
		if s.Start > line {
			break
		}
		if line <= s.End && (best < 0 || s.End-s.Start <= g.Syms[best].End-g.Syms[best].Start) {
			best = id
		}
	}
	return best
}

func (g *Graph) headEnd(id int) int {
	s := g.Syms[id]
	if (s.Kind == KindType || s.Kind == KindComponent) && len(g.children[id]) > 0 {
		return g.Syms[g.children[id][0]].Start - 1
	}
	return s.End
}

func (g *Graph) closure(id int, next [][]int) []int {
	seen := map[int]bool{id: true}
	var out []int
	stack := []int{id}
	for len(stack) > 0 {
		x := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		for _, y := range next[x] {
			if !seen[y] {
				seen[y] = true
				out = append(out, y)
				stack = append(stack, y)
			}
		}
	}
	g.sortIDs(out)
	return out
}

package review

import (
	"strings"
	"testing"
)

func TestWholeUnitIsItsOwnCall(t *testing.T) {
	chain := WholeUnit([]ChainSpan{{Path: "a.go", Name: "Total", Start: 3, End: 9}, {Path: "b.go", Name: "Count", Start: 1, End: 4}, {Path: "a.go", Name: "Sum", Start: 20, End: 30}}, 4, "## Changed code\n\n### Total in a.go lines 3-9\n    3 + x\n")
	small := &unit{path: "c.go", name: "One", start: 1, end: 2, text: "    1   y\n"}
	other := &unit{path: "d.go", name: "Two", start: 1, end: 2, text: "    1   z\n"}
	calls := PackUnits([]*unit{small, chain, other, small}, 10<<10)
	if len(calls) != 3 || len(calls[0]) != 1 || len(calls[1]) != 1 || calls[1][0] != chain || len(calls[2]) != 2 {
		t.Fatalf("calls = %v", calls)
	}
	in := UnitInput(calls[1])
	if in != "\n"+chain.text {
		t.Errorf("a chain is sent as written, got %q", in)
	}
	if strings.Join(chain.paths, ",") != "a.go,b.go" {
		t.Errorf("paths = %v", chain.paths)
	}
	if p := callPrompt(DrawSpec{}, calls[1]); p != ChainNote+UnitPrompt {
		t.Errorf("chain prompt = %q", p)
	}
	if p := callPrompt(DrawSpec{}, calls[0]); p != UnitPrompt {
		t.Errorf("plain prompt = %q", p)
	}
}

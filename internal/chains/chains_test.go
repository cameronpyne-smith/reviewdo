package chains

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/cameronpyne-smith/reviewdo/internal/diff"
)

type fixture struct {
	files map[string][]string
	index Index
	ids   map[string]int
}

func newFixture() *fixture {
	return &fixture{files: map[string][]string{}, index: Index{Version: 1, Language: "made-up"}, ids: map[string]int{}}
}

func (f *fixture) sym(path, name, kind string, lines int, parent string) *Symbol {
	start := len(f.files[path]) + 1
	for i := 0; i < lines; i++ {
		f.files[path] = append(f.files[path], fmt.Sprintf("%s line %d", name, i+1))
	}
	s := Symbol{Path: path, Name: name, Kind: kind, Start: start, End: start + lines - 1, Contract: "contract of " + name}
	if parent != "" {
		p := f.ids[parent]
		s.Parent = &p
		f.index.Symbols[p].End = s.End
	}
	f.ids[name] = len(f.index.Symbols)
	f.index.Symbols = append(f.index.Symbols, s)
	if len(f.index.Files) == 0 || f.index.Files[len(f.index.Files)-1] != path {
		f.index.Files = append(f.index.Files, path)
	}
	return &f.index.Symbols[len(f.index.Symbols)-1]
}

func (f *fixture) edge(from, to, kind string) {
	f.index.Edges = append(f.index.Edges, Edge{From: f.ids[from], To: f.ids[to], Kind: kind, Line: f.index.Symbols[f.ids[from]].Start})
}

func (f *fixture) change(names ...string) []*diff.File {
	added := map[string]map[int]bool{}
	var order []string
	for _, n := range names {
		s := f.index.Symbols[f.ids[n]]
		if added[s.Path] == nil {
			added[s.Path] = map[int]bool{}
			order = append(order, s.Path)
		}
		added[s.Path][s.End] = true
	}
	var b strings.Builder
	for _, p := range order {
		lines := f.files[p]
		fmt.Fprintf(&b, "diff --git a/%s b/%s\n--- a/%s\n+++ b/%s\n@@ -1,%d +1,%d @@\n", p, p, p, p, len(lines)-len(added[p]), len(lines))
		for i, l := range lines {
			if added[p][i+1] {
				b.WriteString("+" + l + "\n")
			} else {
				b.WriteString(" " + l + "\n")
			}
		}
	}
	return diff.Parse([]byte(b.String()))
}

func (f *fixture) build(o Options, files []*diff.File) []Unit {
	read := func(p string) (string, error) {
		l, ok := f.files[p]
		if !ok {
			return "", errors.New("missing")
		}
		return strings.Join(l, "\n") + "\n", nil
	}
	units, _ := Build(NewGraph(&f.index), files, read, func(p string) bool { return strings.Contains(p, "test") }, o)
	return units
}

func describe(units []Unit) []string {
	var out []string
	for _, u := range units {
		var parts []string
		for _, s := range u.Symbols {
			parts = append(parts, s.Role+":"+s.Name)
		}
		for _, s := range u.Seams {
			kind := s.Kind
			if s.Forced {
				kind += "!"
			}
			parts = append(parts, "~"+kind+":"+s.Name)
		}
		out = append(out, u.Kind+"/"+u.Role+" "+strings.Join(parts, " "))
	}
	return out
}

func check(t *testing.T, got []Unit, want ...string) {
	t.Helper()
	if d := describe(got); !reflect.DeepEqual(d, want) {
		t.Fatalf("got\n  %s\nwant\n  %s", strings.Join(d, "\n  "), strings.Join(want, "\n  "))
	}
}

func invoices() *fixture {
	f := newFixture()
	f.sym("invoice.ts", "saveInvoice", KindFunction, 4, "")
	f.sym("holiday.ts", "showHoliday", KindFunction, 4, "")
	f.sym("dates.ts", "formatDate", KindFunction, 4, "")
	f.sym("report.ts", "printReport", KindFunction, 4, "")
	f.edge("saveInvoice", "formatDate", "calls")
	f.edge("showHoliday", "formatDate", "calls")
	f.edge("printReport", "formatDate", "calls")
	return f
}

func TestSharedUntouchedHelperDoesNotJoin(t *testing.T) {
	f := invoices()
	check(t, f.build(DefaultOptions(), f.change("saveInvoice", "showHoliday")),
		"chain/entry changed:showHoliday ~contract:formatDate",
		"chain/entry changed:saveInvoice ~contract:formatDate")
}

func TestSharedChangedHelperIsRepeatedAndGetsItsOwnUsersUnit(t *testing.T) {
	f := invoices()
	check(t, f.build(DefaultOptions(), f.change("saveInvoice", "showHoliday", "formatDate")),
		"chain/entry changed:showHoliday changed:formatDate",
		"chain/entry changed:saveInvoice changed:formatDate",
		"chain/users changed:formatDate caller:printReport")
}

func TestUntouchedCallerStaysInTheOnlyChain(t *testing.T) {
	f := invoices()
	check(t, f.build(DefaultOptions(), f.change("saveInvoice", "formatDate")),
		"chain/entry changed:saveInvoice changed:formatDate caller:showHoliday caller:printReport")
	o := DefaultOptions()
	o.Callers = 0
	check(t, f.build(o, f.change("saveInvoice", "formatDate")),
		"chain/entry changed:saveInvoice changed:formatDate")
	o = DefaultOptions()
	o.CallerLimit = 1
	check(t, f.build(o, f.change("formatDate")),
		"chain/entry changed:formatDate caller:showHoliday ~caller:saveInvoice ~caller:printReport")
}

func store() *fixture {
	f := newFixture()
	f.sym("controller.cs", "InvoiceController.Save", KindFunction, 4, "")
	f.sym("istore.cs", "IInvoiceStore.Save", KindFunction, 1, "").Abstract = true
	f.sym("sqlstore.cs", "SqlInvoiceStore.Save", KindFunction, 4, "")
	f.sym("memstore.cs", "MemoryInvoiceStore.Save", KindFunction, 4, "")
	f.sym("job.cs", "NightlyJob.Run", KindFunction, 4, "")
	f.sym("startup.cs", "Startup.Main", KindFunction, 4, "")
	f.edge("InvoiceController.Save", "IInvoiceStore.Save", "calls")
	f.edge("NightlyJob.Run", "IInvoiceStore.Save", "calls")
	f.edge("Startup.Main", "NightlyJob.Run", "calls")
	f.edge("SqlInvoiceStore.Save", "IInvoiceStore.Save", EdgeImplements)
	f.edge("MemoryInvoiceStore.Save", "IInvoiceStore.Save", EdgeImplements)
	return f
}

func TestInterfaceIsACutUnlessTheImplementationChanged(t *testing.T) {
	f := store()
	check(t, f.build(DefaultOptions(), f.change("InvoiceController.Save")),
		"chain/entry changed:InvoiceController.Save ~interface:IInvoiceStore.Save")
	check(t, f.build(DefaultOptions(), f.change("SqlInvoiceStore.Save")),
		"chain/entry changed:SqlInvoiceStore.Save caller:InvoiceController.Save caller:NightlyJob.Run")
	check(t, f.build(DefaultOptions(), f.change("InvoiceController.Save", "SqlInvoiceStore.Save")),
		"chain/entry changed:InvoiceController.Save changed:SqlInvoiceStore.Save caller:NightlyJob.Run ~interface:IInvoiceStore.Save")
}

func TestCallersOfCallers(t *testing.T) {
	f := store()
	o := DefaultOptions()
	o.Callers = 2
	check(t, f.build(o, f.change("SqlInvoiceStore.Save")),
		"chain/entry changed:SqlInvoiceStore.Save caller:InvoiceController.Save caller:NightlyJob.Run caller:Startup.Main")
}

func TestBridgeJoinsAcrossOneUntouchedFunction(t *testing.T) {
	f := newFixture()
	f.sym("a.ts", "saveInvoice", KindFunction, 4, "")
	f.sym("b.ts", "buildTotals", KindFunction, 4, "")
	f.sym("c.ts", "roundAmount", KindFunction, 4, "")
	f.edge("saveInvoice", "buildTotals", "calls")
	f.edge("buildTotals", "roundAmount", "calls")
	check(t, f.build(DefaultOptions(), f.change("saveInvoice", "roundAmount")),
		"chain/entry changed:saveInvoice ~contract:buildTotals",
		"chain/entry changed:roundAmount caller:buildTotals")
	o := DefaultOptions()
	o.Bridge = true
	check(t, f.build(o, f.change("saveInvoice", "roundAmount")),
		"chain/entry changed:saveInvoice changed:roundAmount bridge:buildTotals")
}

func TestLoopIsOneEntry(t *testing.T) {
	f := newFixture()
	f.sym("a.ts", "ping", KindFunction, 3, "")
	f.sym("a.ts", "pong", KindFunction, 3, "")
	f.edge("ping", "pong", "calls")
	f.edge("pong", "ping", "calls")
	check(t, f.build(DefaultOptions(), f.change("ping", "pong")), "chain/entry changed:ping changed:pong")
}

func TestOverCapSplitsAndRecordsIt(t *testing.T) {
	f := newFixture()
	f.sym("a.ts", "first", KindFunction, 40, "")
	f.sym("b.ts", "second", KindFunction, 40, "")
	f.edge("first", "second", "calls")
	o := DefaultOptions()
	o.Cap = 1200
	units := f.build(o, f.change("first", "second"))
	check(t, units, "chain/entry changed:first ~split!:second", "chain/entry changed:second")
	if units[0].Name != "first" || units[1].Name != "first" {
		t.Fatalf("parts should carry the entry's name: %q %q", units[0].Name, units[1].Name)
	}
}

func TestEnumCountsOnlySwitchesFromUntouchedCode(t *testing.T) {
	f := newFixture()
	f.sym("status.cs", "Status", KindEnum, 5, "")
	f.sym("a.cs", "Label", KindFunction, 4, "")
	f.sym("b.cs", "IsOpen", KindFunction, 4, "")
	f.edge("Label", "Status", EdgeSwitches)
	f.edge("IsOpen", "Status", "reads")
	check(t, f.build(DefaultOptions(), f.change("Status")), "chain/entry changed:Status caller:Label")
}

func TestComponentPartsAndResidual(t *testing.T) {
	f := newFixture()
	f.sym("Row.svelte", "Row.svelte", KindComponent, 2, "")
	f.sym("Row.svelte", "Row.svelte#save", KindFunction, 3, "Row.svelte")
	f.sym("Row.svelte", "Row.svelte#form@6", KindBlock, 3, "Row.svelte")
	f.sym("Row.svelte", "Row.svelte#style", KindStyle, 3, "Row.svelte")
	f.sym("List.svelte", "List.svelte", KindComponent, 1, "")
	f.sym("List.svelte", "List.svelte#each@2", KindBlock, 3, "List.svelte")
	f.edge("Row.svelte#form@6", "Row.svelte#save", "calls")
	f.edge("List.svelte#each@2", "Row.svelte", EdgeConstructs)
	units := f.build(DefaultOptions(), f.change("Row.svelte#save", "Row.svelte#style"))
	check(t, units,
		"chain/entry changed:Row.svelte#save caller:Row.svelte#form@6 caller:List.svelte#each@2",
		"residual/ :")
	if !strings.Contains(units[1].Text, "+ Row.svelte#style line 3") {
		t.Fatalf("residual text:\n%s", units[1].Text)
	}
}

func TestTextShowsDiffCallersAndContracts(t *testing.T) {
	f := invoices()
	f.sym("util.ts", "pad", KindFunction, 2, "")
	f.edge("formatDate", "pad", "calls")
	files := f.change("formatDate")
	u := f.build(DefaultOptions(), files)[0]
	for _, want := range []string{
		"## Changed code\n\n### formatDate in dates.ts lines 1-4\n    1   formatDate line 1\n",
		"    4 + formatDate line 4\n",
		"## Code outside the chain that uses the changed code\n\n### showHoliday in holiday.ts lines 1-4 (not changed, uses formatDate at line 1)\n",
		"## Signatures of code the changed code uses\n\n### pad in util.ts lines 1-2 (not changed)\ncontract of pad\n",
	} {
		if !strings.Contains(u.Text, want) {
			t.Fatalf("missing %q in\n%s", want, u.Text)
		}
	}
	if u.Bytes != len(u.Text) || u.ChangedLines != 1 {
		t.Fatalf("bytes %d changed %d", u.Bytes, u.ChangedLines)
	}
	again := f.build(DefaultOptions(), files)
	if !reflect.DeepEqual(again[0], u) {
		t.Fatal("not deterministic")
	}
}

func TestTestsAndUnindexedFilesAreLeftForThePlainCut(t *testing.T) {
	f := invoices()
	f.sym("invoice.test.ts", "checksInvoice", KindFunction, 3, "")
	f.edge("checksInvoice", "saveInvoice", "calls")
	files := f.change("saveInvoice", "checksInvoice")
	raw := "diff --git a/notes.md b/notes.md\n--- a/notes.md\n+++ b/notes.md\n@@ -1 +1,2 @@\n one\n+two\n"
	files = append(files, diff.Parse([]byte(raw))...)
	units, rest := Build(NewGraph(&f.index), files, func(p string) (string, error) { return strings.Join(f.files[p], "\n"), nil }, func(p string) bool { return strings.Contains(p, "test") }, DefaultOptions())
	check(t, units, "chain/entry changed:saveInvoice ~contract:formatDate")
	if len(rest) != 2 || rest[0].Path != "invoice.test.ts" || rest[1].Path != "notes.md" {
		t.Fatalf("rest: %v", rest)
	}
}

func TestChangedTypeHeaderTravelsWithItsChangedMembers(t *testing.T) {
	f := newFixture()
	f.sym("store.cs", "Store", KindType, 2, "")
	f.sym("store.cs", "Store.Save", KindFunction, 3, "Store")
	f.sym("store.cs", "Store.Load", KindFunction, 3, "Store")
	f.sym("use.cs", "Use", KindFunction, 3, "")
	f.edge("Use", "Store", "uses")
	files := f.change("Store.Save", "Store.Load")
	raw := "diff --git a/store.cs b/store.cs\n--- a/store.cs\n+++ b/store.cs\n@@ -1,1 +1,2 @@\n Store line 1\n+Store line 2\n"
	files[0].Hunks = append(diff.Parse([]byte(raw))[0].Hunks, files[0].Hunks...)
	check(t, f.build(DefaultOptions(), files),
		"chain/entry changed:Store.Save changed:Store",
		"chain/entry changed:Store.Load changed:Store",
		"chain/users changed:Store caller:Use")
}

func TestCallerTooLargeForTheUnitIsShownAroundTheCall(t *testing.T) {
	f := newFixture()
	f.sym("a.ts", "small", KindFunction, 3, "")
	f.sym("b.ts", "huge", KindFunction, 200, "")
	f.edge("huge", "small", "calls")
	f.index.Edges[0].Line = 100
	o := DefaultOptions()
	o.Cap = 2000
	u := f.build(o, f.change("small"))[0]
	check(t, []Unit{u}, "chain/entry changed:small caller:huge")
	if !strings.Contains(u.Text, "only lines 88-112 shown") || strings.Contains(u.Text, "huge line 87\n") || !strings.Contains(u.Text, "  112   huge line 112\n") || u.Bytes > o.Cap {
		t.Fatalf("text:\n%s", u.Text)
	}
}

func TestSiblingsShowOtherChangedUsersOfAChangedField(t *testing.T) {
	f := newFixture()
	f.sym("doc.cs", "Doc.Strip", KindFunction, 3, "")
	f.sym("doc.cs", "Doc.KeyHash", KindField, 1, "")
	f.sym("doc.cs", "Doc.HasKey", KindField, 1, "")
	f.edge("Doc.Strip", "Doc.KeyHash", "writes")
	f.edge("Doc.HasKey", "Doc.KeyHash", "reads")
	files := f.change("Doc.Strip", "Doc.KeyHash", "Doc.HasKey")
	check(t, f.build(DefaultOptions(), files),
		"chain/entry changed:Doc.Strip changed:Doc.KeyHash sibling:Doc.HasKey",
		"chain/entry changed:Doc.HasKey changed:Doc.KeyHash sibling:Doc.Strip")
	o := DefaultOptions()
	o.Siblings = false
	check(t, f.build(o, files),
		"chain/entry changed:Doc.Strip changed:Doc.KeyHash",
		"chain/entry changed:Doc.HasKey changed:Doc.KeyHash")
}

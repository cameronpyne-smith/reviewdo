#!/usr/bin/env bash
set -u
cd "$(dirname "$0")"
./build.sh > /dev/null || { echo "FAIL: build"; exit 1; }
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
dotnet bin/index-cs.dll testdata "$tmp/a.json" 2> "$tmp/log" || { cat "$tmp/log"; echo "FAIL: indexer exited non-zero"; exit 1; }
dotnet bin/index-cs.dll testdata "$tmp/b.json" 2> /dev/null

pass=0
fail=0
DEFS='
def sid($n): [.symbols | to_entries[] | select(.value.name == $n) | .key][0];
def sym($n): .symbols[sid($n)];
def edge($a; $b; $k): sid($a) as $f | sid($b) as $t | any(.edges[]; .from == $f and .to == $t and .kind == $k);
def noedge($a; $b): sid($a) as $f | sid($b) as $t | all(.edges[]; .from != $f or .to != $t);
'
check() {
    if jq -e "$DEFS $1" "$tmp/a.json" > /dev/null 2>&1; then
        pass=$((pass + 1))
    else
        echo "FAIL: $1"
        fail=$((fail + 1))
    fi
}

if cmp -s "$tmp/a.json" "$tmp/b.json"; then pass=$((pass + 1)); else echo "FAIL: two runs differ"; fail=$((fail + 1)); fi

check '.version == 1 and .language == "csharp"'
check '.files == ["src/App/Checkout.cs","src/App/Program.cs","src/Billing/FileInvoiceStore.cs","src/Billing/IInvoiceStore.cs","src/Billing/Invoice.cs","src/Billing/Journal.cs","src/Billing/Ledger.History.cs","src/Billing/Ledger.Totals.cs","src/Billing/MemoryInvoiceStore.cs","src/Billing/MoneyExtensions.cs","src/Billing/Pricing.cs","src/Billing/StatusText.cs"]'
check '.skipped == [{"path":"scratch/Loose.cs","reason":"not in any project"},{"path":"src/App/Drafts/Sketch.cs","reason":"excluded by project file"}]'

check '[.symbols[] | [.path, .start, -.end]] as $k | $k == ($k | sort)'
check '[.edges[] | [.from, .to, .kind]] as $k | $k == ($k | unique)'
check '(.symbols | length) as $n | all(.edges[]; .from >= 0 and .from < $n and .to >= 0 and .to < $n and .from != .to)'
check '. as $d | all(.symbols[]; .end >= .start and ((has("parent") | not) or ($d.symbols[.parent] as $p | $p.start <= .start and $p.end >= .end)))'
check '. as $d | all(.edges[]; $d.symbols[.from].parent != .to)'

check 'sym("Invoice") | .kind == "type" and .start == 3 and .end == 13 and (has("parent") | not)'
check 'sym("IInvoiceStore.Save") | .kind == "function" and .start == 5 and .end == 6 and .abstract'
check 'sym("MemoryInvoiceStore.Save") | .start == 10 and .end == 14 and (.abstract | not)'
check 'sym("<top-level statements>") | .kind == "block" and .path == "src/App/Program.cs" and .start == 3 and .end == 5 and .contract == ""'
check 'sym("InvoiceStatus") | .kind == "enum" and .start == 15 and .end == 20'
check 'sym("Journal.Entry").parent == sid("Journal") and sym("Journal.Entry.Text").parent == sid("Journal.Entry")'
check 'sym("IInvoiceStore.Count").abstract and sym("PriceRule.Apply").abstract'
check '(sym("IInvoiceStore.Describe").abstract | not) and (sym("PriceRule.Describe").abstract | not) and (sym("IInvoiceStore").abstract | not)'
check '[.symbols[] | select(.name == "Invoice.Id" or .name == "Invoice.Amount")] == []'
check '[.symbols[] | select(.name == "Ledger") | .path] == ["src/Billing/Ledger.History.cs", "src/Billing/Ledger.Totals.cs"]'
check '[.symbols[] | select(.kind == "enum") | .name] == ["InvoiceStatus"]'

check 'sym("IInvoiceStore.Save").contract == "/// <summary>Stores an invoice.</summary>\nvoid Save(Invoice invoice)"'
check 'sym("Invoice.Status").contract == "public InvoiceStatus Status { get; init; } = InvoiceStatus.Draft;"'
check 'sym("FileInvoiceStore").contract == "public sealed class FileInvoiceStore(string folder) : IInvoiceStore\n    public string Folder { get; } = folder;\n    void IInvoiceStore.Save(Invoice invoice)\n    Invoice? IInvoiceStore.Find(string id)\n    int IInvoiceStore.Count { get; }"'
check 'sym("Invoice").contract | startswith("/// <summary>An invoice line total.</summary>\n/// <param name=\"Id\">Invoice number.</param>\n[Serializable]\npublic record Invoice(string Id, decimal Amount)\n")'
check 'sym("InvoiceStatus").contract == "public enum InvoiceStatus\n{\n    Draft,\n    Sent,\n    Paid,\n}"'
check 'sym("MemoryInvoiceStore.Find").contract == "public Invoice? Find(string id)"'

check 'edge("Checkout.Pay"; "IInvoiceStore.Save"; "calls")'
check 'noedge("Checkout.Pay"; "MemoryInvoiceStore.Save")'
check 'edge("MemoryInvoiceStore.Save"; "IInvoiceStore.Save"; "implements")'
check 'edge("MemoryInvoiceStore.Count"; "IInvoiceStore.Count"; "implements")'
check 'edge("FileInvoiceStore.IInvoiceStore.Save"; "IInvoiceStore.Save"; "implements")'
check 'edge("FlushBase.Flush"; "IFlushable.Flush"; "implements")'
check 'edge("DiscountRule.Apply"; "PriceRule.Apply"; "implements")'
check 'edge("DiscountRule.Describe"; "PriceRule.Describe"; "overrides")'
check 'edge("DiscountRule.Describe"; "PriceRule.Describe"; "calls")'
check 'edge("StatusText.Label"; "InvoiceStatus"; "switches")'
check 'edge("StatusText.IsOpen"; "InvoiceStatus"; "switches")'
check 'edge("StatusText.IsFinal"; "InvoiceStatus"; "switches")'
check 'edge("StatusText.Label"; "InvoiceStatus"; "reads")'
check 'edge("Checkout.Pay"; "MoneyExtensions.WithTax"; "calls")'
check 'edge("Checkout.Pay"; "MoneyExtensions.FirstOr"; "calls")'
check 'edge("Checkout.Pay"; "StatusText.IsFinal"; "uses")'
check 'edge("Checkout.Pay"; "PriceRule.Apply"; "calls")'
check 'edge("Checkout.Pay"; "DiscountRule"; "constructs")'
check 'edge("Checkout.Pay"; "DiscountRule.Percent"; "writes")'
check 'edge("Checkout.Pay"; "Invoice"; "constructs")'
check 'edge("Checkout.Pay"; "Invoice.Customer"; "writes")'
check 'edge("Checkout.Pay"; "Journal.Entry"; "constructs")'
check 'edge("Checkout.Pay"; "Journal.Entry.Text"; "writes")'
check 'edge("Checkout.Pay"; "Journal.Entry.Text"; "reads")'
check 'noedge("Checkout.Pay"; "Journal")'
check 'edge("Checkout.Pay"; "Ledger.Total"; "uses")'
check 'edge("Checkout.Checkout"; "Checkout.store"; "writes")'
check 'edge("Checkout.Checkout"; "IInvoiceStore"; "uses")'
check 'edge("Checkout.ledger"; "Ledger"; "constructs")'
check 'edge("MemoryInvoiceStore.Save"; "MemoryInvoiceStore.writes"; "writes")'
check 'edge("MemoryInvoiceStore.Save"; "MemoryInvoiceStore.items"; "reads")'
check 'edge("MemoryInvoiceStore.Save"; "Invoice"; "reads")'
check 'edge("Ledger.Add"; "Ledger.Total"; "writes")'
check 'edge("Ledger.Record"; "Ledger.Add"; "calls")'
check 'edge("Invoice.Paid"; "Invoice.Status"; "writes")'
check 'edge("MemoryInvoiceStore"; "IInvoiceStore"; "uses")'
check 'edge("<top-level statements>"; "Checkout.Checkout"; "constructs")'
check 'edge("<top-level statements>"; "MemoryInvoiceStore"; "constructs")'
check 'edge("<top-level statements>"; "Checkout.Pay"; "calls")'
check 'edge("<top-level statements>"; "InvoiceStatus"; "reads")'
check 'sid("Checkout.Checkout") as $c | [.edges[] | select(.kind == "constructs" and .to == $c)][0].line == 3'
check 'sym("<top-level statements>").unresolved >= 2 and sym("Checkout.Pay").unresolved == 0 and sym("Checkout.Pay").refs > 20'

echo "$pass passed, $fail failed"
[ "$fail" -eq 0 ]

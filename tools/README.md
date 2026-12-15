# Indexers

`reviewdo chains` cuts a pull request into chains of logic. To do that it needs to know, for the head commit, which symbol each reference really points at. That comes from each language's own compiler, so it lives here as two optional programs outside the Go binary:

| directory | language | built on |
|---|---|---|
| `index-cs` | C# | Roslyn, as shipped in the .NET SDK |
| `index-ts` | TypeScript, JavaScript, Svelte | `scip-typescript` |

Both write the same JSON file, described below. The Go code only reads that file. Without an index reviewdo falls back to the units it cuts today.

## Safety rules for an indexer

- It reads source files as text and library files as metadata. It never restores packages, builds the project, runs project scripts, or loads a configuration file as code.
- It needs no network and is run with networking off.
- It is given a throwaway copy of the tree and may write inside it. It writes nothing else except the output file.
- A file it cannot index is skipped and reported, never fatal.

## Running

```
dotnet tools/index-cs/bin/index-cs.dll <root> <out.json> [--packages <dir>]... [--refs <dir>]...
node tools/index-ts/index.mjs <root> <out.json>
```

`<root>` is the tree at the head commit. `--packages` names a directory laid out as `<id>/<version>/lib/<framework>/*.dll`, like `~/.nuget/packages`. `--refs` names a directory of reference assemblies; by default the ones beside the running .NET are used.

## Index format

One JSON object.

```json
{
  "version": 1,
  "language": "csharp",
  "files": ["src/Billing/InvoiceStore.cs"],
  "skipped": [{"path": "src/Old/Legacy.cs", "reason": "not in any project"}],
  "symbols": [
    {
      "path": "src/Billing/InvoiceStore.cs",
      "name": "InvoiceStore.Save",
      "kind": "function",
      "start": 12,
      "end": 31,
      "parent": 3,
      "abstract": false,
      "contract": "/// <summary>Stores an invoice.</summary>\npublic Task Save(Invoice invoice)",
      "refs": 9,
      "unresolved": 1
    }
  ],
  "edges": [
    {"from": 4, "to": 9, "kind": "calls", "line": 20}
  ]
}
```

Paths are relative to `<root>` with forward slashes. Lines are 1-based and inclusive. A symbol's id is its position in `symbols`, and `from`, `to` and `parent` are ids. Output is deterministic: symbols sorted by path, then start, then end descending; edges sorted by from, to, kind.

### files and skipped

`files` lists every file that was indexed, sorted. A file in the language that is not listed gets the fallback cut. `skipped` says why, for reporting.

### symbols

| field | meaning |
|---|---|
| `path` | file holding the symbol |
| `name` | readable name, qualified by its containing type or component: `InvoiceStore.Save`, `formatDate`, `InvoiceRow.svelte#form` |
| `kind` | one of the kinds below |
| `start`, `end` | the whole declaration, including documentation comment and attributes or decorators above it |
| `parent` | id of the containing symbol, omitted at top level |
| `abstract` | true for a member with no body that others implement: interface members, abstract members |
| `contract` | what a reader is shown in place of the body, see below |
| `refs` | references inside this symbol that should resolve to something in the repository or its libraries |
| `unresolved` | how many of those did not resolve |

Kinds:

| kind | what |
|---|---|
| `function` | function, method, constructor, operator, arrow function bound to a top-level name |
| `type` | class, struct, record, interface, type alias |
| `enum` | enum, with its members inside it |
| `field` | field, property, constant, top-level variable, interface or type member, component prop |
| `block` | top-level statements, a Svelte reactive statement, a top-level Svelte markup element or block |
| `component` | a whole Svelte file |
| `style` | a Svelte `<style>` section |

Symbols nest by line range. A type contains its members; a component contains its script symbols, markup blocks and style. Functions inside functions are not symbols: they belong to the enclosing one. A line belongs to the innermost symbol that contains it, so a type or component owns only the lines none of its children own.

### contract

Text only, no body:

- `function`: documentation comment, attributes, signature.
- `field`: documentation comment and declaration. For a property with accessor bodies, the declaration without the bodies.
- `type`: documentation comment, header, then the signature of each member, at most 60 lines, ending in a line `...` when cut.
- `enum`: the whole enum.
- `component`: its props and the events it dispatches.
- `block`, `style`: empty.

### edges

An edge runs from the innermost symbol containing a reference to the symbol referenced. Only edges between symbols in this index are written. An edge from a symbol to itself, or to a symbol that contains it, is left out. One edge per `from`, `to`, `kind`, with the first line it occurs on.

| kind | meaning |
|---|---|
| `calls` | invokes a function |
| `constructs` | creates an instance of a type, or uses a Svelte component in markup; points at the constructor when it is a symbol, else the type or component |
| `reads` | reads a field |
| `writes` | assigns a field, or passes a prop to a component |
| `uses` | any other reference: a type in a signature, a base type, a generic argument, `typeof`, a function passed by name |
| `switches` | has a `switch` over this enum, or a pattern match over its members |
| `implements` | a member that fulfils an `abstract` member |
| `overrides` | a member that overrides a non-abstract base member |

A reference to an enum member is a `reads` edge to the enum.

## Tests

Each indexer has fixtures of made-up code under `testdata/` and a test that runs it and compares the index. No code from private repositories goes in this repository, in fixtures or anywhere else.

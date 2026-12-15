using System.Collections.Concurrent;
using Microsoft.CodeAnalysis;
using Microsoft.CodeAnalysis.CSharp;
using Microsoft.CodeAnalysis.CSharp.Syntax;
using Microsoft.CodeAnalysis.Text;

enum EdgeKind { calls, constructs, reads, writes, uses, switches, implements, overrides }

sealed class Symbol
{
    public FileUnit File;
    public Symbol Parent;
    public string Name, Kind, Contract;
    public int Start, End, Depth, Pos, Id = -1, Refs, Unresolved;
    public bool Abstract;
}

sealed record Edge(Symbol From, Symbol To, EdgeKind Kind, int Line);

sealed class FileUnit
{
    public string Path, Rel, Error;
    public Project Project;
    public SyntaxTree Tree;
    public List<Symbol> Symbols = new();
    public Dictionary<(int, int), Symbol> Owners = new();
    public List<(int Pos, Symbol Symbol)> Keys = new();
    public List<Edge> Edges = new();
}

sealed class Indexer
{
    readonly Dictionary<(string, int), Symbol> keys = new();
    readonly ConcurrentDictionary<ISymbol, Symbol> map = new(SymbolEqualityComparer.Default);
    public List<FileUnit> Files;
    public List<Symbol> Symbols;
    public List<Edge> Edges;

    public static int Compare(Symbol a, Symbol b)
    {
        var c = string.CompareOrdinal(a.File.Rel, b.File.Rel);
        if (c == 0) c = a.Start.CompareTo(b.Start);
        if (c == 0) c = b.End.CompareTo(a.End);
        if (c == 0) c = a.Pos.CompareTo(b.Pos);
        if (c == 0) c = a.Depth.CompareTo(b.Depth);
        return c;
    }

    public void Run(Workspace ws)
    {
        Files = ws.Owner.Select(kv => new FileUnit { Path = kv.Key, Rel = Path.GetRelativePath(ws.Root, kv.Key).Replace('\\', '/'), Project = kv.Value, Tree = ws.Tree(kv.Key) })
            .OrderBy(f => f.Rel, StringComparer.Ordinal).ToList();
        Parallel.ForEach(Files, f =>
        {
            try { new Declarations(f).Collect(); }
            catch (Exception e) { f.Error = "index error: " + Workspace.Short(e); }
        });
        foreach (var f in Files.Where(f => f.Error == null))
            foreach (var (pos, s) in f.Keys) keys[(f.Path, pos)] = s;
        Parallel.ForEach(Files, f =>
        {
            if (f.Error != null) return;
            try { new References(this, f).Run(); }
            catch (Exception e) { f.Error = "index error: " + Workspace.Short(e); }
        });
        Symbols = Files.Where(f => f.Error == null).SelectMany(f => f.Symbols).ToList();
        Symbols.Sort(Compare);
        for (int i = 0; i < Symbols.Count; i++) Symbols[i].Id = i;
        var first = new Dictionary<(int, int, EdgeKind), int>();
        foreach (var e in Files.Where(f => f.Error == null).SelectMany(f => f.Edges))
        {
            if (e.From.Id < 0 || e.To.Id < 0) continue;
            var k = (e.From.Id, e.To.Id, e.Kind);
            if (!first.TryGetValue(k, out var line) || e.Line < line) first[k] = e.Line;
        }
        Edges = first.Select(kv => new Edge(Symbols[kv.Key.Item1], Symbols[kv.Key.Item2], kv.Key.Item3, kv.Value))
            .OrderBy(e => e.From.Id).ThenBy(e => e.To.Id).ThenBy(e => e.Kind.ToString(), StringComparer.Ordinal).ToList();
    }

    public Symbol Map(ISymbol s) => s == null ? null : map.GetOrAdd(s, Resolve);

    Symbol Resolve(ISymbol s)
    {
        if (s is IMethodSymbol { ReducedFrom: { } reduced }) s = reduced;
        s = s.OriginalDefinition;
        if (s is IMethodSymbol { AssociatedSymbol: { } a }) s = a.OriginalDefinition;
        if (s is IFieldSymbol { AssociatedSymbol: { } fa }) s = fa.OriginalDefinition;
        for (; s != null && s is not INamespaceSymbol; s = s.ContainingSymbol)
        {
            Symbol best = null;
            foreach (var r in s.DeclaringSyntaxReferences)
                if (keys.TryGetValue((r.SyntaxTree.FilePath, r.Span.Start), out var k) && (best == null || Compare(k, best) < 0)) best = k;
            if (best != null) return best;
            if (!s.Locations.Any(l => l.IsInSource)) return null;
        }
        return null;
    }
}

sealed class Declarations
{
    readonly FileUnit f;
    readonly SourceText text;

    public Declarations(FileUnit f)
    {
        this.f = f;
        text = f.Tree.GetText();
    }

    public void Collect()
    {
        var root = (CompilationUnitSyntax)f.Tree.GetRoot();
        var globals = root.Members.OfType<GlobalStatementSyntax>().ToList();
        if (globals.Count > 0)
        {
            var b = Add(globals[0], "<top-level statements>", "block", null, false, "");
            b.Start = Line(globals[0].SpanStart);
            b.End = EndLine(globals[^1]);
            foreach (var g in globals) f.Owners[(g.SpanStart, g.RawKind)] = b;
            f.Keys.Add((root.SpanStart, b));
        }
        Members(root.Members, null, "", false);
    }

    void Members(SyntaxList<MemberDeclarationSyntax> members, Symbol parent, string prefix, bool inInterface)
    {
        foreach (var m in members)
        {
            switch (m)
            {
                case BaseNamespaceDeclarationSyntax ns:
                    Members(ns.Members, parent, prefix, false);
                    break;
                case ExtensionBlockDeclarationSyntax eb:
                    Members(eb.Members, parent, prefix, false);
                    break;
                case TypeDeclarationSyntax t:
                {
                    var s = Add(t, prefix + t.Identifier.Text, "type", parent, false, TypeContract(t));
                    f.Keys.Add((t.SpanStart, s));
                    Members(t.Members, s, s.Name + ".", t is InterfaceDeclarationSyntax);
                    break;
                }
                case EnumDeclarationSyntax e:
                    f.Keys.Add((e.SpanStart, Add(e, prefix + e.Identifier.Text, "enum", parent, false, Block(StartPos(e), e.Span.End))));
                    break;
                case DelegateDeclarationSyntax d:
                    f.Keys.Add((d.SpanStart, Add(d, prefix + d.Identifier.Text, "type", parent, false, Block(StartPos(d), d.Span.End))));
                    break;
                case BaseMethodDeclarationSyntax bm:
                    f.Keys.Add((bm.SpanStart, Add(bm, prefix + MethodName(bm), "function", parent, IsAbstract(bm, inInterface), Block(StartPos(bm), HeaderEnd(bm)))));
                    break;
                case BasePropertyDeclarationSyntax bp:
                    f.Keys.Add((bp.SpanStart, Add(bp, prefix + PropertyName(bp), "field", parent, IsAbstract(bp, inInterface), Block(StartPos(bp), HeaderEnd(bp)) + Accessors(bp))));
                    break;
                case BaseFieldDeclarationSyntax bf:
                {
                    var vars = bf.Declaration.Variables;
                    var s = Add(bf, prefix + vars[0].Identifier.Text, "field", parent, IsAbstract(bf, inInterface), Block(StartPos(bf), vars[0].SpanStart) + " " + Variables(bf));
                    foreach (var v in vars) f.Keys.Add((v.SpanStart, s));
                    break;
                }
            }
        }
    }

    Symbol Add(MemberDeclarationSyntax node, string name, string kind, Symbol parent, bool isAbstract, string contract)
    {
        var s = new Symbol
        {
            File = f, Parent = parent, Name = name, Kind = kind, Contract = contract, Abstract = isAbstract,
            Start = Line(StartPos(node)), End = EndLine(node), Depth = parent == null ? 0 : parent.Depth + 1, Pos = node.SpanStart,
        };
        f.Symbols.Add(s);
        f.Owners[(node.SpanStart, node.RawKind)] = s;
        return s;
    }

    int Line(int pos) => text.Lines.GetLineFromPosition(pos).LineNumber + 1;

    int EndLine(SyntaxNode n) => Line(Math.Max(n.SpanStart, n.Span.End - 1));

    static int StartPos(SyntaxNode n)
    {
        var pos = n.SpanStart;
        var trivia = n.GetLeadingTrivia();
        for (int i = trivia.Count - 1; i >= 0; i--)
        {
            var t = trivia[i];
            if (t.IsKind(SyntaxKind.SingleLineDocumentationCommentTrivia) || t.IsKind(SyntaxKind.MultiLineDocumentationCommentTrivia)) pos = t.FullSpan.Start;
            else if (!t.IsKind(SyntaxKind.WhitespaceTrivia) && !t.IsKind(SyntaxKind.EndOfLineTrivia) && !t.IsKind(SyntaxKind.SingleLineCommentTrivia) && !t.IsKind(SyntaxKind.MultiLineCommentTrivia)) break;
        }
        return pos;
    }

    static string MethodName(BaseMethodDeclarationSyntax m) => m switch
    {
        MethodDeclarationSyntax x => Explicit(x.ExplicitInterfaceSpecifier) + x.Identifier.Text,
        ConstructorDeclarationSyntax x => x.Identifier.Text,
        DestructorDeclarationSyntax x => "~" + x.Identifier.Text,
        OperatorDeclarationSyntax x => Explicit(x.ExplicitInterfaceSpecifier) + "operator " + x.OperatorToken.Text,
        ConversionOperatorDeclarationSyntax x => Explicit(x.ExplicitInterfaceSpecifier) + x.ImplicitOrExplicitKeyword.Text + " operator " + x.Type,
        _ => m.Kind().ToString(),
    };

    static string PropertyName(BasePropertyDeclarationSyntax p) => p switch
    {
        PropertyDeclarationSyntax x => Explicit(x.ExplicitInterfaceSpecifier) + x.Identifier.Text,
        IndexerDeclarationSyntax x => Explicit(x.ExplicitInterfaceSpecifier) + "this[]",
        EventDeclarationSyntax x => Explicit(x.ExplicitInterfaceSpecifier) + x.Identifier.Text,
        _ => p.Kind().ToString(),
    };

    static string Explicit(ExplicitInterfaceSpecifierSyntax e) => e == null ? "" : e.Name + ".";

    static bool IsAbstract(MemberDeclarationSyntax m, bool inInterface)
    {
        if (m.Modifiers.Any(SyntaxKind.AbstractKeyword)) return true;
        if (!inInterface || m.Modifiers.Any(SyntaxKind.StaticKeyword)) return false;
        return m switch
        {
            BaseMethodDeclarationSyntax b => b.Body == null && b.ExpressionBody == null,
            PropertyDeclarationSyntax p => p.ExpressionBody == null && NoBodies(p.AccessorList),
            IndexerDeclarationSyntax i => i.ExpressionBody == null && NoBodies(i.AccessorList),
            EventDeclarationSyntax e => NoBodies(e.AccessorList),
            EventFieldDeclarationSyntax => true,
            _ => false,
        };
    }

    static bool NoBodies(AccessorListSyntax l) => l == null || l.Accessors.All(a => a.Body == null && a.ExpressionBody == null);

    static int HeaderEnd(BaseMethodDeclarationSyntax m) =>
        (m as ConstructorDeclarationSyntax)?.Initializer?.SpanStart ?? m.Body?.SpanStart ?? m.ExpressionBody?.SpanStart ?? (Present(m.SemicolonToken) ? m.SemicolonToken.SpanStart : m.Span.End);

    static int HeaderEnd(BasePropertyDeclarationSyntax p) =>
        p.AccessorList?.SpanStart ?? (p as PropertyDeclarationSyntax)?.ExpressionBody?.SpanStart ?? (p as IndexerDeclarationSyntax)?.ExpressionBody?.SpanStart ?? p.Span.End;

    static int HeaderEnd(BaseTypeDeclarationSyntax t) =>
        Present(t.OpenBraceToken) ? t.OpenBraceToken.SpanStart : Present(t.SemicolonToken) ? t.SemicolonToken.SpanStart : t.Span.End;

    static bool Present(SyntaxToken t) => !t.IsKind(SyntaxKind.None) && !t.IsMissing;

    static int AfterAttributes(MemberDeclarationSyntax m) => m.AttributeLists.Count == 0 ? m.SpanStart : m.AttributeLists.Last().GetLastToken().GetNextToken().SpanStart;

    string Accessors(BasePropertyDeclarationSyntax p)
    {
        var s = p.AccessorList == null ? " { get; }" : " { " + string.Join(" ", p.AccessorList.Accessors.Select(a => string.Concat(a.Modifiers.Select(t => t.Text + " ")) + a.Keyword.Text + ";")) + " }";
        if (p is PropertyDeclarationSyntax { Initializer: { } i }) s += " " + Initializer(i) + ";";
        return s;
    }

    string Variables(BaseFieldDeclarationSyntax f) =>
        string.Join(", ", f.Declaration.Variables.Select(v => v.Identifier.Text + (v.Initializer == null ? "" : " " + Initializer(v.Initializer)))) + ";";

    string Initializer(EqualsValueClauseSyntax i) => Line(i.SpanStart) == EndLine(i) ? OneLine(i.SpanStart, i.Span.End) : "= ...";

    string TypeContract(TypeDeclarationSyntax t)
    {
        var lines = Block(StartPos(t), HeaderEnd(t)).Split('\n').ToList();
        foreach (var m in t.Members)
            if (Signature(m) is { } sig) lines.Add("    " + sig);
        if (lines.Count > 60) lines = lines.Take(59).Append("...").ToList();
        return string.Join("\n", lines);
    }

    string Signature(MemberDeclarationSyntax m)
    {
        var from = AfterAttributes(m);
        return m switch
        {
            BaseTypeDeclarationSyntax t => OneLine(from, HeaderEnd(t)),
            DelegateDeclarationSyntax d => OneLine(from, d.Span.End),
            BaseMethodDeclarationSyntax b => OneLine(from, HeaderEnd(b)),
            BasePropertyDeclarationSyntax p => OneLine(from, HeaderEnd(p)) + Accessors(p),
            BaseFieldDeclarationSyntax bf => OneLine(from, bf.Declaration.Variables[0].SpanStart) + " " + Variables(bf),
            _ => null,
        };
    }

    static IEnumerable<string> Lines(string s) => s.Replace("\r\n", "\n").Replace('\r', '\n').Split('\n');

    string OneLine(int from, int to) => string.Join(" ", Lines(text.ToString(TextSpan.FromBounds(from, Math.Max(from, to)))).Select(l => l.Trim()).Where(l => l.Length > 0));

    string Block(int from, int to)
    {
        var line = text.Lines.GetLineFromPosition(from);
        var lead = text.ToString(TextSpan.FromBounds(line.Start, from));
        var whole = string.IsNullOrWhiteSpace(lead);
        var lines = Lines(text.ToString(TextSpan.FromBounds(whole ? line.Start : from, Math.Max(from, to)))).Select(l => l.TrimEnd()).ToList();
        while (lines.Count > 0 && lines[^1].Length == 0) lines.RemoveAt(lines.Count - 1);
        var body = lines.Skip(whole ? 0 : 1).Where(l => l.Length > 0).ToList();
        var indent = body.Count == 0 ? 0 : body.Min(l => l.Length - l.TrimStart().Length);
        for (int i = whole ? 0 : 1; i < lines.Count; i++)
            lines[i] = lines[i].Substring(Math.Min(indent, lines[i].Length - lines[i].TrimStart().Length));
        return string.Join("\n", lines);
    }
}

sealed class References
{
    readonly Indexer ix;
    readonly FileUnit f;
    readonly SemanticModel model;
    readonly SourceText text;

    public References(Indexer ix, FileUnit f)
    {
        this.ix = ix;
        this.f = f;
        model = f.Project.Compilation.GetSemanticModel(f.Tree);
        text = f.Tree.GetText();
    }

    public void Run()
    {
        var stack = new Stack<(Symbol Symbol, int End)>();
        foreach (var node in f.Tree.GetRoot().DescendantNodes())
        {
            while (stack.Count > 0 && node.SpanStart >= stack.Peek().End) stack.Pop();
            if (node is MemberDeclarationSyntax && f.Owners.TryGetValue((node.SpanStart, node.RawKind), out var declared))
            {
                stack.Push((declared, node.Span.End));
                Declared(node, declared);
            }
            if (stack.Count == 0) continue;
            var owner = stack.Peek().Symbol;
            switch (node)
            {
                case SimpleNameSyntax n:
                    Name(n, owner);
                    break;
                case BaseObjectCreationExpressionSyntax c:
                    Edge(owner, (Resolve(model.GetSymbolInfo(c)) is IMethodSymbol ctor ? ix.Map(ctor) : null) ?? Type(model.GetTypeInfo(c).Type), EdgeKind.constructs, Line(c.NewKeyword.SpanStart));
                    break;
                case WithExpressionSyntax w:
                    Edge(owner, Type(model.GetTypeInfo(w).Type), EdgeKind.constructs, Line(w.WithKeyword.SpanStart));
                    break;
                case ElementAccessExpressionSyntax or ElementBindingExpressionSyntax:
                    if (Resolve(model.GetSymbolInfo(node)) is IPropertySymbol indexer)
                        Edge(owner, ix.Map(indexer), IsWrite((ExpressionSyntax)node) ? EdgeKind.writes : EdgeKind.reads, Line(node.SpanStart));
                    break;
                case ConstructorInitializerSyntax or PrimaryConstructorBaseTypeSyntax:
                    Edge(owner, ix.Map(Resolve(model.GetSymbolInfo(node))), EdgeKind.calls, Line(node.SpanStart));
                    break;
                case BinaryExpressionSyntax or PrefixUnaryExpressionSyntax or PostfixUnaryExpressionSyntax or CastExpressionSyntax:
                    if (model.GetSymbolInfo(node).Symbol is IMethodSymbol { MethodKind: MethodKind.UserDefinedOperator or MethodKind.Conversion } op)
                        Edge(owner, ix.Map(op), EdgeKind.calls, Line(node.SpanStart));
                    break;
                case SwitchStatementSyntax ss:
                    Switch(owner, model.GetTypeInfo(ss.Expression).Type, ss.SwitchKeyword);
                    break;
                case SwitchExpressionSyntax se:
                    Switch(owner, model.GetTypeInfo(se.GoverningExpression).Type, se.SwitchKeyword);
                    break;
            }
        }
    }

    int Line(int pos) => text.Lines.GetLineFromPosition(pos).LineNumber + 1;

    static int LineOf(ISymbol s) => s.Locations.FirstOrDefault(l => l.IsInSource) is { } l ? l.GetLineSpan().StartLinePosition.Line + 1 : 0;

    static ISymbol Resolve(SymbolInfo i) => i.Symbol ?? (i.CandidateSymbols.Length == 1 ? i.CandidateSymbols[0] : null);

    static ITypeSymbol Unwrap(ITypeSymbol t) => t is INamedTypeSymbol { OriginalDefinition.SpecialType: SpecialType.System_Nullable_T } n ? n.TypeArguments[0] : t;

    Symbol Type(ITypeSymbol t) => t is INamedTypeSymbol ? ix.Map(t) : null;

    void Edge(Symbol from, Symbol to, EdgeKind kind, int line)
    {
        if (from == null || to == null || from == to) return;
        for (var p = from.Parent; p != null; p = p.Parent)
            if (p == to) return;
        if (kind == EdgeKind.calls && to.Kind is "type" or "enum") kind = EdgeKind.uses;
        f.Edges.Add(new Edge(from, to, kind, line));
    }

    void Switch(Symbol owner, ITypeSymbol t, SyntaxToken keyword)
    {
        if (Unwrap(t) is { TypeKind: TypeKind.Enum } e) Edge(owner, ix.Map(e), EdgeKind.switches, Line(keyword.SpanStart));
    }

    void Declared(SyntaxNode node, Symbol declared)
    {
        switch (node)
        {
            case BaseFieldDeclarationSyntax bf:
                foreach (var v in bf.Declaration.Variables) Member(model.GetDeclaredSymbol(v), declared);
                break;
            case BaseMethodDeclarationSyntax or BasePropertyDeclarationSyntax:
                Member(model.GetDeclaredSymbol(node), declared);
                break;
            case TypeDeclarationSyntax t when t is not InterfaceDeclarationSyntax:
                Interfaces(model.GetDeclaredSymbol(t) as INamedTypeSymbol);
                break;
        }
    }

    void Member(ISymbol s, Symbol declared)
    {
        if (s == null) return;
        var line = LineOf(s);
        ISymbol overridden = s switch { IMethodSymbol m => m.OverriddenMethod, IPropertySymbol p => p.OverriddenProperty, IEventSymbol e => e.OverriddenEvent, _ => null };
        if (overridden != null) Edge(declared, ix.Map(overridden), overridden.IsAbstract ? EdgeKind.implements : EdgeKind.overrides, line);
        IEnumerable<ISymbol> explicits = s switch
        {
            IMethodSymbol m => m.ExplicitInterfaceImplementations,
            IPropertySymbol p => p.ExplicitInterfaceImplementations,
            IEventSymbol e => e.ExplicitInterfaceImplementations,
            _ => Enumerable.Empty<ISymbol>(),
        };
        foreach (var e in explicits) Edge(declared, ix.Map(e), EdgeKind.implements, line);
    }

    void Interfaces(INamedTypeSymbol t)
    {
        if (t == null) return;
        foreach (var i in t.AllInterfaces)
        {
            if (ix.Map(i) == null) continue;
            foreach (var m in i.GetMembers())
            {
                if (m is not (IMethodSymbol { MethodKind: MethodKind.Ordinary } or IPropertySymbol or IEventSymbol) || (m.IsStatic && !m.IsAbstract)) continue;
                var impl = t.FindImplementationForInterfaceMember(m);
                if (impl != null) Edge(ix.Map(impl), ix.Map(m), EdgeKind.implements, LineOf(impl));
            }
        }
    }

    static bool Excluded(ISymbol s) => s is ILocalSymbol or IParameterSymbol or IRangeVariableSymbol or INamespaceSymbol or ITypeParameterSymbol or IDiscardSymbol or ILabelSymbol or IPreprocessingSymbol;

    void Name(SimpleNameSyntax n, Symbol owner)
    {
        if (n.IsVar || n.IsUnmanaged || n.IsNotNull || n.IsNint || n.IsNuint) return;
        switch (n.Parent)
        {
            case InvocationExpressionSyntax inv when inv.Expression == n && n.Identifier.ValueText == "nameof":
            case NameColonSyntax { Parent: ArgumentSyntax { Parent: TupleExpressionSyntax } }:
            case NameEqualsSyntax { Parent: AnonymousObjectMemberDeclaratorSyntax }:
            case AliasQualifiedNameSyntax aq when aq.Alias == n:
                return;
        }
        var info = model.GetSymbolInfo(n);
        var s = info.Symbol;
        if (s == null && info.CandidateReason == CandidateReason.MemberGroup && info.CandidateSymbols.Length > 0) s = info.CandidateSymbols[0];
        if (s != null && s is not IErrorTypeSymbol)
        {
            if (Excluded(s)) return;
            owner.Refs++;
        }
        else
        {
            var candidates = s is IErrorTypeSymbol err ? err.CandidateSymbols : info.CandidateSymbols;
            if (candidates.Length > 0 && candidates.All(Excluded)) return;
            owner.Refs++;
            owner.Unresolved++;
            var inSource = candidates.Where(c => ix.Map(c) != null).ToList();
            if (inSource.Count != 1) return;
            s = inSource[0];
        }
        Reference(n, s, owner);
    }

    void Reference(SimpleNameSyntax n, ISymbol s, Symbol owner)
    {
        var line = Line(n.SpanStart);
        ExpressionSyntax expr = n.Parent switch
        {
            MemberAccessExpressionSyntax ma when ma.Name == n => ma,
            MemberBindingExpressionSyntax mb => mb,
            QualifiedNameSyntax q when q.Right == n => q,
            _ => n,
        };
        if (InNameof(n))
        {
            if (!IsQualifier(expr)) Edge(owner, ix.Map(s is IMethodSymbol { MethodKind: MethodKind.Constructor } c ? c.ContainingType : s), EdgeKind.uses, line);
            return;
        }
        switch (s)
        {
            case IMethodSymbol { MethodKind: MethodKind.Constructor or MethodKind.StaticConstructor } m:
                if (!IsCreationType(expr)) Edge(owner, ix.Map(m.ContainingType), EdgeKind.uses, line);
                break;
            case IMethodSymbol m:
                Edge(owner, ix.Map(m), expr.Parent is InvocationExpressionSyntax inv && inv.Expression == expr ? EdgeKind.calls : EdgeKind.uses, line);
                break;
            case IFieldSymbol { ContainingType.TypeKind: TypeKind.Enum } member:
                var e = ix.Map(member.ContainingType);
                Edge(owner, e, EdgeKind.reads, line);
                if (InPattern(expr)) Edge(owner, e, EdgeKind.switches, line);
                break;
            case IFieldSymbol or IPropertySymbol or IEventSymbol:
                Edge(owner, ix.Map(s), IsWrite(expr) ? EdgeKind.writes : EdgeKind.reads, line);
                break;
            case INamedTypeSymbol t:
                if (!IsCreationType(expr) && !IsQualifier(expr)) Edge(owner, ix.Map(t), EdgeKind.uses, line);
                break;
        }
    }

    static bool IsCreationType(ExpressionSyntax e) => e.Parent is ObjectCreationExpressionSyntax oc && oc.Type == e;

    bool IsQualifier(ExpressionSyntax e)
    {
        SimpleNameSyntax member = e.Parent switch
        {
            MemberAccessExpressionSyntax ma when ma.Expression == e => ma.Name,
            QualifiedNameSyntax q when q.Left == e => q.Right,
            _ => null,
        };
        return member != null && ix.Map(Resolve(model.GetSymbolInfo(member))) != null;
    }

    static bool InNameof(SyntaxNode n)
    {
        for (var p = n.Parent; p != null; p = p.Parent)
        {
            if (p is ArgumentSyntax { Parent: ArgumentListSyntax { Parent: InvocationExpressionSyntax { Expression: IdentifierNameSyntax { Identifier.ValueText: "nameof" } } } }) return true;
            if (p is ArgumentSyntax or StatementSyntax or MemberDeclarationSyntax or AnonymousFunctionExpressionSyntax) return false;
        }
        return false;
    }

    static bool InPattern(ExpressionSyntax e)
    {
        for (SyntaxNode c = e, p = e.Parent; p != null; c = p, p = p.Parent)
        {
            if (p is PatternSyntax or CaseSwitchLabelSyntax) return true;
            if (p is BinaryExpressionSyntax b && b.IsKind(SyntaxKind.IsExpression)) return b.Right == c;
            if (p is not ExpressionSyntax) return false;
        }
        return false;
    }

    static bool IsWrite(ExpressionSyntax e) => e.Parent switch
    {
        AssignmentExpressionSyntax a => a.Left == e,
        PrefixUnaryExpressionSyntax u => u.IsKind(SyntaxKind.PreIncrementExpression) || u.IsKind(SyntaxKind.PreDecrementExpression),
        PostfixUnaryExpressionSyntax u => u.IsKind(SyntaxKind.PostIncrementExpression) || u.IsKind(SyntaxKind.PostDecrementExpression),
        ArgumentSyntax { Parent: TupleExpressionSyntax t } => IsWrite(t),
        ArgumentSyntax a => a.RefKindKeyword.IsKind(SyntaxKind.OutKeyword) || a.RefKindKeyword.IsKind(SyntaxKind.RefKeyword),
        RefExpressionSyntax => true,
        NameEqualsSyntax { Parent: AttributeArgumentSyntax } => true,
        _ => false,
    };
}

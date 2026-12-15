using System.Collections.Concurrent;
using System.Text.RegularExpressions;
using System.Xml;
using System.Xml.Linq;
using Microsoft.CodeAnalysis;
using Microsoft.CodeAnalysis.CSharp;
using Microsoft.CodeAnalysis.CSharp.Syntax;
using Microsoft.CodeAnalysis.Text;

sealed class Project
{
    public string File, Dir, Name, Error;
    public List<string> Sources = new();
    public List<Project> References = new();
    public Dictionary<string, string> Packages = new(StringComparer.OrdinalIgnoreCase);
    public string GlobalUsings = "";
    public CSharpCompilation Compilation;
}

sealed class Workspace
{
    static readonly string[] SkipDirs = { "bin", "obj", "node_modules" };
    static readonly string[] BaseUsings = { "System", "System.Collections.Generic", "System.IO", "System.Linq", "System.Net.Http", "System.Threading", "System.Threading.Tasks" };
    static readonly string[] HostingUsings = { "Microsoft.Extensions.Configuration", "Microsoft.Extensions.DependencyInjection", "Microsoft.Extensions.Hosting", "Microsoft.Extensions.Logging" };
    static readonly string[] WebUsings = { "System.Net.Http.Json", "Microsoft.AspNetCore.Builder", "Microsoft.AspNetCore.Hosting", "Microsoft.AspNetCore.Http", "Microsoft.AspNetCore.Routing" };
    static readonly string[] Tfms = { "net10.0", "net9.0", "net8.0", "net7.0", "net6.0", "net5.0", "netcoreapp3.1", "netcoreapp3.0", "netcoreapp2.2", "netcoreapp2.1", "netcoreapp2.0", "netstandard2.1", "netstandard2.0", "netstandard1.6", "netstandard1.5", "netstandard1.4", "netstandard1.3", "netstandard1.2", "netstandard1.1", "netstandard1.0" };
    static readonly Comparer<string> Versions = Comparer<string>.Create((a, b) => CompareVersion(a, b) is var c && c != 0 ? c : string.CompareOrdinal(a, b));
    public static readonly CSharpParseOptions ParseOptions = new CSharpParseOptions(LanguageVersion.Preview, DocumentationMode.Parse, SourceCodeKind.Regular,
        new[] { "DEBUG", "TRACE", "NET", "NETCOREAPP", "NET10_0", "NET5_0_OR_GREATER", "NET6_0_OR_GREATER", "NET7_0_OR_GREATER", "NET8_0_OR_GREATER", "NET9_0_OR_GREATER", "NET10_0_OR_GREATER" });

    public readonly string Root;
    public readonly List<string> SourceFiles = new();
    public readonly List<Project> Projects = new();
    public readonly SortedDictionary<string, Project> Owner = new(StringComparer.Ordinal);
    public readonly List<(string Path, string Reason)> Skipped = new();
    readonly List<string> projectFiles = new();
    readonly Dictionary<string, XDocument> xml = new();
    readonly ConcurrentDictionary<string, MetadataReference> metadata = new();
    readonly ConcurrentDictionary<string, SyntaxTree> trees = new();
    readonly Dictionary<string, List<(string Version, string Dir)>> packages = new(StringComparer.OrdinalIgnoreCase);
    readonly Dictionary<string, List<string>> packageDlls = new();
    readonly Dictionary<string, List<(string Id, string Range)>> dependencies = new();
    readonly List<string> frameworkDlls = new();
    List<string> newestDlls = new();

    public Workspace(string root) => Root = root;

    public void Load(List<string> packageRoots, List<string> refDirs)
    {
        Walk(Root);
        SourceFiles.Sort(StringComparer.Ordinal);
        projectFiles.Sort(StringComparer.Ordinal);
        foreach (var d in refDirs.Count > 0 ? refDirs : DefaultRefDirs())
            if (Directory.Exists(d)) frameworkDlls.AddRange(Directory.GetFiles(d, "*.dll").OrderBy(x => x, StringComparer.Ordinal));
        ScanPackages(packageRoots);
        var byFile = new Dictionary<string, Project>();
        foreach (var f in projectFiles)
        {
            var p = new Project { File = f, Dir = Path.GetDirectoryName(f), Name = Path.GetFileNameWithoutExtension(f) };
            Projects.Add(p);
            byFile[f] = p;
        }
        foreach (var p in Projects)
            try { Evaluate(p, byFile); }
            catch (Exception e) { p.Error = Short(e); }
        var unreadable = new ConcurrentDictionary<string, string>();
        Parallel.ForEach(Projects.Where(p => p.Error == null).SelectMany(p => p.Sources).Distinct(), f =>
        {
            try { trees[f] = CSharpSyntaxTree.ParseText(SourceText.From(File.ReadAllText(f)), ParseOptions, f); }
            catch (Exception e) { unreadable[f] = "read error: " + Short(e); }
        });
        foreach (var p in Projects) p.Sources.RemoveAll(unreadable.ContainsKey);
        foreach (var p in Projects)
            try { Compile(p, new HashSet<Project>()); }
            catch (Exception e) { p.Error ??= Short(e); }
        foreach (var p in Projects)
            if (p.Compilation != null)
                foreach (var f in p.Sources) Owner.TryAdd(f, p);
        foreach (var f in SourceFiles)
        {
            if (Owner.ContainsKey(f)) continue;
            var near = Projects.Where(p => f.StartsWith(p.Dir + "/")).MaxBy(p => p.Dir.Length);
            Skipped.Add((f, unreadable.TryGetValue(f, out var r) ? r : near == null ? "not in any project" : near.Error != null ? "project error: " + near.Error : "excluded by project file"));
        }
    }

    public SyntaxTree Tree(string path) => trees[path];

    static string Literal(string s) => SymbolDisplay.FormatLiteral(s, true);

    public static string Short(Exception e) => e.GetType().Name + ": " + e.Message.Split('\n')[0].Trim();

    void Walk(string dir)
    {
        try
        {
            foreach (var f in Directory.EnumerateFiles(dir))
            {
                if (new FileInfo(f).LinkTarget != null) continue;
                if (f.EndsWith(".cs", StringComparison.OrdinalIgnoreCase)) SourceFiles.Add(f);
                else if (f.EndsWith(".csproj", StringComparison.OrdinalIgnoreCase)) projectFiles.Add(f);
            }
            foreach (var d in Directory.EnumerateDirectories(dir))
            {
                var n = Path.GetFileName(d);
                if (n.StartsWith('.') || SkipDirs.Contains(n, StringComparer.OrdinalIgnoreCase) || new DirectoryInfo(d).LinkTarget != null) continue;
                Walk(d);
            }
        }
        catch (Exception e) when (e is IOException or UnauthorizedAccessException) { }
    }

    static List<string> DefaultRefDirs()
    {
        var shared = Path.GetDirectoryName(typeof(object).Assembly.Location);
        var dotnet = Path.GetFullPath(Path.Combine(shared, "..", "..", ".."));
        var dirs = new List<string>();
        foreach (var (pack, runtime) in new[] { ("Microsoft.NETCore.App.Ref", "Microsoft.NETCore.App"), ("Microsoft.AspNetCore.App.Ref", "Microsoft.AspNetCore.App") })
        {
            var version = Newest(Path.Combine(dotnet, "packs", pack), x => x);
            var refDir = version == null ? null : Newest(Path.Combine(version, "ref"), x => x.StartsWith("net") ? x[3..] : x);
            var fallback = Newest(Path.Combine(dotnet, "shared", runtime), x => x);
            if ((refDir ?? fallback) is { } d) dirs.Add(d);
        }
        return dirs;
    }

    static string Newest(string dir, Func<string, string> version) =>
        Directory.Exists(dir) ? Directory.GetDirectories(dir).OrderByDescending(d => version(Path.GetFileName(d)), Versions).FirstOrDefault() : null;

    static int CompareVersion(string a, string b)
    {
        static (long[] Parts, string Pre) Parse(string v)
        {
            v = v.Split('+')[0];
            var dash = v.IndexOf('-');
            var main = dash < 0 ? v : v[..dash];
            return (main.Split('.').Select(x => long.TryParse(x, out var n) ? n : -1).ToArray(), dash < 0 ? null : v[(dash + 1)..].ToLowerInvariant());
        }
        var (x, xp) = Parse(a);
        var (y, yp) = Parse(b);
        for (int i = 0; i < Math.Max(x.Length, y.Length); i++)
        {
            var c = (i < x.Length ? x[i] : 0).CompareTo(i < y.Length ? y[i] : 0);
            if (c != 0) return c;
        }
        if (xp == null || yp == null) return (xp == null ? 1 : 0) - (yp == null ? 1 : 0);
        return string.CompareOrdinal(xp, yp);
    }

    void ScanPackages(List<string> roots)
    {
        foreach (var r in roots.Where(Directory.Exists))
            foreach (var idDir in Directory.GetDirectories(r))
            {
                var id = Path.GetFileName(idDir);
                if (!packages.TryGetValue(id, out var list)) packages[id] = list = new();
                foreach (var v in Directory.GetDirectories(idDir)) list.Add((Path.GetFileName(v), v));
            }
        foreach (var l in packages.Values) l.Sort((a, b) => Versions.Compare(b.Version, a.Version));
        newestDlls = packages.Where(k => k.Value.Count > 0).OrderBy(k => k.Key.ToLowerInvariant(), StringComparer.Ordinal).SelectMany(k => Dlls(k.Value[0].Dir)).ToList();
    }

    List<string> Dlls(string versionDir)
    {
        if (packageDlls.TryGetValue(versionDir, out var dlls)) return dlls;
        var tfm = BestTfm(Path.Combine(versionDir, "ref")) ?? BestTfm(Path.Combine(versionDir, "lib"));
        return packageDlls[versionDir] = tfm == null ? new() : Directory.GetFiles(tfm, "*.dll").OrderBy(x => x, StringComparer.Ordinal).ToList();
    }

    static string BestTfm(string dir)
    {
        if (!Directory.Exists(dir)) return null;
        var subs = Directory.GetDirectories(dir).GroupBy(d => Path.GetFileName(d).ToLowerInvariant()).ToDictionary(g => g.Key, g => g.First());
        return Tfms.Select(t => subs.GetValueOrDefault(t)).FirstOrDefault(d => d != null);
    }

    string PackageDir(string id, string range)
    {
        if (!packages.TryGetValue(id, out var list) || list.Count == 0) return null;
        var min = (range ?? "").Trim().TrimStart('[', '(').Split(',')[0].TrimEnd(']', ')').Trim();
        if (min.Length == 0 || min.Contains('*')) return list[0].Dir;
        return list.LastOrDefault(c => CompareVersion(c.Version, min) >= 0).Dir ?? list[0].Dir;
    }

    List<(string Id, string Range)> Dependencies(string versionDir)
    {
        if (dependencies.TryGetValue(versionDir, out var deps)) return deps;
        deps = new();
        try
        {
            var nuspec = Directory.GetFiles(versionDir, "*.nuspec").FirstOrDefault();
            var all = nuspec == null ? Enumerable.Empty<XElement>() : Xml(nuspec).Descendants().Where(e => e.Name.LocalName == "dependency").ToList();
            var groups = all.Where(e => e.Parent?.Name.LocalName == "group").GroupBy(e => (e.Parent.Attribute("targetFramework")?.Value ?? "").TrimStart('.').ToLowerInvariant()).ToDictionary(g => g.Key, g => g.ToList());
            var chosen = Tfms.Select(t => groups.GetValueOrDefault(t)).FirstOrDefault(g => g != null) ?? groups.GetValueOrDefault("") ?? all.Where(e => e.Parent?.Name.LocalName != "group").ToList();
            deps = chosen.Where(e => e.Attribute("id") != null).Select(e => (e.Attribute("id").Value, e.Attribute("version")?.Value ?? "")).ToList();
        }
        catch (Exception e) when (e is IOException or UnauthorizedAccessException or XmlException) { }
        return dependencies[versionDir] = deps;
    }

    XDocument Xml(string path)
    {
        if (xml.TryGetValue(path, out var d)) return d;
        using var r = XmlReader.Create(path, new XmlReaderSettings { DtdProcessing = DtdProcessing.Ignore, XmlResolver = null });
        return xml[path] = XDocument.Load(r);
    }

    string Above(string dir, string name)
    {
        for (var d = dir; d != null && (d == Root || d.StartsWith(Root + "/")); d = Path.GetDirectoryName(d))
            if (File.Exists(Path.Combine(d, name))) return Path.Combine(d, name);
        return null;
    }

    List<XDocument> Chain(string dir, string name)
    {
        var list = new List<XDocument>();
        for (var f = Above(dir, name); f != null;)
        {
            var d = Xml(f);
            list.Insert(0, d);
            var chained = d.Descendants().Any(e => e.Name.LocalName == "Import" && (e.Attribute("Project")?.Value ?? "").Contains(name, StringComparison.OrdinalIgnoreCase));
            var parent = Path.GetDirectoryName(Path.GetDirectoryName(f));
            f = chained && parent != null ? Above(parent, name) : null;
        }
        return list;
    }

    static string ResolveCase(string path)
    {
        if (File.Exists(path)) return path;
        var cur = "/";
        foreach (var part in path.Split('/', StringSplitOptions.RemoveEmptyEntries))
        {
            var next = Path.Combine(cur, part);
            if (!File.Exists(next) && !Directory.Exists(next))
            {
                if (!Directory.Exists(cur)) return path;
                next = Directory.EnumerateFileSystemEntries(cur).FirstOrDefault(e => string.Equals(Path.GetFileName(e), part, StringComparison.OrdinalIgnoreCase));
                if (next == null) return path;
            }
            cur = next;
        }
        return cur;
    }

    static Regex Glob(string dir, string pattern)
    {
        var full = Path.GetFullPath(Path.Combine(dir, pattern.Trim().Replace('\\', '/')));
        var rx = Regex.Escape(full).Replace(@"\*\*/", "(?:.*/)?").Replace(@"\*\*", ".*").Replace(@"\*", "[^/]*").Replace(@"\?", "[^/]");
        return new Regex("^" + rx + "$", RegexOptions.IgnoreCase | RegexOptions.CultureInvariant);
    }

    void Evaluate(Project p, Dictionary<string, Project> byFile)
    {
        var proj = Xml(p.File);
        var docs = Chain(p.Dir, "Directory.Build.props");
        if (Above(p.Dir, "Directory.Packages.props") is { } central) docs.Add(Xml(central));
        docs.Add(proj);
        docs.AddRange(Chain(p.Dir, "Directory.Build.targets"));

        var props = new Dictionary<string, string>(StringComparer.OrdinalIgnoreCase) { ["MSBuildProjectName"] = p.Name, ["AssemblyName"] = p.Name, ["RootNamespace"] = p.Name };
        string Expand(string v) => Regex.Replace(v ?? "", @"\$\((\w+)\)", m => props.GetValueOrDefault(m.Groups[1].Value, ""));
        var items = new List<XElement>();
        foreach (var d in docs)
            foreach (var e in d.Root.Descendants())
            {
                if (e.Parent?.Name.LocalName == "PropertyGroup") props[e.Name.LocalName] = Expand(e.Value.Trim());
                else if (e.Parent?.Name.LocalName == "ItemGroup") items.Add(e);
            }

        var sdk = string.Join(";", new[] { proj.Root.Attribute("Sdk")?.Value }.Concat(proj.Root.Descendants().Where(e => e.Name.LocalName is "Sdk" or "Import").Select(e => e.Attribute("Name")?.Value ?? e.Attribute("Sdk")?.Value)).Where(s => s != null));
        var usings = new List<(string Name, string Alias, bool Static)>();
        if (props.GetValueOrDefault("ImplicitUsings", "") is var iu && (iu.Equals("enable", StringComparison.OrdinalIgnoreCase) || iu.Equals("true", StringComparison.OrdinalIgnoreCase)))
        {
            usings.AddRange(BaseUsings.Select(u => (u, (string)null, false)));
            if (sdk.Contains("Sdk.Web", StringComparison.OrdinalIgnoreCase)) usings.AddRange(WebUsings.Concat(HostingUsings).Select(u => (u, (string)null, false)));
            else if (sdk.Contains("Sdk.Worker", StringComparison.OrdinalIgnoreCase) || sdk.Contains("BlazorWebAssembly", StringComparison.OrdinalIgnoreCase)) usings.AddRange(HostingUsings.Select(u => (u, (string)null, false)));
        }

        p.Name = props["AssemblyName"];
        var versions = new Dictionary<string, string>(StringComparer.OrdinalIgnoreCase);
        var attributes = new List<string>();
        var includes = new List<Regex>();
        var removes = new List<Regex>();
        foreach (var e in items)
        {
            string Attr(string n) => e.Attribute(n) is { } a ? Expand(a.Value) : e.Elements().FirstOrDefault(c => c.Name.LocalName == n) is { } c ? Expand(c.Value.Trim()) : null;
            var include = Attr("Include");
            var names = (include ?? "").Split(';', StringSplitOptions.RemoveEmptyEntries | StringSplitOptions.TrimEntries);
            switch (e.Name.LocalName)
            {
                case "Using":
                    if (Attr("Remove") is { } rm) usings.RemoveAll(u => rm.Split(';').Contains(u.Name));
                    foreach (var n in names) usings.Add((n, Attr("Alias"), string.Equals(Attr("Static"), "true", StringComparison.OrdinalIgnoreCase)));
                    break;
                case "InternalsVisibleTo":
                    attributes.AddRange(names.Select(n => $"System.Runtime.CompilerServices.InternalsVisibleTo({Literal(n)})"));
                    break;
                case "AssemblyAttribute":
                    var parameters = e.Elements().Where(c => Regex.IsMatch(c.Name.LocalName, @"^_Parameter\d+$")).OrderBy(c => c.Name.LocalName.Length).ThenBy(c => c.Name.LocalName, StringComparer.Ordinal)
                        .Select(c => string.Equals(Attr(c.Name.LocalName + "_IsLiteral"), "true", StringComparison.OrdinalIgnoreCase) ? Expand(c.Value) : Literal(Expand(c.Value)));
                    foreach (var n in names) attributes.Add($"{n}({string.Join(", ", parameters)})");
                    break;
                case "PackageVersion":
                    foreach (var n in names.Concat((Attr("Update") ?? "").Split(';', StringSplitOptions.RemoveEmptyEntries))) versions[n.Trim()] = Attr("Version");
                    break;
                case "PackageReference" or "GlobalPackageReference":
                    foreach (var n in names) p.Packages[n] = Attr("VersionOverride") ?? Attr("Version") ?? "";
                    if (Attr("Update") is { } up && Attr("Version") is { } uv)
                        foreach (var n in up.Split(';', StringSplitOptions.RemoveEmptyEntries | StringSplitOptions.TrimEntries))
                            if (p.Packages.ContainsKey(n)) p.Packages[n] = uv;
                    break;
                case "ProjectReference":
                    foreach (var n in names)
                        if (byFile.TryGetValue(ResolveCase(Path.GetFullPath(Path.Combine(p.Dir, n.Replace('\\', '/')))), out var q) && q != p && !p.References.Contains(q))
                            p.References.Add(q);
                    break;
                case "Compile":
                    foreach (var n in (e.Attribute("Include")?.Value ?? "").Split(';', StringSplitOptions.RemoveEmptyEntries).Where(n => !n.Contains("$("))) includes.Add(Glob(p.Dir, n));
                    foreach (var n in (e.Attribute("Remove")?.Value ?? "").Split(';', StringSplitOptions.RemoveEmptyEntries).Where(n => !n.Contains("$("))) removes.Add(Glob(p.Dir, n));
                    break;
            }
        }
        foreach (var k in p.Packages.Keys.ToList())
            if (p.Packages[k] == "") p.Packages[k] = versions.GetValueOrDefault(k, "");

        p.GlobalUsings = string.Concat(usings.Where(u => u.Name.Length > 0 && !u.Name.Contains('$')).Distinct().Select(u =>
            u.Alias != null ? $"global using {u.Alias} = {u.Name};\n" : u.Static ? $"global using static {u.Name};\n" : $"global using {u.Name};\n"))
            + string.Concat(attributes.Distinct().Select(a => $"[assembly: {a}]\n"));

        var defaults = !string.Equals(props.GetValueOrDefault("EnableDefaultCompileItems"), "false", StringComparison.OrdinalIgnoreCase)
            && !string.Equals(props.GetValueOrDefault("EnableDefaultItems"), "false", StringComparison.OrdinalIgnoreCase);
        var nested = projectFiles.Select(Path.GetDirectoryName).Where(d => d.StartsWith(p.Dir + "/")).Distinct().ToList();
        foreach (var f in SourceFiles)
        {
            var inDir = f.StartsWith(p.Dir + "/") && !nested.Any(n => f.StartsWith(n + "/"));
            if (((inDir && defaults) || includes.Any(r => r.IsMatch(f))) && !removes.Any(r => r.IsMatch(f))) p.Sources.Add(f);
        }
    }

    List<Project> Closure(Project p)
    {
        var seen = new HashSet<Project> { p };
        var queue = new Queue<Project>(p.References);
        while (queue.Count > 0)
        {
            var q = queue.Dequeue();
            if (!seen.Add(q)) continue;
            foreach (var r in q.References) queue.Enqueue(r);
        }
        seen.Remove(p);
        return seen.OrderBy(q => q.File, StringComparer.Ordinal).ToList();
    }

    CSharpCompilation Compile(Project p, HashSet<Project> visiting)
    {
        if (p.Compilation != null || p.Error != null) return p.Compilation;
        if (!visiting.Add(p)) return null;
        var closure = Closure(p);
        var refs = new List<MetadataReference>();
        var seen = new HashSet<string>(StringComparer.OrdinalIgnoreCase);
        void Add(string dll)
        {
            if (!seen.Add(Path.GetFileName(dll))) return;
            try { refs.Add(metadata.GetOrAdd(dll, x => MetadataReference.CreateFromFile(x))); }
            catch (Exception e) when (e is IOException or UnauthorizedAccessException or BadImageFormatException) { }
        }
        frameworkDlls.ForEach(Add);
        var wanted = new Dictionary<string, string>(p.Packages, StringComparer.OrdinalIgnoreCase);
        foreach (var q in closure)
            foreach (var kv in q.Packages) wanted.TryAdd(kv.Key, kv.Value);
        var queue = new Queue<(string Id, string Range)>(wanted.OrderBy(k => k.Key.ToLowerInvariant(), StringComparer.Ordinal).Select(k => (k.Key, k.Value)));
        var resolved = new HashSet<string>(StringComparer.OrdinalIgnoreCase);
        while (queue.Count > 0)
        {
            var (id, range) = queue.Dequeue();
            if (!resolved.Add(id) || PackageDir(id, range) is not { } dir) continue;
            Dlls(dir).ForEach(Add);
            foreach (var d in Dependencies(dir)) queue.Enqueue(d);
        }
        newestDlls.ForEach(Add);
        foreach (var q in closure)
            if (Compile(q, visiting) is { } c) refs.Add(c.ToMetadataReference());
        var sources = p.Sources.Select(Tree).ToList();
        var exe = sources.Any(t => ((CompilationUnitSyntax)t.GetRoot()).Members.Any(m => m is GlobalStatementSyntax));
        var all = sources.Prepend(CSharpSyntaxTree.ParseText(p.GlobalUsings, ParseOptions));
        p.Compilation = CSharpCompilation.Create(p.Name, all, refs,
            new CSharpCompilationOptions(exe ? OutputKind.ConsoleApplication : OutputKind.DynamicallyLinkedLibrary, nullableContextOptions: NullableContextOptions.Enable, allowUnsafe: true));
        return p.Compilation;
    }
}

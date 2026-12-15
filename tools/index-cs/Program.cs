using System.Diagnostics;
using System.Text.Encodings.Web;
using System.Text.Json;

var clock = Stopwatch.StartNew();
string root = null, output = null;
var packageDirs = new List<string>();
var refDirs = new List<string>();
for (int i = 0; i < args.Length; i++)
{
    if (args[i] == "--packages" && i + 1 < args.Length) packageDirs.Add(Path.GetFullPath(args[++i]));
    else if (args[i] == "--refs" && i + 1 < args.Length) refDirs.Add(Path.GetFullPath(args[++i]));
    else if (root == null) root = args[i];
    else if (output == null) output = args[i];
    else root = null;
}
if (root == null || output == null || !Directory.Exists(root))
{
    Console.Error.WriteLine("usage: index-cs <root> <out.json> [--packages <dir>]... [--refs <dir>]...");
    return 2;
}
root = Path.GetFullPath(root).TrimEnd('/');

var ws = new Workspace(root);
ws.Load(packageDirs, refDirs);
var ix = new Indexer();
ix.Run(ws);

string Rel(string p) => Path.GetRelativePath(root, p).Replace('\\', '/');
var indexed = ix.Files.Where(f => f.Error == null).Select(f => f.Rel).ToList();
var skipped = ws.Skipped.Select(s => (Path: Rel(s.Path), s.Reason)).Concat(ix.Files.Where(f => f.Error != null).Select(f => (Path: f.Rel, Reason: f.Error)))
    .OrderBy(s => s.Path, StringComparer.Ordinal).ThenBy(s => s.Reason, StringComparer.Ordinal).ToList();

using (var stream = File.Create(output))
using (var w = new Utf8JsonWriter(stream, new JsonWriterOptions { Encoder = JavaScriptEncoder.UnsafeRelaxedJsonEscaping }))
{
    w.WriteStartObject();
    w.WriteNumber("version", 1);
    w.WriteString("language", "csharp");
    w.WriteStartArray("files");
    foreach (var f in indexed) w.WriteStringValue(f);
    w.WriteEndArray();
    w.WriteStartArray("skipped");
    foreach (var (path, reason) in skipped)
    {
        w.WriteStartObject();
        w.WriteString("path", path);
        w.WriteString("reason", reason);
        w.WriteEndObject();
    }
    w.WriteEndArray();
    w.WriteStartArray("symbols");
    foreach (var s in ix.Symbols)
    {
        w.WriteStartObject();
        w.WriteString("path", s.File.Rel);
        w.WriteString("name", s.Name);
        w.WriteString("kind", s.Kind);
        w.WriteNumber("start", s.Start);
        w.WriteNumber("end", s.End);
        if (s.Parent != null) w.WriteNumber("parent", s.Parent.Id);
        w.WriteBoolean("abstract", s.Abstract);
        w.WriteString("contract", s.Contract);
        w.WriteNumber("refs", s.Refs);
        w.WriteNumber("unresolved", s.Unresolved);
        w.WriteEndObject();
    }
    w.WriteEndArray();
    w.WriteStartArray("edges");
    foreach (var e in ix.Edges)
    {
        w.WriteStartObject();
        w.WriteNumber("from", e.From.Id);
        w.WriteNumber("to", e.To.Id);
        w.WriteString("kind", e.Kind.ToString());
        w.WriteNumber("line", e.Line);
        w.WriteEndObject();
    }
    w.WriteEndArray();
    w.WriteEndObject();
}

var refs = ix.Symbols.Sum(s => (long)s.Refs);
var unresolved = ix.Symbols.Sum(s => (long)s.Unresolved);
Console.Error.WriteLine($"index-cs: {ws.Projects.Count} projects, {indexed.Count} files, {ix.Symbols.Count} symbols, {ix.Edges.Count} edges, {refs} refs, {unresolved} unresolved ({(refs == 0 ? 0 : 100.0 * unresolved / refs):F1}%), {skipped.Count} skipped, {clock.Elapsed.TotalSeconds:F1}s, {Process.GetCurrentProcess().PeakWorkingSet64 / 1048576} MB");
return indexed.Count == 0 && ws.SourceFiles.Count > 0 ? 1 : 0;

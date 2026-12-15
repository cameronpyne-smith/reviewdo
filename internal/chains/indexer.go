package chains

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	SandboxDocker = "docker"
	SandboxNone   = "none"

	indexTimeout = 15 * time.Minute
)

type language struct {
	name  string
	tool  string
	image string
	exts  []string
}

var languages = []language{
	{name: "csharp", tool: "index-cs", image: "mcr.microsoft.com/dotnet/sdk:10.0", exts: []string{".cs"}},
	{name: "typescript", tool: "index-ts", image: "node:24-slim", exts: []string{".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs", ".svelte"}},
}

func languageOf(p string) *language {
	ext := strings.ToLower(path.Ext(p))
	for i, l := range languages {
		for _, e := range l.exts {
			if e == ext {
				return &languages[i]
			}
		}
	}
	return nil
}

type Indexer struct {
	Tools    string
	Cache    string
	Sandbox  string
	Packages []string
	Images   map[string]string
	Log      func(msg string, args ...any)
}

func (x Indexer) Indexes(ctx context.Context, dir, head string, paths []string) []*Index {
	need := map[string]*language{}
	for _, p := range paths {
		if l := languageOf(p); l != nil {
			need[l.name] = l
		}
	}
	names := make([]string, 0, len(need))
	for n := range need {
		names = append(names, n)
	}
	sort.Strings(names)
	var out []*Index
	src := ""
	defer func() {
		if src != "" {
			os.RemoveAll(src)
		}
	}()
	for _, n := range names {
		cached := filepath.Join(x.Cache, head+"-"+n+".json")
		if ix, err := Load(cached); err == nil {
			out = append(out, ix)
			continue
		}
		if src == "" {
			tmp, err := os.MkdirTemp("", "reviewdo-index-")
			if err == nil {
				err = extract(ctx, dir, head, tmp)
			}
			if err != nil {
				x.Log("no index: cannot read the tree", "err", err)
				os.RemoveAll(tmp)
				return out
			}
			src = tmp
		}
		start := time.Now()
		if err := x.run(ctx, need[n], src, cached); err != nil {
			x.Log("no index, files fall back to the plain cut", "language", n, "err", err)
			continue
		}
		ix, err := Load(cached)
		if err != nil {
			x.Log("index unreadable, files fall back to the plain cut", "language", n, "err", err)
			os.Remove(cached)
			continue
		}
		x.Log("indexed", "language", n, "files", len(ix.Files), "symbols", len(ix.Symbols), "edges", len(ix.Edges), "took", time.Since(start).Round(time.Millisecond))
		out = append(out, ix)
	}
	return out
}

func (x Indexer) run(ctx context.Context, l *language, src, out string) error {
	tool := filepath.Join(x.Tools, l.tool)
	if _, err := os.Stat(tool); err != nil {
		return fmt.Errorf("indexer not found at %s", tool)
	}
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return err
	}
	outDir, err := os.MkdirTemp(filepath.Dir(out), "tmp-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(outDir)
	docker := x.Sandbox != SandboxNone
	at := func(host, inside string) string {
		if docker {
			return inside
		}
		return host
	}
	var packages []string
	for _, p := range x.Packages {
		if _, err := os.Stat(p); err == nil {
			packages = append(packages, p)
		}
	}
	var cmd []string
	switch l.name {
	case "csharp":
		cmd = []string{"dotnet", at(tool, "/tool") + "/bin/index-cs.dll", at(src, "/src"), at(outDir, "/out") + "/index.json"}
		for i, p := range packages {
			cmd = append(cmd, "--packages", at(p, "/packages/"+strconv.Itoa(i)))
		}
	default:
		cmd = []string{"node", "--max-old-space-size=4096", at(tool, "/tool") + "/index.mjs", at(src, "/src"), at(outDir, "/out") + "/index.json"}
	}
	if docker {
		image := l.image
		if v := x.Images[l.name]; v != "" {
			image = v
		}
		args := []string{"run", "--rm", "--network", "none", "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
			"-e", "HOME=/tmp", "-e", "DOTNET_CLI_HOME=/tmp", "-e", "DOTNET_NOLOGO=1", "-e", "DOTNET_CLI_TELEMETRY_OPTOUT=1",
			"-v", src + ":/src", "-v", outDir + ":/out", "-v", tool + ":/tool:ro"}
		if !remapped(ctx) {
			args = append(args, "--user", fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()))
		}
		for i, p := range packages {
			if l.name == "csharp" {
				args = append(args, "-v", p+":/packages/"+strconv.Itoa(i)+":ro")
			}
		}
		if err := open(src); err != nil {
			return err
		}
		if err := os.Chmod(outDir, 0o777); err != nil {
			return err
		}
		cmd = append([]string{"sh", "-c", `umask 000 && exec "$@"`, "sh"}, cmd...)
		cmd = append(append(args, image), cmd...)
		cmd = append([]string{"docker"}, cmd...)
	}
	ctx, cancel := context.WithTimeout(ctx, indexTimeout)
	defer cancel()
	c := exec.CommandContext(ctx, cmd[0], cmd[1:]...)
	c.Dir = outDir
	var stderr strings.Builder
	c.Stderr = &stderr
	if err := c.Run(); err != nil {
		tail := strings.TrimSpace(stderr.String())
		if len(tail) > 600 {
			tail = tail[len(tail)-600:]
		}
		return fmt.Errorf("%s: %w: %s", cmd[0], err, tail)
	}
	return os.Rename(filepath.Join(outDir, "index.json"), out)
}

func remapped(ctx context.Context) bool {
	out, err := exec.CommandContext(ctx, "docker", "info", "-f", "{{.SecurityOptions}}").Output()
	return err == nil && (strings.Contains(string(out), "name=userns") || strings.Contains(string(out), "name=rootless"))
}

func open(dir string) error {
	return filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return os.Chmod(p, 0o777)
		}
		return os.Chmod(p, 0o666)
	})
}

func extract(ctx context.Context, dir, ref, dst string) error {
	c := exec.CommandContext(ctx, "git", "-C", dir, "archive", "--format=tar", ref)
	stdout, err := c.StdoutPipe()
	if err != nil {
		return err
	}
	var stderr strings.Builder
	c.Stderr = &stderr
	if err := c.Start(); err != nil {
		return err
	}
	untarErr := untar(stdout, dst)
	if untarErr != nil {
		io.Copy(io.Discard, stdout)
	}
	if err := c.Wait(); err != nil {
		return fmt.Errorf("git archive: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return untarErr
}

func untar(r io.Reader, dst string) error {
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if !filepath.IsLocal(h.Name) {
			continue
		}
		target := filepath.Join(dst, h.Name)
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o644)
			if err != nil {
				return err
			}
			_, err = io.Copy(f, tr)
			if cerr := f.Close(); err == nil {
				err = cerr
			}
			if err != nil {
				return err
			}
		}
	}
}

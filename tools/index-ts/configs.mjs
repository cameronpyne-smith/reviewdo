import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import ts from "typescript";
import { compareStrings, excludedDirectories, toPosix } from "./tree.mjs";

export const svelteExtension = {
  extension: ".svelte",
  isMixedContent: true,
  scriptKind: ts.ScriptKind.Deferred,
};

const vendoredSvelteConfig = fileURLToPath(new URL("./vendor/tsconfig-svelte.json", import.meta.url));

const genericCompilerOptions = {
  allowJs: true,
  skipLibCheck: true,
  module: "esnext",
  moduleResolution: "bundler",
  target: "esnext",
  jsx: "preserve",
};

export function readJsonConfig(filePath) {
  let text;
  try {
    text = fs.readFileSync(filePath, "utf8");
  } catch {
    return undefined;
  }
  const result = ts.parseConfigFileTextToJson(filePath, text);
  if (result.error || typeof result.config !== "object" || result.config === null) {
    return undefined;
  }
  return result.config;
}

function extendsOf(config) {
  if (typeof config.extends === "string") {
    return [config.extends];
  }
  if (Array.isArray(config.extends)) {
    return config.extends.filter((value) => typeof value === "string");
  }
  return [];
}

function isPathLike(specifier) {
  return specifier.startsWith("./") || specifier.startsWith("../") || path.isAbsolute(specifier);
}

function findInNodeModules(startDirectory, specifier) {
  const candidates = specifier.endsWith(".json")
    ? [specifier]
    : [path.join(specifier, "tsconfig.json"), `${specifier}.json`];
  let directory = startDirectory;
  while (true) {
    for (const candidate of candidates) {
      const full = path.join(directory, "node_modules", candidate);
      if (fs.existsSync(full)) {
        return full;
      }
    }
    const parent = path.dirname(directory);
    if (parent === directory) {
      return undefined;
    }
    directory = parent;
  }
}

function resolveExtends(configPath, specifier) {
  const directory = path.dirname(configPath);
  if (isPathLike(specifier)) {
    const direct = path.resolve(directory, specifier);
    if (fs.existsSync(direct) && fs.statSync(direct).isFile()) {
      return { filePath: direct, exists: true };
    }
    const withJson = direct.endsWith(".json") ? direct : `${direct}.json`;
    return { filePath: withJson, exists: fs.existsSync(withJson) };
  }
  const found = findInNodeModules(directory, specifier);
  if (found) {
    return { filePath: found, exists: true };
  }
  const relative = specifier.endsWith(".json") ? specifier : path.join(specifier, "tsconfig.json");
  return { filePath: path.join(directory, "node_modules", relative), exists: false };
}

function svelteKitStub() {
  const sourceGlobs = ["src", "tests"].flatMap((folder) =>
    ["js", "ts", "svelte"].map((extension) => `../${folder}/**/*.${extension}`),
  );
  return {
    compilerOptions: {
      paths: {
        $lib: ["../src/lib"],
        "$lib/*": ["../src/lib/*"],
      },
      rootDirs: ["..", "./types"],
      allowJs: true,
      checkJs: true,
      noEmit: true,
      isolatedModules: true,
      skipLibCheck: true,
      module: "esnext",
      moduleResolution: "bundler",
      target: "esnext",
      lib: ["esnext", "DOM", "DOM.Iterable"],
    },
    include: sourceGlobs,
    exclude: ["../node_modules/**"],
  };
}

function stubFor(specifier) {
  if (/(^|\/)\.svelte-kit\/tsconfig\.json$/.test(specifier)) {
    return JSON.stringify(svelteKitStub(), null, 2);
  }
  if (/^@tsconfig\/svelte(\/tsconfig\.json)?$/.test(specifier)) {
    return fs.readFileSync(vendoredSvelteConfig, "utf8");
  }
  return JSON.stringify({ compilerOptions: genericCompilerOptions }, null, 2);
}

function writeStub(filePath, content) {
  fs.mkdirSync(path.dirname(filePath), { recursive: true });
  fs.writeFileSync(filePath, content);
}

function referencePaths(configPath, config) {
  if (!Array.isArray(config.references)) {
    return [];
  }
  const directory = path.dirname(configPath);
  const result = [];
  for (const reference of config.references) {
    if (!reference || typeof reference.path !== "string") {
      continue;
    }
    let target = path.resolve(directory, reference.path);
    if (fs.existsSync(target) && fs.statSync(target).isDirectory()) {
      target = path.join(target, "tsconfig.json");
    }
    result.push(target);
  }
  return result;
}

function ensureConfigChain(configPath, visited) {
  if (visited.has(configPath)) {
    return;
  }
  visited.add(configPath);
  const config = readJsonConfig(configPath);
  if (!config) {
    return;
  }
  for (const specifier of extendsOf(config)) {
    const resolved = resolveExtends(configPath, specifier);
    if (!resolved.exists) {
      writeStub(resolved.filePath, stubFor(specifier));
    }
    ensureConfigChain(resolved.filePath, visited);
  }
  for (const reference of referencePaths(configPath, config)) {
    if (fs.existsSync(reference)) {
      ensureConfigChain(reference, visited);
    }
  }
}

function aliasMatchers(options) {
  const matchers = [];
  for (const key of Object.keys(options.paths ?? {}).sort(compareStrings)) {
    const star = key.indexOf("*");
    if (star < 0) {
      matchers.push((specifier) => specifier === key);
    } else {
      const prefix = key.slice(0, star);
      const suffix = key.slice(star + 1);
      matchers.push(
        (specifier) =>
          specifier.length >= prefix.length + suffix.length && specifier.startsWith(prefix) && specifier.endsWith(suffix),
      );
    }
  }
  return matchers;
}

function loadProject(root, configPath, seen = new Set()) {
  const relativeConfig = toPosix(path.relative(root, configPath));
  if (seen.has(configPath)) {
    return { relativeConfig, files: [], references: [], errors: [], aliases: [] };
  }
  seen.add(configPath);
  const config = readJsonConfig(configPath);
  if (!config) {
    return { relativeConfig, files: [], references: [], errors: ["cannot read config"], aliases: [] };
  }
  if (path.basename(configPath) === "jsconfig.json" && config.compilerOptions !== undefined) {
    config.compilerOptions = {
      ...config.compilerOptions,
      allowJs: true,
      maxNodeModuleJsDepth: 2,
      allowSyntheticDefaultImports: true,
      skipLibCheck: true,
      noEmit: true,
    };
  }
  const parsed = ts.parseJsonConfigFileContent(config, ts.sys, path.dirname(configPath), undefined, undefined, undefined, [
    svelteExtension,
  ]);
  const errors = parsed.errors
    .filter((error) => error.code !== 18003)
    .map((error) => ts.flattenDiagnosticMessageText(error.messageText, " "));
  const files = parsed.fileNames.map((fileName) => toPosix(path.relative(root, fileName)));
  const references = (parsed.projectReferences ?? []).map((reference) => {
    let target = reference.path;
    if (fs.existsSync(target) && fs.statSync(target).isDirectory()) {
      target = path.join(target, "tsconfig.json");
    }
    return loadProject(root, target, seen);
  });
  return { relativeConfig, configPath, files, references, errors, aliases: aliasMatchers(parsed.options) };
}

function flattenProject(project, into = []) {
  into.push(project);
  for (const reference of project.references) {
    flattenProject(reference, into);
  }
  return into;
}

function chooseConfigs(root, configFiles) {
  const byDirectory = new Map();
  for (const relative of configFiles) {
    const directory = path.posix.dirname(relative);
    const existing = byDirectory.get(directory);
    if (!existing || path.posix.basename(relative) === "tsconfig.json") {
      byDirectory.set(directory, relative);
    }
  }
  return [...byDirectory.values()].sort(compareStrings).map((relative) => path.join(root, relative));
}

function stubProjectConfig(root, directory) {
  const absolute = path.join(root, directory);
  const compilerOptions = { ...genericCompilerOptions, checkJs: false, noEmit: true };
  const isSvelteKit =
    ["svelte.config.js", "svelte.config.mjs", "svelte.config.ts"].some((name) => fs.existsSync(path.join(absolute, name))) &&
    fs.existsSync(path.join(absolute, "src", "lib"));
  if (isSvelteKit) {
    compilerOptions.paths = { $lib: ["./src/lib"], "$lib/*": ["./src/lib/*"] };
  }
  return JSON.stringify(
    {
      compilerOptions,
      include: ["**/*"],
      exclude: [...excludedDirectories].sort(compareStrings),
    },
    null,
    2,
  );
}

const typedExtensions = /\.(ts|tsx|mts|cts|svelte)$/i;

function nearestAnchor(file, anchors) {
  let directory = path.posix.dirname(file);
  while (true) {
    const key = directory === "." ? "" : directory;
    if (anchors.has(key)) {
      return key;
    }
    if (key === "") {
      return undefined;
    }
    directory = path.posix.dirname(directory);
  }
}

function supplementaryConfig(configName, files) {
  return JSON.stringify(
    {
      extends: `./${configName}`,
      compilerOptions: { allowJs: true, noEmit: true },
      files: files.map((file) => `./${file}`),
      include: [],
    },
    null,
    2,
  );
}

export function prepareProjects(root, walk) {
  const visited = new Set();
  const configPaths = chooseConfigs(root, walk.configFiles);
  for (const configPath of configPaths) {
    ensureConfigChain(configPath, visited);
  }

  let projects = configPaths.map((configPath) => loadProject(root, configPath));
  const covered = new Set(projects.flatMap((project) => flattenProject(project).flatMap((item) => item.files)));

  const configByDirectory = new Map();
  for (const configPath of configPaths) {
    const directory = toPosix(path.relative(root, path.dirname(configPath)));
    configByDirectory.set(directory, path.basename(configPath));
  }
  const anchors = new Set([...walk.packageDirectories, ...configByDirectory.keys()]);
  const groups = new Map();
  for (const file of walk.sourceFiles) {
    if (covered.has(file)) {
      continue;
    }
    const anchor = nearestAnchor(file, anchors);
    if (anchor === undefined) {
      continue;
    }
    if (!groups.has(anchor)) {
      groups.set(anchor, []);
    }
    groups.get(anchor).push(file);
  }
  for (const directory of [...groups.keys()].sort(compareStrings)) {
    const files = groups.get(directory);
    if (!files.some((file) => typedExtensions.test(file))) {
      continue;
    }
    const existingConfig = configByDirectory.get(directory);
    const configPath = path.join(root, directory, existingConfig ? "tsconfig.index-ts-extra.json" : "tsconfig.json");
    const relativeFiles = files.map((file) => (directory === "" ? file : file.slice(directory.length + 1)));
    const content = existingConfig ? supplementaryConfig(existingConfig, relativeFiles) : stubProjectConfig(root, directory);
    writeStub(configPath, content);
    projects.push(loadProject(root, configPath));
  }
  projects.sort((left, right) => compareStrings(left.relativeConfig, right.relativeConfig));

  const referenced = new Set();
  for (const project of projects) {
    for (const item of flattenProject(project).slice(1)) {
      referenced.add(item.relativeConfig);
    }
  }
  projects = projects.filter((project) => !referenced.has(project.relativeConfig));

  const owners = new Map();
  const configErrors = new Map();
  projects.forEach((project, unit) => {
    for (const item of flattenProject(project)) {
      const directory = path.posix.dirname(item.relativeConfig);
      const depth = directory === "." ? 0 : directory.split("/").length;
      for (const file of item.files) {
        if (item.errors.length > 0) {
          if (!configErrors.has(file)) {
            configErrors.set(file, `config error in ${item.relativeConfig}: ${item.errors[0]}`);
          }
          continue;
        }
        const current = owners.get(file);
        if (!current || depth > current.depth) {
          owners.set(file, { unit, depth, aliases: item.aliases });
        }
      }
    }
  });

  const owningUnits = new Set([...owners.values()].map((owner) => owner.unit));
  const units = projects.map((project, unit) => ({
    configPath: project.configPath,
    relativeConfig: project.relativeConfig,
    ownsFiles: owningUnits.has(unit),
  }));

  return { units, owners, configErrors };
}

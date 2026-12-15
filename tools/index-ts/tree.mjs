import fs from "node:fs";
import path from "node:path";

export const sourceExtensions = new Set([".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs", ".svelte"]);

export const excludedDirectories = new Set([
  "node_modules",
  ".git",
  "dist",
  "build",
  ".svelte-kit",
  ".output",
  ".next",
  ".nuxt",
  ".vercel",
  ".netlify",
  ".turbo",
  "coverage",
  "bin",
  "obj",
]);

const configNames = new Set(["tsconfig.json", "jsconfig.json"]);
const maxSourceBytes = 500 * 1024;

export function toPosix(relativePath) {
  return relativePath.split(path.sep).join("/");
}

export function isSourceFile(fileName) {
  return sourceExtensions.has(path.extname(fileName).toLowerCase());
}

export function walkTree(root) {
  const sourceFiles = [];
  const tooLarge = [];
  const configFiles = [];
  const packageDirectories = [];

  const visit = (directory) => {
    let entries;
    try {
      entries = fs.readdirSync(directory, { withFileTypes: true });
    } catch {
      return;
    }
    entries.sort((left, right) => compareStrings(left.name, right.name));
    for (const entry of entries) {
      const fullPath = path.join(directory, entry.name);
      if (entry.isSymbolicLink()) {
        continue;
      }
      if (entry.isDirectory()) {
        if (!excludedDirectories.has(entry.name)) {
          visit(fullPath);
        }
        continue;
      }
      if (!entry.isFile()) {
        continue;
      }
      const relativePath = toPosix(path.relative(root, fullPath));
      if (configNames.has(entry.name)) {
        configFiles.push(relativePath);
      }
      if (entry.name === "package.json") {
        packageDirectories.push(toPosix(path.relative(root, directory)));
      }
      if (!isSourceFile(entry.name)) {
        continue;
      }
      const size = fs.statSync(fullPath).size;
      if (size > maxSourceBytes || /\.min\.[cm]?js$/i.test(entry.name)) {
        tooLarge.push(relativePath);
      } else {
        sourceFiles.push(relativePath);
      }
    }
  };

  visit(root);
  return { sourceFiles, tooLarge, configFiles, packageDirectories };
}

export function compareStrings(left, right) {
  if (left < right) {
    return -1;
  }
  if (left > right) {
    return 1;
  }
  return 0;
}

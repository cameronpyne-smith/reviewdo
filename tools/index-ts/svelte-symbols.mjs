import path from "node:path";
import ts from "typescript";
import { parse } from "svelte/compiler";
import { analyzeScript } from "./ts-symbols.mjs";
import { capLines, lineIndexOf, lineStarts } from "./text.mjs";

const skippedKeys = new Set(["metadata", "loc", "name_loc", "parent", "leadingComments", "trailingComments"]);
const nonBlockTypes = new Set(["Text", "Comment", "ExpressionTag"]);
const wrapperLineLimit = 60;
const maximumDescent = 3;
const directivePrefixes = new Set(["UseDirective", "TransitionDirective", "AnimateDirective"]);
const typeExpressionWrappers = new Set(["TSAsExpression", "TSNonNullExpression", "TSSatisfiesExpression", "TSTypeAssertion"]);
const patternTypes = new Set(["ArrayPattern", "ObjectPattern", "RestElement", "AssignmentPattern", "Property"]);

function isTypeScript(script) {
  return script.attributes.some(
    (attribute) =>
      attribute.type === "Attribute" &&
      attribute.name === "lang" &&
      Array.isArray(attribute.value) &&
      attribute.value.some((part) => part.type === "Text" && /^(ts|typescript)$/i.test(part.data)),
  );
}

function blockLabel(node) {
  switch (node.type) {
    case "IfBlock":
      return "if";
    case "EachBlock":
      return "each";
    case "AwaitBlock":
      return "await";
    case "KeyBlock":
      return "key";
    case "SnippetBlock":
      return `snippet:${node.expression?.name ?? ""}`;
    case "RenderTag":
      return "render";
    case "HtmlTag":
      return "html";
    case "ConstTag":
      return "const";
    case "DebugTag":
      return "debug";
    default:
      return node.name ?? node.type;
  }
}

function childNodes(node) {
  const fragments = [
    node.fragment,
    node.consequent,
    node.alternate,
    node.body,
    node.fallback,
    node.pending,
    node.then,
    node.catch,
  ];
  return fragments.flatMap((fragment) => (fragment && Array.isArray(fragment.nodes) ? fragment.nodes : []));
}

function attributeExpression(attribute) {
  const value = Array.isArray(attribute.value) ? (attribute.value.length === 1 ? attribute.value[0] : undefined) : attribute.value;
  if (value && typeof value === "object" && value.type === "ExpressionTag") {
    return value.expression;
  }
  return undefined;
}

function calleeIdentifier(expression) {
  if (!expression) {
    return undefined;
  }
  if (expression.type === "Identifier") {
    return expression;
  }
  if (expression.type === "MemberExpression" && !expression.computed && expression.property.type === "Identifier") {
    return expression.property;
  }
  return undefined;
}

function estreeRole(node, parents) {
  let child = node;
  let index = parents.length - 1;
  let parent = parents[index];
  if (!parent) {
    return "read";
  }
  if (parent.type === "MemberExpression" && parent.property === child && !parent.computed) {
    child = parent;
    parent = parents[--index];
  }
  if (!parent) {
    return "read";
  }
  if (parent.type === "Property" && parent.key === child && !parent.computed && !parent.shorthand) {
    return "none";
  }
  if (
    (parent.type === "ArrowFunctionExpression" || parent.type === "FunctionExpression") &&
    parent.params.includes(child)
  ) {
    return "none";
  }
  for (let ancestor = index; ancestor >= 0; ancestor--) {
    const type = parents[ancestor].type;
    if (type.startsWith("TS") && !typeExpressionWrappers.has(type)) {
      return "type";
    }
  }
  while (parent && typeExpressionWrappers.has(parent.type) && parent.expression === child) {
    child = parent;
    parent = parents[--index];
  }
  if (!parent) {
    return "read";
  }
  if (parent.type === "CallExpression" && parent.callee === child) {
    return "call";
  }
  if (parent.type === "TaggedTemplateExpression" && parent.tag === child) {
    return "call";
  }
  if (parent.type === "NewExpression" && parent.callee === child) {
    return "new";
  }
  if (parent.type === "UpdateExpression") {
    return "write";
  }
  let target = child;
  let container = parent;
  let position = index;
  while (container && patternTypes.has(container.type)) {
    if (container.type === "Property" && container.key === target && !container.shorthand) {
      return "read";
    }
    target = container;
    container = parents[--position];
  }
  if (container && container.type === "AssignmentExpression" && container.left === target) {
    return "write";
  }
  if (parent.type === "UnaryExpression" && parent.operator === "typeof") {
    return "type";
  }
  return "read";
}

export function analyzeSvelte(text, relativePath) {
  const ast = parse(text, { modern: true });
  const base = path.posix.basename(relativePath);
  const prefix = `${base}#`;
  const starts = lineStarts(text);
  const lineOf = (offset) => lineIndexOf(starts, offset);

  const roles = new Map();
  const identifiers = [];
  const imports = [];
  const switches = [];
  const usages = [];
  const children = [];
  const propTexts = [];
  const events = new Set();
  const callbacks = new Set();
  let parseErrors = 0;

  for (const script of [ast.module, ast.instance]) {
    if (!script) {
      continue;
    }
    const contentStart = script.content.start;
    const contentEnd = script.content.end;
    const scriptText = text.slice(contentStart, contentEnd);
    const analysis = analyzeScript({
      text: scriptText,
      fileName: `${relativePath}.ts`,
      scriptKind: isTypeScript(script) ? ts.ScriptKind.TS : ts.ScriptKind.JS,
      baseOffset: contentStart,
      baseLine: lineOf(contentStart),
      prefix,
      svelte: script === ast.instance,
      inSvelteFile: true,
    });
    parseErrors += analysis.parseErrors;
    for (const [offset, role] of analysis.roles) {
      roles.set(offset, role);
    }
    identifiers.push(...analysis.identifiers);
    imports.push(...analysis.imports);
    switches.push(...analysis.switches);
    children.push(...analysis.symbols);
    if (script === ast.instance) {
      propTexts.push(...analysis.component.propTexts);
      for (const name of analysis.component.events) {
        events.add(name);
      }
      for (const name of analysis.component.callbackProps) {
        callbacks.add(name);
      }
    }
  }

  const setRole = (offset, role) => {
    if (!roles.has(offset)) {
      roles.set(offset, role);
    }
  };

  const markComponentTag = (node) => {
    const segments = node.name.split(".");
    let offset = node.start + 1;
    for (const segment of segments) {
      setRole(offset, "construct");
      offset += segment.length + 1;
    }
    const closing = node.end - node.name.length - 1;
    if (text.startsWith(`</${node.name}`, closing - 2)) {
      setRole(closing, "none");
    }
    identifiers.push({ offset: node.start + 1, name: segments[0] });
    const usage = { offset: node.start + 1, name: node.name, attributes: [] };
    for (const attribute of node.attributes) {
      if (attribute.type === "Attribute") {
        const expression = attributeExpression(attribute);
        const shorthand = expression && expression.type === "Identifier" && expression.start === attribute.start + 1;
        const nameOffset = shorthand ? attribute.start + 1 : attribute.start;
        usage.attributes.push({ name: attribute.name, offset: nameOffset });
        setRole(nameOffset, shorthand ? (/^on/i.test(attribute.name) ? "prop|call" : "prop|read") : "prop");
      } else if (attribute.type === "BindDirective") {
        const nameOffset = attribute.start + "bind:".length;
        const shorthand = attribute.expression?.type === "Identifier" && attribute.expression.start === nameOffset;
        usage.attributes.push({ name: attribute.name, offset: nameOffset });
        setRole(nameOffset, shorthand ? "prop|write" : "prop");
      }
    }
    usages.push(usage);
  };

  const markAttribute = (attribute) => {
    if (attribute.type === "OnDirective") {
      const callee = calleeIdentifier(attribute.expression);
      if (callee) {
        setRole(callee.start, "call");
      }
    } else if (attribute.type === "Attribute" && /^on/i.test(attribute.name)) {
      const callee = calleeIdentifier(attributeExpression(attribute));
      if (callee) {
        setRole(callee.start, "call");
      }
    } else if (attribute.type === "BindDirective") {
      const target = calleeIdentifier(attribute.expression);
      if (target) {
        setRole(target.start, "write");
      }
    } else if (directivePrefixes.has(attribute.type)) {
      const colon = text.indexOf(":", attribute.start);
      if (colon > 0 && colon < attribute.end) {
        let offset = colon + 1;
        for (const segment of attribute.name.split(".")) {
          setRole(offset, "call");
          identifiers.push({ offset, name: segment });
          offset += segment.length + 1;
          break;
        }
      }
    }
  };

  const walk = (node, parents) => {
    if (Array.isArray(node)) {
      for (const item of node) {
        walk(item, parents);
      }
      return;
    }
    if (!node || typeof node !== "object") {
      return;
    }
    if (node.type === "Component") {
      markComponentTag(node);
    }
    if (node.type === "SvelteComponent" || node.type === "SvelteElement") {
      const target = calleeIdentifier(node.expression ?? node.tag);
      if (target && node.type === "SvelteComponent") {
        setRole(target.start, "construct");
      }
    }
    if (Array.isArray(node.attributes)) {
      for (const attribute of node.attributes) {
        if (attribute && typeof attribute === "object") {
          markAttribute(attribute);
        }
      }
    }
    if (node.type === "Identifier" && typeof node.start === "number") {
      const role = estreeRole(node, parents);
      setRole(node.start, role);
      if (node.name.startsWith("$") && node.name.length > 1) {
        setRole(node.start + 1, roles.get(node.start));
      }
      const parent = parents[parents.length - 1];
      const isMemberName = parent?.type === "MemberExpression" && parent.property === node && !parent.computed;
      if (roles.get(node.start) !== "none" && !isMemberName) {
        identifiers.push({ offset: node.start, name: node.name });
      }
    } else if (node.type === "Literal" && typeof node.value === "string" && typeof node.start === "number") {
      setRole(node.start, "none");
    }
    const nextParents = node.type ? [...parents, node] : parents;
    for (const key of Object.keys(node)) {
      if (skippedKeys.has(key)) {
        continue;
      }
      const value = node[key];
      if (value && typeof value === "object") {
        walk(value, nextParents);
      }
    }
  };
  walk(ast.fragment, []);

  const meaningful = (nodes) =>
    nodes.filter((node) => !nonBlockTypes.has(node.type) && typeof node.start === "number" && typeof node.end === "number");
  const lineCount = (node) => lineOf(node.end - 1) - lineOf(node.start) + 1;
  const expand = (nodes, depth) =>
    meaningful(nodes).flatMap((node) => {
      if (depth < maximumDescent && lineCount(node) > wrapperLineLimit) {
        const inner = expand(childNodes(node), depth + 1);
        if (inner.length > 0) {
          return inner;
        }
      }
      return [node];
    });
  for (const node of expand(ast.fragment.nodes, 0)) {
    children.push({
      kind: "block",
      name: `${prefix}${blockLabel(node)}@${lineOf(node.start) + 1}`,
      start: node.start,
      end: node.end,
      names: [],
      children: [],
      abstract: false,
      contract: "",
      prop: false,
      propKeys: [],
      reactive: false,
    });
  }

  if (ast.css) {
    children.push({
      kind: "style",
      name: `${prefix}style`,
      start: ast.css.start,
      end: ast.css.end,
      names: [],
      children: [],
      abstract: false,
      contract: "",
      prop: false,
      propKeys: [],
      reactive: false,
    });
  }

  const eventNames = [...[...events].sort(), ...[...callbacks].sort()];
  const contractLines = [...propTexts];
  if (eventNames.length > 0) {
    contractLines.push(`events: ${eventNames.join(", ")}`);
  }

  children.sort((left, right) => left.start - right.start || right.end - left.end);
  const component = {
    kind: "component",
    name: base,
    start: 0,
    end: text.length,
    names: [0],
    children,
    abstract: false,
    contract: capLines(contractLines.join("\n"), 60),
    prop: false,
    propKeys: [],
    reactive: false,
  };

  return { symbols: [component], roles, identifiers, imports, switches, usages, parseErrors };
}

import path from "node:path";
import ts from "typescript";
import { capLines, columnOf, dedent, indent, stripCarriageReturns } from "./text.mjs";

const lifecycleCalls = new Set(["onMount", "onDestroy", "beforeUpdate", "afterUpdate", "$effect", "$effect.pre", "$effect.root"]);

export function scriptKindFor(fileName) {
  switch (path.extname(fileName).toLowerCase()) {
    case ".tsx":
      return ts.ScriptKind.TSX;
    case ".jsx":
      return ts.ScriptKind.JSX;
    case ".js":
    case ".mjs":
    case ".cjs":
      return ts.ScriptKind.JS;
    default:
      return ts.ScriptKind.TS;
  }
}

function hasModifier(node, kind) {
  return (ts.canHaveModifiers(node) ? ts.getModifiers(node) ?? [] : []).some((modifier) => modifier.kind === kind);
}

function unwrapExpression(expression) {
  let current = expression;
  while (
    current &&
    (ts.isParenthesizedExpression(current) ||
      ts.isAsExpression(current) ||
      ts.isSatisfiesExpression(current) ||
      ts.isNonNullExpression(current) ||
      ts.isTypeAssertionExpression(current))
  ) {
    current = current.expression;
  }
  return current;
}

function isFunctionValue(expression) {
  const value = unwrapExpression(expression);
  return Boolean(value && (ts.isArrowFunction(value) || ts.isFunctionExpression(value)));
}

function calleeName(expression) {
  if (ts.isIdentifier(expression)) {
    return expression.text;
  }
  if (ts.isPropertyAccessExpression(expression) && ts.isIdentifier(expression.expression)) {
    return `${expression.expression.text}.${expression.name.text}`;
  }
  return undefined;
}

function memberNameText(name, sourceFile) {
  if (!name) {
    return undefined;
  }
  if (ts.isIdentifier(name) || ts.isPrivateIdentifier(name) || ts.isStringLiteral(name) || ts.isNumericLiteral(name)) {
    return name.text;
  }
  if (ts.isComputedPropertyName(name)) {
    return `[${name.expression.getText(sourceFile)}]`;
  }
  return name.getText(sourceFile);
}

function isAssignmentOperator(kind) {
  return kind >= ts.SyntaxKind.FirstAssignment && kind <= ts.SyntaxKind.LastAssignment;
}

function isWriteTarget(node) {
  let child = node;
  let parent = node.parent;
  while (parent) {
    if (ts.isBinaryExpression(parent)) {
      return isAssignmentOperator(parent.operatorToken.kind) && parent.left === child;
    }
    if (ts.isPrefixUnaryExpression(parent) || ts.isPostfixUnaryExpression(parent)) {
      return parent.operator === ts.SyntaxKind.PlusPlusToken || parent.operator === ts.SyntaxKind.MinusMinusToken;
    }
    if (ts.isDeleteExpression(parent)) {
      return true;
    }
    if ((ts.isForOfStatement(parent) || ts.isForInStatement(parent)) && parent.initializer === child) {
      return true;
    }
    const passesThrough =
      ts.isArrayLiteralExpression(parent) ||
      ts.isSpreadElement(parent) ||
      ts.isObjectLiteralExpression(parent) ||
      ts.isSpreadAssignment(parent) ||
      ts.isParenthesizedExpression(parent) ||
      (ts.isShorthandPropertyAssignment(parent) && parent.name === child) ||
      (ts.isPropertyAssignment(parent) && parent.initializer === child);
    if (!passesThrough) {
      return false;
    }
    child = parent;
    parent = parent.parent;
  }
  return false;
}

function inTypePosition(node) {
  for (let ancestor = node.parent; ancestor; ancestor = ancestor.parent) {
    if (ts.isTypeNode(ancestor) || ts.isHeritageClause(ancestor)) {
      return true;
    }
  }
  return false;
}

const importLikeParents = new Set([
  ts.SyntaxKind.ImportSpecifier,
  ts.SyntaxKind.ImportClause,
  ts.SyntaxKind.NamespaceImport,
  ts.SyntaxKind.ImportEqualsDeclaration,
  ts.SyntaxKind.ExportSpecifier,
  ts.SyntaxKind.NamespaceExport,
  ts.SyntaxKind.ExportAssignment,
  ts.SyntaxKind.LabeledStatement,
  ts.SyntaxKind.BreakStatement,
  ts.SyntaxKind.ContinueStatement,
  ts.SyntaxKind.MetaProperty,
]);

function isJsxTagName(node) {
  let current = node;
  while (ts.isPropertyAccessExpression(current.parent) && current.parent.expression === current) {
    current = current.parent;
  }
  const parent = current.parent;
  return (
    (ts.isJsxOpeningElement(parent) || ts.isJsxSelfClosingElement(parent) || ts.isJsxClosingElement(parent)) &&
    parent.tagName === current
  );
}

export function identifierRole(node) {
  const parent = node.parent;
  if (!parent || importLikeParents.has(parent.kind)) {
    return "none";
  }
  if (ts.isJsxAttribute(parent) && parent.name === node) {
    return "prop";
  }
  if (isJsxTagName(node)) {
    return ts.isJsxClosingElement(node.parent) ? "none" : "construct";
  }
  if (ts.isBindingElement(parent) && parent.propertyName === node) {
    return "none";
  }
  if (
    parent.name === node &&
    !ts.isShorthandPropertyAssignment(parent) &&
    !ts.isPropertyAccessExpression(parent) &&
    !ts.isQualifiedName(parent)
  ) {
    return "none";
  }
  let target = node;
  if (ts.isPropertyAccessExpression(parent) && parent.name === node) {
    target = parent;
  }
  if (inTypePosition(target)) {
    return "type";
  }
  let outer = target;
  while (
    outer.parent &&
    (ts.isParenthesizedExpression(outer.parent) ||
      ts.isNonNullExpression(outer.parent) ||
      ts.isAsExpression(outer.parent) ||
      ts.isSatisfiesExpression(outer.parent) ||
      ts.isTypeAssertionExpression(outer.parent)) &&
    outer.parent.expression === outer
  ) {
    outer = outer.parent;
  }
  const container = outer.parent;
  if (ts.isCallExpression(container) && container.expression === outer) {
    return "call";
  }
  if (ts.isTaggedTemplateExpression(container) && container.tag === outer) {
    return "call";
  }
  if (ts.isDecorator(container)) {
    return "call";
  }
  if (ts.isNewExpression(container) && container.expression === outer) {
    return "new";
  }
  if (isWriteTarget(outer)) {
    return "write";
  }
  if (ts.isTypeOfExpression(container)) {
    return "type";
  }
  return "read";
}

export function analyzeScript({ text, fileName, scriptKind, baseOffset = 0, baseLine = 0, prefix = "", svelte = false, inSvelteFile = false }) {
  const sourceFile = ts.createSourceFile(fileName, text, ts.ScriptTarget.Latest, true, scriptKind);
  const roles = new Map();
  const identifiers = [];
  const imports = [];
  const component = { propTexts: [], dispatchers: new Set(), events: new Set(), callbackProps: new Set() };

  const absolute = (offset) => offset + baseOffset;
  const startWithDocs = (node) => node.getStart(sourceFile, true);
  const leadingStart = (node) => {
    let boundary = node.getStart(sourceFile, false);
    const ranges = ts.getLeadingCommentRanges(text, node.pos) ?? [];
    for (let index = ranges.length - 1; index >= 0; index--) {
      const between = text.slice(ranges[index].end, boundary);
      if ((between.match(/\n/g) ?? []).length > 1) {
        break;
      }
      boundary = ranges[index].pos;
    }
    return Math.min(startWithDocs(node), boundary);
  };
  const fillLineGaps = (symbols) => {
    const ordered = [...symbols].sort((left, right) => left.start - right.start);
    for (let index = 0; index < ordered.length - 1; index++) {
      const nextLocal = ordered[index + 1].start - baseOffset;
      const nextLineStart = absolute(text.lastIndexOf("\n", nextLocal - 1) + 1);
      if (nextLineStart > ordered[index].end) {
        ordered[index].end = nextLineStart;
      }
    }
    return symbols;
  };
  const slice = (start, end) => stripCarriageReturns(text.slice(start, end)).trimEnd();
  const lineOfLocal = (offset) => sourceFile.getLineAndCharacterOfPosition(offset).line + baseLine;
  const dedentFrom = (start, end) => dedent(slice(start, end), columnOf(text, start));

  const makeSymbol = (fields) => ({
    abstract: false,
    contract: "",
    names: [],
    children: [],
    prop: false,
    reactive: false,
    ...fields,
    start: absolute(fields.start),
    end: absolute(fields.end),
    names: (fields.names ?? []).map(absolute),
    propKeys: fields.propKeys ?? (fields.prop ? [shortName(fields.name)] : []),
  });

  const functionContract = (node, bodyStart) => dedentFrom(startWithDocs(node), bodyStart ?? node.end);

  const memberSignature = (member) => {
    const start = member.getStart(sourceFile, false);
    let end = member.end;
    if ((ts.isMethodDeclaration(member) || ts.isConstructorDeclaration(member) || ts.isAccessor(member)) && member.body) {
      end = member.body.getStart(sourceFile);
    } else if (ts.isPropertyDeclaration(member) && member.initializer && isFunctionValue(member.initializer)) {
      const value = unwrapExpression(member.initializer);
      end = ts.isArrowFunction(value) ? value.equalsGreaterThanToken.end : value.body.getStart(sourceFile);
    }
    return capLines(dedentFrom(start, end), 5);
  };

  const typeContract = (node, members, membersStart, closing) => {
    const header = dedentFrom(startWithDocs(node), membersStart);
    const body = members
      .filter((member) => !ts.isSemicolonClassElement(member))
      .map((member) => indent(memberSignature(member), "  "));
    return capLines([header, ...body, closing].join("\n"), 60);
  };

  const fieldContract = (statementNode, declarationStart, declarationEnd) => {
    const docsStart = startWithDocs(statementNode);
    const ownStart = statementNode.getStart(sourceFile, false);
    const docs = docsStart < ownStart ? dedentFrom(docsStart, ownStart) : "";
    const declaration = capLines(dedentFrom(declarationStart, declarationEnd), 5);
    return docs ? `${docs}\n${declaration}` : declaration;
  };

  const collectMembers = (members, ownerName, isAbstractOwner) => {
    const result = [];
    for (const member of members) {
      const name = memberNameText(member.name, sourceFile);
      const qualified = `${ownerName}.${ts.isConstructorDeclaration(member) ? "constructor" : name}`;
      const start = startWithDocs(member);
      const nameOffsets = member.name ? [member.name.getStart(sourceFile)] : [];
      if (ts.isConstructorDeclaration(member)) {
        const keyword = member.getChildren(sourceFile).find((child) => child.kind === ts.SyntaxKind.ConstructorKeyword);
        result.push(
          makeSymbol({
            kind: "function",
            name: qualified,
            start,
            end: member.end,
            names: keyword ? [keyword.getStart(sourceFile)] : [],
            contract: functionContract(member, member.body?.getStart(sourceFile)),
            hasBody: Boolean(member.body),
          }),
        );
      } else if (ts.isMethodDeclaration(member) || ts.isMethodSignature(member) || ts.isAccessor(member)) {
        const isAbstract = isAbstractOwner || hasModifier(member, ts.SyntaxKind.AbstractKeyword);
        result.push(
          makeSymbol({
            kind: "function",
            name: qualified,
            start,
            end: member.end,
            names: nameOffsets,
            abstract: isAbstract,
            contract: functionContract(member, member.body?.getStart(sourceFile)),
            hasBody: Boolean(member.body),
          }),
        );
      } else if (ts.isPropertyDeclaration(member) || ts.isPropertySignature(member)) {
        const isAbstract = isAbstractOwner || hasModifier(member, ts.SyntaxKind.AbstractKeyword);
        const isFunction = ts.isPropertyDeclaration(member) && member.initializer && isFunctionValue(member.initializer);
        result.push(
          makeSymbol({
            kind: isFunction ? "function" : "field",
            name: qualified,
            start,
            end: member.end,
            names: nameOffsets,
            abstract: isAbstract,
            contract: isFunction ? memberSignature(member) : fieldContract(member, member.getStart(sourceFile, false), member.end),
            hasBody: true,
          }),
        );
      } else if (ts.isClassStaticBlockDeclaration(member)) {
        result.push(
          makeSymbol({
            kind: "block",
            name: `${ownerName}.static@${lineOfLocal(start) + 1}`,
            start,
            end: member.end,
          }),
        );
      }
    }
    return mergeOverloads(result);
  };

  const classSymbol = (node, name) => {
    const symbol = makeSymbol({
      kind: "type",
      name,
      start: leadingStart(node),
      end: node.end,
      names: node.name ? [node.name.getStart(sourceFile)] : [],
      contract: typeContract(node, node.members, node.members.pos, "}"),
    });
    symbol.children = collectMembers(node.members, name, false);
    return symbol;
  };

  const interfaceSymbol = (node, name) => {
    const symbol = makeSymbol({
      kind: "type",
      name,
      start: leadingStart(node),
      end: node.end,
      names: [node.name.getStart(sourceFile)],
      contract: typeContract(node, node.members, node.members.pos, "}"),
    });
    symbol.children = collectMembers(node.members, name, true);
    return symbol;
  };

  const typeAliasSymbol = (node, name) => {
    const literal = ts.isTypeLiteralNode(node.type) ? node.type : undefined;
    const symbol = makeSymbol({
      kind: "type",
      name,
      start: leadingStart(node),
      end: node.end,
      names: [node.name.getStart(sourceFile)],
      contract: literal
        ? typeContract(node, literal.members, literal.members.pos, slice(literal.members.end, node.end).trim())
        : capLines(dedentFrom(startWithDocs(node), node.end), 60),
    });
    if (literal) {
      symbol.children = collectMembers(literal.members, name, true);
    }
    return symbol;
  };

  const enumSymbol = (node, name) =>
    makeSymbol({
      kind: "enum",
      name,
      start: leadingStart(node),
      end: node.end,
      names: [node.name.getStart(sourceFile), ...node.members.map((member) => member.name.getStart(sourceFile))],
      contract: dedentFrom(startWithDocs(node), node.end),
    });

  const bindingNames = (nameNode, into = []) => {
    if (ts.isIdentifier(nameNode)) {
      into.push(nameNode);
    } else {
      for (const element of nameNode.elements) {
        if (!ts.isOmittedExpression(element)) {
          bindingNames(element.name, into);
        }
      }
    }
    return into;
  };

  const declarationKeyword = (statement) => {
    const flags = statement.declarationList.flags;
    if (flags & ts.NodeFlags.Const) {
      return "const";
    }
    if (flags & ts.NodeFlags.Let) {
      return "let";
    }
    return "var";
  };

  const isPropsCall = (expression) => {
    const value = unwrapExpression(expression);
    return Boolean(value && ts.isCallExpression(value) && ts.isIdentifier(value.expression) && value.expression.text === "$props");
  };

  const variableSymbols = (statement, namePrefix, localTypes) => {
    const result = [];
    const declarations = statement.declarationList.declarations;
    const keyword = declarationKeyword(statement);
    const isLegacyProp = svelte && hasModifier(statement, ts.SyntaxKind.ExportKeyword) && keyword !== "const";
    const statementStart = leadingStart(statement);
    declarations.forEach((declaration, position) => {
      const isFirst = position === 0;
      const isLast = position === declarations.length - 1;
      const declarationStart = isFirst ? statementStart : leadingStart(declaration);
      const declarationEnd = isLast ? statement.end : declaration.end;
      const contractStart = isFirst ? statement.getStart(sourceFile, false) : declaration.getStart(sourceFile);
      const contractPrefix = isFirst ? "" : `${keyword} `;
      const declarationContract = () =>
        isFirst
          ? fieldContract(statement, contractStart, declarationEnd)
          : contractPrefix + capLines(dedentFrom(contractStart, declarationEnd), 5);

      if (svelte && declaration.initializer && isPropsCall(declaration.initializer)) {
        component.propTexts.push(dedentFrom(statement.getStart(sourceFile, false), statement.end));
        const typeName =
          declaration.type && ts.isTypeReferenceNode(declaration.type) && ts.isIdentifier(declaration.type.typeName)
            ? declaration.type.typeName.text
            : undefined;
        const propsType = typeName ? localTypes.get(typeName) : undefined;
        if (propsType) {
          component.propTexts.unshift(propsType.contract);
        }
        const elements = ts.isObjectBindingPattern(declaration.name) ? declaration.name.elements : [];
        if (!ts.isObjectBindingPattern(declaration.name)) {
          result.push(
            makeSymbol({
              kind: "field",
              name: `${namePrefix}${declaration.name.getText(sourceFile)}`,
              start: declarationStart,
              end: declarationEnd,
              names: bindingNames(declaration.name).map((identifier) => identifier.getStart(sourceFile)),
              contract: fieldContract(statement, contractStart, declarationEnd),
              prop: true,
              propKeys: [],
            }),
          );
          return;
        }
        elements.forEach((element, elementPosition) => {
          const key = (element.propertyName ?? element.name).getText(sourceFile);
          const offsets = bindingNames(element.name).map((identifier) => identifier.getStart(sourceFile));
          if (/^on[a-z]/.test(key)) {
            component.callbackProps.add(key);
          }
          const member = propsType?.children.find((child) => child.name === `${propsType.name}.${key}`);
          if (member) {
            member.prop = true;
          }
          const elementStart = elementPosition === 0 ? declarationStart : leadingStart(element);
          const elementEnd = elementPosition === elements.length - 1 ? declarationEnd : element.end;
          result.push(
            makeSymbol({
              kind: "field",
              name: `${namePrefix}${element.dotDotDotToken ? element.name.getText(sourceFile) : key}`,
              start: elementStart,
              end: elementEnd,
              names: offsets,
              contract: capLines(dedentFrom(element.getStart(sourceFile), element.end), 5),
              prop: true,
              propKeys: element.dotDotDotToken ? [] : [key],
            }),
          );
        });
        return;
      }

      if (svelte && declaration.initializer) {
        const value = unwrapExpression(declaration.initializer);
        if (ts.isCallExpression(value) && calleeName(value.expression) === "createEventDispatcher") {
          for (const identifier of bindingNames(declaration.name)) {
            component.dispatchers.add(identifier.text);
          }
        }
      }

      if (isLegacyProp) {
        component.propTexts.push(dedentFrom(statement.getStart(sourceFile, false), statement.end));
        for (const identifier of bindingNames(declaration.name)) {
          if (/^on[a-z]/.test(identifier.text)) {
            component.callbackProps.add(identifier.text);
          }
        }
      }

      if (ts.isIdentifier(declaration.name) && declaration.initializer && isFunctionValue(declaration.initializer)) {
        const value = unwrapExpression(declaration.initializer);
        const signatureEnd = ts.isArrowFunction(value) ? value.equalsGreaterThanToken.end : value.body.getStart(sourceFile);
        const docsStart = isFirst ? startWithDocs(statement) : contractStart;
        result.push(
          makeSymbol({
            kind: "function",
            name: `${namePrefix}${declaration.name.text}`,
            start: declarationStart,
            end: declarationEnd,
            names: [declaration.name.getStart(sourceFile)],
            contract: contractPrefix + dedentFrom(docsStart, signatureEnd),
            hasBody: true,
          }),
        );
        return;
      }

      const identifiersInName = bindingNames(declaration.name);
      if (ts.isIdentifier(declaration.name)) {
        result.push(
          makeSymbol({
            kind: "field",
            name: `${namePrefix}${declaration.name.text}`,
            start: declarationStart,
            end: declarationEnd,
            names: [declaration.name.getStart(sourceFile)],
            contract: declarationContract(),
            prop: isLegacyProp,
          }),
        );
        return;
      }
      identifiersInName.forEach((identifier, identifierPosition) => {
        const bindingElement = identifier.parent;
        const elementStart =
          identifierPosition === 0 ? declarationStart : leadingStart(ts.isBindingElement(bindingElement) ? bindingElement : identifier);
        const elementEnd =
          identifierPosition === identifiersInName.length - 1
            ? declarationEnd
            : (ts.isBindingElement(bindingElement) ? bindingElement : identifier).end;
        result.push(
          makeSymbol({
            kind: "field",
            name: `${namePrefix}${identifier.text}`,
            start: elementStart,
            end: elementEnd,
            names: [identifier.getStart(sourceFile)],
            contract: declarationContract(),
            prop: isLegacyProp,
          }),
        );
      });
    });
    return fillLineGaps(result);
  };

  const blockSymbol = (statements, namePrefix, label) => {
    const start = leadingStart(statements[0]);
    const end = statements[statements.length - 1].end;
    return makeSymbol({
      kind: "block",
      name: `${namePrefix}${label}@${lineOfLocal(statements[0].getStart(sourceFile)) + 1}`,
      start,
      end,
    });
  };

  const svelteStatementBlock = (statement, namePrefix) => {
    if (ts.isLabeledStatement(statement) && statement.label.text === "$") {
      const inner = statement.statement;
      let assigned;
      if (
        ts.isExpressionStatement(inner) &&
        ts.isBinaryExpression(inner.expression) &&
        inner.expression.operatorToken.kind === ts.SyntaxKind.EqualsToken &&
        ts.isIdentifier(inner.expression.left)
      ) {
        assigned = inner.expression.left;
      }
      const symbol = blockSymbol([statement], namePrefix, assigned ? `$:${assigned.text}` : "$:");
      if (assigned) {
        symbol.names.push(absolute(assigned.getStart(sourceFile)));
        symbol.reactive = true;
      }
      return symbol;
    }
    if (ts.isExpressionStatement(statement) && ts.isCallExpression(statement.expression)) {
      const name = calleeName(statement.expression.expression);
      if (name && lifecycleCalls.has(name)) {
        return blockSymbol([statement], namePrefix, name);
      }
    }
    return undefined;
  };

  const collectStatements = (statements, namePrefix) => {
    const result = [];
    const localTypes = new Map();
    const typeSymbols = new Map();
    for (const statement of statements) {
      if (ts.isInterfaceDeclaration(statement)) {
        const symbol = interfaceSymbol(statement, `${namePrefix}${statement.name.text}`);
        typeSymbols.set(statement, symbol);
        localTypes.set(statement.name.text, symbol);
      } else if (ts.isTypeAliasDeclaration(statement)) {
        const symbol = typeAliasSymbol(statement, `${namePrefix}${statement.name.text}`);
        typeSymbols.set(statement, symbol);
        localTypes.set(statement.name.text, symbol);
      }
    }
    let pending = [];
    const flush = () => {
      if (pending.length > 0) {
        result.push(blockSymbol(pending, namePrefix, "block"));
        pending = [];
      }
    };
    for (const statement of statements) {
      if (ts.isImportDeclaration(statement)) {
        flush();
        recordImport(statement);
        continue;
      }
      if (
        ts.isImportEqualsDeclaration(statement) ||
        (!inSvelteFile &&
          (ts.isExportDeclaration(statement) ||
            ts.isEmptyStatement(statement) ||
            (ts.isExpressionStatement(statement) && ts.isStringLiteral(statement.expression))))
      ) {
        flush();
        continue;
      }
      if (ts.isFunctionDeclaration(statement)) {
        flush();
        const name = `${namePrefix}${statement.name?.text ?? "default"}`;
        result.push(
          makeSymbol({
            kind: "function",
            name,
            start: leadingStart(statement),
            end: statement.end,
            names: statement.name ? [statement.name.getStart(sourceFile)] : [],
            contract: functionContract(statement, statement.body?.getStart(sourceFile)),
            hasBody: Boolean(statement.body),
          }),
        );
        continue;
      }
      if (ts.isClassDeclaration(statement)) {
        flush();
        result.push(classSymbol(statement, `${namePrefix}${statement.name?.text ?? "default"}`));
        continue;
      }
      if (typeSymbols.has(statement)) {
        flush();
        result.push(typeSymbols.get(statement));
        continue;
      }
      if (ts.isEnumDeclaration(statement)) {
        flush();
        result.push(enumSymbol(statement, `${namePrefix}${statement.name.text}`));
        continue;
      }
      if (ts.isModuleDeclaration(statement)) {
        flush();
        result.push(moduleSymbol(statement, namePrefix));
        continue;
      }
      if (ts.isVariableStatement(statement)) {
        flush();
        result.push(...variableSymbols(statement, namePrefix, localTypes));
        continue;
      }
      if (ts.isExportAssignment(statement) && isFunctionValue(statement.expression)) {
        flush();
        const value = unwrapExpression(statement.expression);
        const signatureEnd = ts.isArrowFunction(value) ? value.equalsGreaterThanToken.end : value.body.getStart(sourceFile);
        result.push(
          makeSymbol({
            kind: "function",
            name: `${namePrefix}default`,
            start: leadingStart(statement),
            end: statement.end,
            contract: dedentFrom(startWithDocs(statement), signatureEnd),
            hasBody: true,
          }),
        );
        continue;
      }
      if (svelte) {
        const special = svelteStatementBlock(statement, namePrefix);
        if (special) {
          flush();
          result.push(special);
          continue;
        }
      }
      pending.push(statement);
    }
    flush();
    return mergeOverloads(result);
  };

  const moduleSymbol = (node, namePrefix) => {
    let body = node.body;
    let name = memberNameText(node.name, sourceFile);
    const names = [node.name.getStart(sourceFile)];
    while (body && ts.isModuleDeclaration(body)) {
      name = `${name}.${memberNameText(body.name, sourceFile)}`;
      names.push(body.name.getStart(sourceFile));
      body = body.body;
    }
    const qualified = `${namePrefix}${name}`;
    const symbol = makeSymbol({
      kind: "type",
      name: qualified,
      start: leadingStart(node),
      end: node.end,
      names,
    });
    if (body && ts.isModuleBlock(body)) {
      symbol.children = collectStatements(body.statements, `${qualified}.`);
      const header = dedentFrom(startWithDocs(node), body.getStart(sourceFile) + 1);
      const childContracts = symbol.children
        .filter((child) => child.contract)
        .map((child) => indent(child.contract, "  "));
      symbol.contract = capLines([header, ...childContracts, "}"].join("\n"), 60);
    } else {
      symbol.contract = dedentFrom(startWithDocs(node), node.end);
    }
    return symbol;
  };

  const recordImport = (statement) => {
    if (!ts.isStringLiteral(statement.moduleSpecifier)) {
      return;
    }
    const specifier = statement.moduleSpecifier.text;
    const clause = statement.importClause;
    if (!clause) {
      return;
    }
    const add = (identifier) =>
      imports.push({ name: identifier.text, offset: absolute(identifier.getStart(sourceFile)), specifier });
    if (clause.name) {
      add(clause.name);
    }
    const bindings = clause.namedBindings;
    if (bindings && ts.isNamespaceImport(bindings)) {
      add(bindings.name);
    } else if (bindings) {
      for (const element of bindings.elements) {
        add(element.name);
      }
    }
  };

  const symbols = collectStatements(sourceFile.statements, prefix);

  const switches = [];
  const visit = (node) => {
    if (ts.isSwitchStatement(node)) {
      const caseOffsets = [];
      for (const clause of node.caseBlock.clauses) {
        if (!ts.isCaseClause(clause)) {
          continue;
        }
        const expression = unwrapExpression(clause.expression);
        if (ts.isPropertyAccessExpression(expression)) {
          caseOffsets.push(absolute(expression.name.getStart(sourceFile)));
        } else if (ts.isIdentifier(expression)) {
          caseOffsets.push(absolute(expression.getStart(sourceFile)));
        }
      }
      switches.push({ offset: absolute(node.getStart(sourceFile)), caseOffsets });
    }
    if (node.kind === ts.SyntaxKind.SuperKeyword || node.kind === ts.SyntaxKind.ThisKeyword) {
      const parent = node.parent;
      roles.set(
        absolute(node.getStart(sourceFile)),
        ts.isCallExpression(parent) && parent.expression === node ? "call" : "none",
      );
    }
    if (ts.isIdentifier(node) || ts.isPrivateIdentifier(node)) {
      const role = identifierRole(node);
      const offset = absolute(node.getStart(sourceFile));
      roles.set(offset, role);
      if (node.text.startsWith("$") && node.text.length > 1 && !roles.has(offset + 1)) {
        roles.set(offset + 1, role);
      }
      const isMemberName = ts.isPropertyAccessExpression(node.parent) && node.parent.name === node;
      if (role !== "none" && role !== "prop" && !isMemberName && ts.isIdentifier(node)) {
        identifiers.push({ offset, name: node.text });
      }
    } else if (ts.isStringLiteralLike(node)) {
      const offset = absolute(node.getStart(sourceFile));
      if (!roles.has(offset)) {
        roles.set(offset, "none");
        roles.set(offset + 1, "none");
      }
    }
    if (
      svelte &&
      ts.isCallExpression(node) &&
      ts.isIdentifier(node.expression) &&
      component.dispatchers.has(node.expression.text) &&
      node.arguments.length > 0 &&
      ts.isStringLiteralLike(node.arguments[0])
    ) {
      component.events.add(node.arguments[0].text);
    }
    ts.forEachChild(node, visit);
  };
  visit(sourceFile);

  return { symbols, roles, identifiers, imports, switches, component, parseErrors: sourceFile.parseDiagnostics?.length ?? 0 };
}

export function shortName(name) {
  return name.slice(Math.max(name.lastIndexOf("#"), name.lastIndexOf(".")) + 1);
}

export function mergeOverloads(symbols) {
  const result = [];
  for (const symbol of symbols) {
    const previous = result[result.length - 1];
    if (
      previous &&
      previous.kind === "function" &&
      symbol.kind === "function" &&
      previous.name === symbol.name &&
      previous.hasBody === false
    ) {
      symbol.start = previous.start;
      symbol.names = [...previous.names, ...symbol.names];
      symbol.contract = `${previous.contract}\n${symbol.contract}`;
      symbol.abstract = previous.abstract && symbol.abstract;
      result[result.length - 1] = symbol;
      continue;
    }
    result.push(symbol);
  }
  return result;
}

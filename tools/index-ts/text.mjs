export function lineStarts(text) {
  const starts = [0];
  for (let index = 0; index < text.length; index++) {
    if (text.charCodeAt(index) === 10) {
      starts.push(index + 1);
    }
  }
  return starts;
}

export function lineIndexOf(starts, offset) {
  let low = 0;
  let high = starts.length - 1;
  while (low < high) {
    const middle = (low + high + 1) >> 1;
    if (starts[middle] <= offset) {
      low = middle;
    } else {
      high = middle - 1;
    }
  }
  return low;
}

export function lastLineNumber(text) {
  const starts = lineStarts(text);
  if (starts.length > 1 && starts[starts.length - 1] === text.length) {
    return starts.length - 1;
  }
  return starts.length;
}

export function columnOf(text, offset) {
  return offset - (text.lastIndexOf("\n", offset - 1) + 1);
}

export function dedent(text, column) {
  if (column <= 0) {
    return text;
  }
  const lines = text.split("\n");
  for (let index = 1; index < lines.length; index++) {
    let strip = 0;
    while (strip < column && strip < lines[index].length && (lines[index][strip] === " " || lines[index][strip] === "\t")) {
      strip++;
    }
    lines[index] = lines[index].slice(strip);
  }
  return lines.join("\n");
}

export function capLines(text, maximum) {
  const lines = text.split("\n");
  if (lines.length <= maximum) {
    return text;
  }
  return [...lines.slice(0, maximum), "..."].join("\n");
}

export function indent(text, prefix) {
  return text
    .split("\n")
    .map((line) => (line.length > 0 ? prefix + line : line))
    .join("\n");
}

export function stripCarriageReturns(text) {
  return text.replace(/\r/g, "");
}

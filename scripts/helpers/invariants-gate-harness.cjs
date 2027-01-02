'use strict';

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const {
  UI_SRC_DIR,
  LEGACY_APP_JS,
  MAX_MODULE_LINES,
  listAppJSModules,
  readAppJSSource,
  readAppCSSSource,
  checkAppJSBundle,
  loadTypeScriptAPI,
} = require('../ui-bundle.cjs');

const REPO_ROOT = path.resolve(__dirname, '../..');
const READER_RETURN_JS = path.join(REPO_ROOT, 'android/app/src/main/assets/reader-return.js');
const HOST_DIR = path.join(REPO_ROOT, 'web/reader/host');
const APPLY_HOST_PATH = path.join(REPO_ROOT, 'web/reader/apply-host.py');

function readAbsText(absPath) {
  return fs.readFileSync(absPath, 'utf8');
}

function readAbsBytes(absPath) {
  return fs.readFileSync(absPath);
}

function readRepoText(relPath) {
  return fs.readFileSync(path.join(REPO_ROOT, relPath), 'utf8');
}

function readRepoBytes(relPath) {
  return fs.readFileSync(path.join(REPO_ROOT, relPath));
}

function readHostText(name) {
  return fs.readFileSync(path.join(HOST_DIR, name), 'utf8');
}

function readUiShardText(name) {
  return fs.readFileSync(path.join(UI_SRC_DIR, name), 'utf8');
}

function repoFileExists(relPath) {
  return fs.existsSync(path.join(REPO_ROOT, relPath));
}

function readUIModules() {
  const names = listAppJSModules(UI_SRC_DIR);
  assert.ok(names.length > 0, 'static/ui/src must contain modular JS files');
  return names.map((name) => ({
    name,
    content: fs.readFileSync(path.join(UI_SRC_DIR, name), 'utf8'),
  }));
}

function readInvariantsLedger() {
  const overview = fs.readFileSync(path.join(REPO_ROOT, 'docs/INVARIANTS.md'), 'utf8');
  const shardsDir = path.join(REPO_ROOT, 'docs/invariants');
  const shardNames = fs
    .readdirSync(shardsDir)
    .filter((name) => name.endsWith('.md'))
    .sort();
  assert.ok(shardNames.length > 0, 'docs/invariants must contain shard markdown files');
  const shards = shardNames.map((name) => fs.readFileSync(path.join(shardsDir, name), 'utf8'));
  return [overview, ...shards].join('\n\n');
}

function listInvariantsGateFiles() {
  const scriptsDir = path.join(REPO_ROOT, 'scripts');
  return fs
    .readdirSync(scriptsDir)
    .filter((name) => name.startsWith('invariants-gate') && name.endsWith('.test.cjs'))
    .sort()
    .map((name) => path.join(scriptsDir, name));
}

function stripCLikeComments(source) {
  return source
    .replace(/\/\*[\s\S]*?\*\//g, '')
    .replace(/\/\/[^\n]*/g, '');
}

function stripFunctionBody(source, fnName) {
  const sigRe = new RegExp(`function\\s+${fnName}\\s*\\([^)]*\\)\\s*\\{`);
  const match = sigRe.exec(source);
  if (!match) return { found: false, stripped: source };
  let depth = 0;
  let end = match.index + match[0].length;
  for (let i = match.index + match[0].length - 1; i < source.length; i += 1) {
    if (source[i] === '{') depth += 1;
    else if (source[i] === '}') {
      depth -= 1;
      if (depth === 0) {
        end = i + 1;
        break;
      }
    }
  }
  return {
    found: true,
    stripped: source.slice(0, match.index) + source.slice(end),
  };
}

function extractMarkdownSection(markdown, sectionNum) {
  const normalized = markdown.replace(/\r\n/g, '\n');
  const escaped = sectionNum.replace(/\./g, '\\.');
  const startMatch = new RegExp(`^###\\s+${escaped}(?:\\s|$)`, 'm').exec(normalized);
  assert.ok(startMatch, `docs/INVARIANTS.md must define ### ${sectionNum} section heading`);
  const startIdx = startMatch.index;
  const bodyStart = startIdx + startMatch[0].length;
  const nextHeadingOffset = normalized.slice(bodyStart).search(/\n###?\s+/);
  return nextHeadingOffset >= 0
    ? normalized.slice(startIdx, bodyStart + nextHeadingOffset)
    : normalized.slice(startIdx);
}

function extractBalancedDelimited(source, openIndex, openCh, closeCh) {
  if (openIndex < 0 || source[openIndex] !== openCh) return null;
  let depth = 0;
  for (let i = openIndex; i < source.length; i += 1) {
    const ch = source[i];
    if (ch === openCh) depth += 1;
    else if (ch === closeCh) {
      depth -= 1;
      if (depth === 0) {
        return source.slice(openIndex, i + 1);
      }
    }
  }
  return null;
}

function extractBalancedBlockFrom(source, openBraceIndex) {
  return extractBalancedDelimited(source, openBraceIndex, '{', '}');
}

function extractBalancedParensFrom(source, openParenIndex) {
  return extractBalancedDelimited(source, openParenIndex, '(', ')');
}

function extractFunctionBlock(source, anchor, label) {
  const idx = source.indexOf(anchor);
  assert.ok(idx >= 0, `missing anchor ${label || anchor}`);
  const braceIdx = source.indexOf('{', idx + anchor.length - 1);
  const block = extractBalancedBlockFrom(source, braceIdx);
  assert.ok(block, `${label || anchor} must have balanced braces`);
  return block;
}

function assertTokensInOrder(text, tokens, contextLabel) {
  let cursor = 0;
  for (const token of tokens) {
    const pos = text.indexOf(token, cursor);
    assert.ok(
      pos >= 0,
      `${contextLabel}: expected token ${JSON.stringify(token)} at or after offset ${cursor}`
    );
    cursor = pos + token.length;
  }
}

function listSourceFilesRecursive(dir, exts) {
  const results = [];
  if (!fs.existsSync(dir)) return results;
  for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
    const full = path.join(dir, entry.name);
    if (entry.isDirectory()) {
      results.push(...listSourceFilesRecursive(full, exts));
    } else if (entry.isFile() && exts.some((ext) => entry.name.endsWith(ext))) {
      results.push(full);
    }
  }
  return results.sort();
}

function stripCommentsPreserveLines(source) {
  let out = '';
  let i = 0;
  const n = source.length;
  let lastSig = '';
  let lastWord = '';
  const regexPrevKeywords = new Set([
    'return', 'case', 'throw', 'in', 'of', 'typeof', 'void', 'delete', 'new', 'else', 'do', 'yield', 'await',
  ]);
  const regexPrevChars = new Set(['', '(', '[', '{', ',', ';', '=', ':', '!', '?', '&', '|', '^', '~', '+', '-', '*', '%', '<', '>']);

  while (i < n) {
    const ch = source[i];
    const next = i + 1 < n ? source[i + 1] : '';

    // Kotlin triple-quoted raw string: """..."""
    if (ch === '"' && next === '"' && source[i + 2] === '"') {
      const end = source.indexOf('"""', i + 3);
      const stop = end >= 0 ? end + 3 : n;
      out += source.slice(i, stop);
      i = stop;
      lastSig = '"';
      lastWord = '';
      continue;
    }

    // Single-quoted, double-quoted, or template string literals
    if (ch === '\'' || ch === '"' || ch === '`') {
      const quote = ch;
      let j = i + 1;
      while (j < n) {
        if (source[j] === '\\') {
          j += 2;
          continue;
        }
        if (source[j] === quote) {
          j += 1;
          break;
        }
        j += 1;
      }
      out += source.slice(i, j);
      i = j;
      lastSig = quote;
      lastWord = '';
      continue;
    }

    // Line comment // ...
    if (ch === '/' && next === '/') {
      let j = i + 2;
      while (j < n && source[j] !== '\n') j += 1;
      i = j;
      continue;
    }

    // Block comment /* ... */ (preserve line breaks so line numbers stay accurate)
    if (ch === '/' && next === '*') {
      const end = source.indexOf('*/', i + 2);
      const stop = end >= 0 ? end + 2 : n;
      for (let k = i; k < stop; k += 1) {
        if (source[k] === '\n') out += '\n';
      }
      i = stop;
      continue;
    }

    // JS regex literal /.../flags (only when '/' cannot be division)
    if (ch === '/' && (regexPrevChars.has(lastSig) || regexPrevKeywords.has(lastWord))) {
      let j = i + 1;
      let inClass = false;
      let closed = false;
      while (j < n && source[j] !== '\n') {
        if (source[j] === '\\') {
          j += 2;
          continue;
        }
        if (source[j] === '[') {
          inClass = true;
        } else if (source[j] === ']') {
          inClass = false;
        } else if (source[j] === '/' && !inClass) {
          j += 1;
          closed = true;
          break;
        }
        j += 1;
      }
      if (closed) {
        while (j < n && /[a-z]/i.test(source[j])) j += 1;
        out += source.slice(i, j);
        i = j;
        lastSig = '/';
        lastWord = '';
        continue;
      }
    }

    out += ch;
    if (/[A-Za-z0-9_$]/.test(ch)) {
      if (lastSig === 'W') lastWord += ch;
      else lastWord = ch;
      lastSig = 'W';
    } else if (!/\s/.test(ch)) {
      lastSig = ch;
      lastWord = '';
    }
    i += 1;
  }
  return out;
}

function stripJSCommentsPreserveLines(source) {
  let out = '';
  let i = 0;
  const n = source.length;
  let regexAllowed = true;
  let prevWasDot = false;
  let pendingControlParen = false;
  let pendingForKeyword = false;
  const parenStack = [];
  const templateStack = [];

  const regexPrefixKeywords = new Set([
    'return', 'throw', 'case', 'delete', 'void', 'typeof', 'yield', 'await',
    'in', 'instanceof', 'of', 'new', 'else', 'do',
  ]);
  const controlCondKeywords = new Set(['if', 'while', 'for', 'with']);
  const isIdentStart = (ch) => (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || ch === '_' || ch === '$';
  const isIdentPart = (ch) => isIdentStart(ch) || (ch >= '0' && ch <= '9');

  const scanTemplateBody = () => {
    while (i < n) {
      const ch = source[i];
      if (ch === '\\') {
        const end = (i + 2 < n && source[i + 1] === '\r' && source[i + 2] === '\n')
          ? i + 3
          : Math.min(n, i + 2);
        out += source.slice(i, end);
        i = end;
        continue;
      }
      if (ch === '`') {
        out += '`';
        i += 1;
        regexAllowed = false;
        prevWasDot = false;
        pendingControlParen = false;
        pendingForKeyword = false;
        return;
      }
      if (ch === '$' && i + 1 < n && source[i + 1] === '{') {
        out += '${';
        i += 2;
        templateStack.push({ braceDepth: 1 });
        regexAllowed = true;
        prevWasDot = false;
        pendingControlParen = false;
        pendingForKeyword = false;
        return;
      }
      out += ch;
      i += 1;
    }
  };

  const scanQuotedString = (quote) => {
    out += quote;
    i += 1;
    while (i < n) {
      const ch = source[i];
      if (ch === '\\') {
        const end = (i + 2 < n && source[i + 1] === '\r' && source[i + 2] === '\n')
          ? i + 3
          : Math.min(n, i + 2);
        out += source.slice(i, end);
        i = end;
        continue;
      }
      out += ch;
      i += 1;
      if (ch === quote || ch === '\n') {
        return;
      }
    }
  };

  const tryScanRegex = () => {
    let j = i + 1;
    let inClass = false;
    while (j < n) {
      const ch = source[j];
      if (ch === '\n' || ch === '\r') return false;
      if (ch === '\\') {
        if (j + 1 >= n || source[j + 1] === '\n' || source[j + 1] === '\r') return false;
        j += 2;
        continue;
      }
      if (ch === '[') {
        inClass = true;
        j += 1;
        continue;
      }
      if (ch === ']') {
        inClass = false;
        j += 1;
        continue;
      }
      if (ch === '/' && !inClass) {
        j += 1;
        while (j < n && ((source[j] >= 'a' && source[j] <= 'z') || (source[j] >= 'A' && source[j] <= 'Z'))) {
          j += 1;
        }
        out += source.slice(i, j);
        i = j;
        regexAllowed = false;
        prevWasDot = false;
        pendingControlParen = false;
        pendingForKeyword = false;
        return true;
      }
      j += 1;
    }
    return false;
  };

  while (i < n) {
    const ch = source[i];
    const next = i + 1 < n ? source[i + 1] : '';

    if (ch === ' ' || ch === '\t' || ch === '\r' || ch === '\n' || ch === '\f' || ch === '\v') {
      out += ch;
      i += 1;
      continue;
    }

    // Line comment // ...
    if (ch === '/' && next === '/') {
      i += 2;
      while (i < n && source[i] !== '\n') i += 1;
      continue;
    }

    // Block comment /* ... */ (preserve line count; emit single space if single-line to avoid token pasting)
    if (ch === '/' && next === '*') {
      const end = source.indexOf('*/', i + 2);
      const stop = end >= 0 ? end + 2 : n;
      let sawNewline = false;
      for (let k = i; k < stop; k += 1) {
        if (source[k] === '\n') {
          out += '\n';
          sawNewline = true;
        }
      }
      if (!sawNewline) out += ' ';
      i = stop;
      continue;
    }

    // Regex literal /.../flags
    if (ch === '/' && regexAllowed) {
      pendingControlParen = false;
      pendingForKeyword = false;
      if (tryScanRegex()) continue;
      out += '/';
      i += 1;
      regexAllowed = true;
      prevWasDot = false;
      continue;
    }

    // Single- or double-quoted string literal (preserved verbatim so embedded // never strips code)
    if (ch === '\'' || ch === '"') {
      pendingControlParen = false;
      pendingForKeyword = false;
      scanQuotedString(ch);
      regexAllowed = false;
      prevWasDot = false;
      continue;
    }

    // Template literal `...` with nested ${...} interpolation support
    if (ch === '`') {
      pendingControlParen = false;
      pendingForKeyword = false;
      out += '`';
      i += 1;
      scanTemplateBody();
      continue;
    }

    if (ch === '{') {
      if (templateStack.length > 0) {
        templateStack[templateStack.length - 1].braceDepth += 1;
      }
      out += ch;
      i += 1;
      regexAllowed = true;
      prevWasDot = false;
      pendingControlParen = false;
      pendingForKeyword = false;
      continue;
    }

    if (ch === '}') {
      out += ch;
      i += 1;
      if (templateStack.length > 0) {
        const top = templateStack[templateStack.length - 1];
        top.braceDepth -= 1;
        if (top.braceDepth === 0) {
          templateStack.pop();
          scanTemplateBody();
          continue;
        }
      }
      regexAllowed = true;
      prevWasDot = false;
      pendingControlParen = false;
      pendingForKeyword = false;
      continue;
    }

    if (isIdentStart(ch)) {
      const start = i;
      i += 1;
      while (i < n && isIdentPart(source[i])) i += 1;
      const word = source.slice(start, i);
      out += word;
      if (!prevWasDot && controlCondKeywords.has(word)) {
        pendingControlParen = true;
        pendingForKeyword = word === 'for';
        regexAllowed = false;
      } else if (!prevWasDot && pendingForKeyword && word === 'await') {
        pendingControlParen = true;
        pendingForKeyword = false;
        regexAllowed = false;
      } else {
        pendingControlParen = false;
        pendingForKeyword = false;
        regexAllowed = !prevWasDot && regexPrefixKeywords.has(word);
      }
      prevWasDot = false;
      continue;
    }

    if (ch >= '0' && ch <= '9') {
      const start = i;
      i += 1;
      while (i < n && isIdentPart(source[i])) i += 1;
      out += source.slice(start, i);
      regexAllowed = false;
      prevWasDot = false;
      pendingControlParen = false;
      pendingForKeyword = false;
      continue;
    }

    if ((ch === '+' && next === '+') || (ch === '-' && next === '-')) {
      out += source.slice(i, i + 2);
      i += 2;
      regexAllowed = false;
      prevWasDot = false;
      pendingControlParen = false;
      pendingForKeyword = false;
      continue;
    }

    out += ch;
    switch (ch) {
      case '(':
        parenStack.push(pendingControlParen);
        regexAllowed = true;
        prevWasDot = false;
        pendingControlParen = false;
        pendingForKeyword = false;
        break;
      case ')':
        regexAllowed = parenStack.length > 0 ? parenStack.pop() : false;
        prevWasDot = false;
        pendingControlParen = false;
        pendingForKeyword = false;
        break;
      case ']':
        regexAllowed = false;
        prevWasDot = false;
        pendingControlParen = false;
        pendingForKeyword = false;
        break;
      case '.':
        regexAllowed = false;
        prevWasDot = true;
        pendingControlParen = false;
        pendingForKeyword = false;
        break;
      case '[':
      case ',':
      case ';':
      case ':':
      case '?':
      case '=':
      case '!':
      case '&':
      case '|':
      case '^':
      case '~':
      case '+':
      case '-':
      case '*':
      case '/':
      case '%':
      case '<':
      case '>':
        regexAllowed = true;
        prevWasDot = false;
        pendingControlParen = false;
        pendingForKeyword = false;
        break;
      default:
        prevWasDot = false;
        pendingControlParen = false;
        pendingForKeyword = false;
        break;
    }
    i += 1;
  }

  return out;
}

module.exports = {
  REPO_ROOT,
  READER_RETURN_JS,
  HOST_DIR,
  APPLY_HOST_PATH,
  UI_SRC_DIR,
  LEGACY_APP_JS,
  MAX_MODULE_LINES,
  listAppJSModules,
  readAppJSSource,
  readAppCSSSource,
  checkAppJSBundle,
  loadTypeScriptAPI,
  readAbsText,
  readAbsBytes,
  readRepoText,
  readRepoBytes,
  readHostText,
  readUiShardText,
  repoFileExists,
  readUIModules,
  readInvariantsLedger,
  listInvariantsGateFiles,
  stripCLikeComments,
  stripFunctionBody,
  extractMarkdownSection,
  extractBalancedDelimited,
  extractBalancedBlockFrom,
  extractBalancedParensFrom,
  extractFunctionBlock,
  assertTokensInOrder,
  listSourceFilesRecursive,
  stripCommentsPreserveLines,
  stripJSCommentsPreserveLines,
};

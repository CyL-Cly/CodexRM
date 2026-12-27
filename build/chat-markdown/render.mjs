import MarkdownIt from "markdown-it";
import katex from "katex";
import hljs from "highlight.js/lib/core";
import bash from "highlight.js/lib/languages/bash";
import c from "highlight.js/lib/languages/c";
import cpp from "highlight.js/lib/languages/cpp";
import csharp from "highlight.js/lib/languages/csharp";
import css from "highlight.js/lib/languages/css";
import diff from "highlight.js/lib/languages/diff";
import go from "highlight.js/lib/languages/go";
import java from "highlight.js/lib/languages/java";
import javascript from "highlight.js/lib/languages/javascript";
import json from "highlight.js/lib/languages/json";
import kotlin from "highlight.js/lib/languages/kotlin";
import markdown from "highlight.js/lib/languages/markdown";
import powershell from "highlight.js/lib/languages/powershell";
import python from "highlight.js/lib/languages/python";
import rust from "highlight.js/lib/languages/rust";
import sql from "highlight.js/lib/languages/sql";
import typescript from "highlight.js/lib/languages/typescript";
import xml from "highlight.js/lib/languages/xml";
import yaml from "highlight.js/lib/languages/yaml";

for (const [name, grammar] of Object.entries({
  bash, c, cpp, csharp, css, diff, go, java, javascript, json, kotlin, markdown,
  powershell, python, rust, sql, typescript, xml, yaml,
})) hljs.registerLanguage(name, grammar);
hljs.registerAliases(["shell", "zsh"], { languageName: "bash" });
hljs.registerAliases(["jsx"], { languageName: "javascript" });
hljs.registerAliases(["tsx"], { languageName: "typescript" });

const md = new MarkdownIt({ html: false, breaks: true });
const { escapeHtml } = md.utils;
const originalValidateLink = md.validateLink;

const maxFormulaLength = 4_096;
const maxHighlightLength = 24_000;
const maxLanguageLength = 48;
const maxCacheableSourceLength = 200_000;
const renderCacheLimit = 200;
const highlightCacheLimit = 200;
const mathCacheLimit = 200;

function createLruCache(limit) {
  const entries = new Map();
  return {
    get(key) {
      if (!entries.has(key)) return undefined;
      const value = entries.get(key);
      entries.delete(key);
      entries.set(key, value);
      return value;
    },
    set(key, value) {
      if (entries.has(key)) entries.delete(key);
      entries.set(key, value);
      while (entries.size > limit) {
        entries.delete(entries.keys().next().value);
      }
    },
    delete(key) {
      entries.delete(key);
    },
    clear() {
      entries.clear();
    },
    get size() {
      return entries.size;
    },
  };
}

const renderCache = createLruCache(renderCacheLimit);
const highlightCache = createLruCache(highlightCacheLimit);
const mathCache = createLruCache(mathCacheLimit);
// Only the latest text per (itemId, image callback) is cached. Streaming appends
// replace that entry instead of filling the LRU with obsolete prefixes that
// would evict immutable history messages.
const latestScopeKeys = new Map();
const imageCallbackIds = new WeakMap();
let nextImageCallbackId = 1;
let renderCacheHits = 0;
let renderCacheMisses = 0;

function imageCallbackKey(image) {
  if (typeof image !== "function") return "0";
  let id = imageCallbackIds.get(image);
  if (!id) {
    id = String(nextImageCallbackId++);
    imageCallbackIds.set(image, id);
  }
  return id;
}

// Attribute values are always double-quoted and escape all five HTML metacharacters.
function escapeAttribute(value) {
  return escapeHtml(String(value)).replace(/'/g, "&#39;");
}

function safeExternalHref(rawHref) {
  if (typeof rawHref !== "string" || rawHref.length === 0 || rawHref.length > 16_384) return "";
  // Match WHATWG URL preprocessing (drop tab/LF/CR anywhere, trim C0/space edges),
  // then only accept explicit http:, https: or mailto: schemes with clean characters.
  const cleaned = rawHref
    .replace(/[\t\n\r]/g, "")
    .replace(/^[\u0000-\u0020]+|[\u0000-\u0020]+$/g, "");
  if (!cleaned || /[\u0000-\u001f\u007f"<>\\]/.test(cleaned)) return "";
  const match = /^([a-z][a-z0-9+.-]*):/i.exec(cleaned);
  if (!match) return "";
  const scheme = match[1].toLowerCase();
  if (scheme === "http" || scheme === "https") {
    return /^https?:\/\/[^/?#\s]+/i.test(cleaned) ? cleaned : "";
  }
  if (scheme === "mailto") {
    const target = cleaned.slice(match[0].length);
    if (!target || target.startsWith("//") || /\s/.test(target)) return "";
    return cleaned;
  }
  return "";
}

// Permit Markdown to tokenize local image paths. The image callback checks the
// source using the app's existing allowlist, and non-web links render inert <a> labels.
md.validateLink = (url) => originalValidateLink(url) || /^(?:file:|data:image\/webp;base64,)/i.test(url);
md.renderer.rules.link_open = (tokens, index) => {
  const href = safeExternalHref(tokens[index].attrGet("href") || "");
  if (!href) return "<a>";
  if (/^mailto:/i.test(href)) {
    return `<a href="${escapeAttribute(href)}" rel="noopener noreferrer">`;
  }
  return `<a href="${escapeAttribute(href)}" target="_blank" rel="noopener noreferrer">`;
};

md.renderer.rules.image = (tokens, index, options, env, renderer) => {
  const token = tokens[index];
  const alt = renderer.renderInlineAsText(token.children, options, env);
  if (typeof env?.image === "function") {
    try {
      const custom = env.image(token.attrGet("src") || "", alt, env.itemId);
      if (custom) return String(custom);
    } catch {
      // Fall back to escaped alt text when a preview callback fails.
    }
  }
  return escapeHtml(alt || "图片");
};

function escaped(source, end) {
  let start = end;
  while (start > 0 && source.charCodeAt(start - 1) === 92) start--;
  return (end - start) % 2 !== 0;
}

// Inline rules are applied by the Markdown parser, not to rendered HTML, so
// code spans, fenced code and resolved link destinations are never rewritten.
md.inline.ruler.before("escape", "chat_math_inline", (state, silent) => {
  const { src, pos, posMax } = state;
  const dollar = src[pos] === "$";
  if (dollar
    ? src[pos - 1] === "$" || /[\s$]/.test(src[pos + 1] || " ")
    : !src.startsWith("\\(", pos)) {
    return false;
  }
  const opening = dollar ? "$" : "\\(";
  const closing = dollar ? "$" : "\\)";
  const start = pos + opening.length;
  const limit = Math.min(posMax, start + maxFormulaLength + closing.length);
  for (let end = start; end <= limit - closing.length && src[end] !== "\n"; end++) {
    // An unescaped new \( before \) means the current \( is unclosed; stopping here
    // bounds total lookahead across all openers to O(n) instead of O(n * maxLen).
    if (!dollar && end > start && src.startsWith(opening, end) && !escaped(src, end)) break;
    if (!src.startsWith(closing, end) || escaped(src, end)) continue;
    if (end === start || (dollar && (src[end - 1] === "$" || /\s/.test(src[end - 1]) || /[\d$]/.test(src[end + 1] || "")))) break;
    const content = src.slice(start, end).trim();
    if (!content) return false;
    if (!silent) {
      const token = state.push("chat_math_inline", "math", 0);
      token.content = content;
      token.markup = src.slice(pos, end + closing.length);
    }
    state.pos = end + closing.length;
    return true;
  }
  // Preserve incomplete TeX delimiters instead of treating the backslash as
  // Markdown punctuation escaping while the next part of a reply is streaming.
  if (!dollar && !silent) {
    state.pending += opening;
    state.pos = start;
    return true;
  }
  return false;
});

md.block.ruler.before("paragraph", "chat_math_block", (state, startLine, endLine, silent) => {
  const lineText = (line) => state.src.slice(state.bMarks[line] + state.tShift[line], state.eMarks[line]);
  let line = lineText(startLine);
  if (!line.startsWith("$$") && !line.startsWith("\\[")) return false;
  const opening = line.slice(0, 2);
  if (line.startsWith("$$$")) return false;
  const closing = opening === "$$" ? "$$" : "\\]";
  const pieces = [];
  let size = 0;
  line = line.slice(2);
  for (let n = startLine; n < endLine; n++) {
    if (n > startLine) {
      if (state.sCount[n] < state.blkIndent) break;
      line = lineText(n);
      if (/^(?:```|~~~)/.test(line)) break;
    }
    size += line.length + 1;
    if (size > maxFormulaLength) break;
    const trimmed = line.trimEnd();
    // A following line that opens new math (rather than being a lone closing
    // delimiter) starts its own block; keeps silent paragraph-termination probes
    // O(n) and never swallows later formulas into an unclosed math-source block.
    if (n > startLine && trimmed !== closing && line.startsWith(opening)) break;
    const end = trimmed.length - closing.length;
    if (end >= 0 && trimmed.endsWith(closing) && !escaped(trimmed, end)) {
      const content = [...pieces, trimmed.slice(0, end)].join("\n").trim();
      if (!content) return false;
      if (!silent) {
        const token = state.push("chat_math_block", "math", 0);
        token.block = true;
        token.content = content;
        token.markup = `${opening}${pieces.length ? `${pieces.join("\n")}\n` : ""}${trimmed}`;
        token.map = [startLine, n + 1];
        state.line = n + 1;
      }
      return true;
    }
    pieces.push(line);
  }
  return false;
}, { alt: ["paragraph", "reference", "blockquote", "list"] });

function renderMath(token, display) {
  const cacheKey = (display ? "B\u0000" : "I\u0000") + token.content;
  const cached = mathCache.get(cacheKey);
  if (cached !== undefined) return cached;
  let html;
  try {
    // Native MathML works under the chat's strict CSP, with no injected style
    // attributes, additional fonts, runtime CDN requests, or trusted TeX.
    const math = katex.renderToString(token.content, {
      output: "mathml", displayMode: display, trust: false, strict: "ignore", maxExpand: 100, maxSize: 20,
    });
    html = display
      ? `<div class="math-block" tabindex="0" role="region" aria-label="公式"><div>${math}</div></div>\n`
      : `<span class="math-inline">${math}</span>`;
  } catch {
    html = display
      ? `<div class="math-block math-source">${escapeHtml(token.markup)}</div>\n`
      : `<span class="math-source">${escapeHtml(token.markup)}</span>`;
  }
  mathCache.set(cacheKey, html);
  return html;
}
md.renderer.rules.chat_math_inline = (tokens, index) => renderMath(tokens[index], false);
md.renderer.rules.chat_math_block = (tokens, index) => renderMath(tokens[index], true);

const copyIcon = '<svg viewBox="0 0 24 24" aria-hidden="true"><rect x="8" y="8" width="12" height="12" rx="2"/><path d="M16 8V6a2 2 0 0 0-2-2H6a2 2 0 0 0-2 2v8a2 2 0 0 0 2 2h2"/></svg>';
function highlightCode(content, language) {
  if (!language || content.length > maxHighlightLength) return escapeHtml(content);
  const key = language.toLowerCase() + "\u0000" + content;
  const cached = highlightCache.get(key);
  if (cached !== undefined) return cached;
  let body = escapeHtml(content);
  if (hljs.getLanguage(language)) {
    try {
      body = hljs.highlight(content, { language, ignoreIllegals: true }).value || body;
    } catch {
      body = escapeHtml(content);
    }
  }
  highlightCache.set(key, body);
  return body;
}

function renderCode(tokens, index, _options, env) {
  const token = tokens[index];
  const content = String(token.content || "");
  const language = String(token.info || "").trim().split(/\s+/, 1)[0].slice(0, maxLanguageLength);
  const id = escapeAttribute(`code:${env?.itemId ?? ""}:${index}`);
  const body = highlightCode(content, language);
  // Slug is restricted to a safe attribute charset; visible label keeps original text.
  const langSlug = language.toLowerCase().replace(/[^a-z0-9+#._-]/g, "").slice(0, 32) || "text";
  return `<div class="code-block" data-lang="${langSlug}"><div class="code-header"><span class="code-language">${escapeHtml(language || "纯文本")}</span><button type="button" class="code-copy" data-copy-code data-focus-id="${id}" aria-label="复制代码">${copyIcon}复制</button></div><pre tabindex="0" data-focus-id="${id}:body" aria-label="代码内容"><code>${body}</code></pre></div>\n`;
}
md.renderer.rules.fence = md.renderer.rules.code_block = renderCode;

md.renderer.rules.table_open = () => '<div class="table-scroll" tabindex="0" role="region" aria-label="表格"><table>\n';
md.renderer.rules.table_close = () => "</table></div>\n";
for (const tag of ["th", "td"]) {
  md.renderer.rules[`${tag}_open`] = (tokens, index) => {
    const align = /^text-align:(left|center|right)(?:;)?$/.exec(tokens[index].attrGet("style") || "")?.[1];
    return `<${tag}${align ? ` class="align-${align}"` : ""}>`;
  };
}

export function renderChatMarkdown(text, itemId = "", image) {
  const source = String(text);
  const imageKey = imageCallbackKey(image);
  const scopeId = String(itemId ?? "");
  const scopeKey = `${imageKey}:${scopeId.length}:${scopeId}`;
  const cacheKey = `${scopeKey}\u0000${source}`;
  const cacheable = source.length <= maxCacheableSourceLength;
  if (cacheable) {
    const cached = renderCache.get(cacheKey);
    if (cached !== undefined) {
      renderCacheHits += 1;
      return cached;
    }
    renderCacheMisses += 1;
  }
  const html = md.render(source, { itemId, image: typeof image === "function" ? image : undefined });
  if (cacheable) {
    if (scopeId !== "") {
      const previousKey = latestScopeKeys.get(scopeKey);
      if (previousKey && previousKey !== cacheKey) renderCache.delete(previousKey);
      latestScopeKeys.delete(scopeKey);
      latestScopeKeys.set(scopeKey, cacheKey);
      while (latestScopeKeys.size > renderCacheLimit) {
        latestScopeKeys.delete(latestScopeKeys.keys().next().value);
      }
    }
    renderCache.set(cacheKey, html);
  }
  return html;
}

export function clearChatMarkdownCaches() {
  renderCache.clear();
  highlightCache.clear();
  mathCache.clear();
  latestScopeKeys.clear();
  renderCacheHits = 0;
  renderCacheMisses = 0;
}

export function getChatMarkdownCacheStats() {
  return {
    renderSize: renderCache.size,
    renderLimit: renderCacheLimit,
    renderHits: renderCacheHits,
    renderMisses: renderCacheMisses,
    highlightSize: highlightCache.size,
    highlightLimit: highlightCacheLimit,
    mathSize: mathCache.size,
    mathLimit: mathCacheLimit,
  };
}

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
// Permit Markdown to tokenize local image paths. The image callback checks the
// source using the app's existing allowlist, and ordinary links stay HTTP(S).
md.validateLink = (url) => originalValidateLink(url) || /^(?:file:|data:image\/webp;base64,)/i.test(url);
md.renderer.rules.link_open = (tokens, index) => {
  const href = tokens[index].attrGet("href") || "";
  return /^https?:\/\//i.test(href)
    ? `<a href="${escapeHtml(href)}" target="_blank" rel="noopener noreferrer">`
    : "<a>";
};
md.renderer.rules.image = (tokens, index, options, env, renderer) => {
  const token = tokens[index];
  const alt = renderer.renderInlineAsText(token.children, options, env);
  return env.image?.(token.attrGet("src"), alt, env.itemId) || escapeHtml(alt || "图片");
};

const maxFormulaLength = 4_096;
function escaped(source, end) {
  let start = end;
  while (start > 0 && source[start - 1] === "\\") start--;
  return (end - start) % 2 !== 0;
}

// Inline rules are applied by the Markdown parser, not to rendered HTML, so
// code spans, fenced code and resolved link destinations are never rewritten.
md.inline.ruler.before("escape", "chat_math_inline", (state, silent) => {
  const { src, pos, posMax } = state;
  const dollar = src[pos] === "$";
  if (dollar ? src[pos - 1] === "$" || /[\s$]/.test(src[pos + 1] || " ") : !src.startsWith("\\(", pos)) {
    return false;
  }
  const opening = dollar ? "$" : "\\(";
  const closing = dollar ? "$" : "\\)";
  const start = pos + opening.length;
  const limit = Math.min(posMax, start + maxFormulaLength + closing.length);
  for (let end = start; end <= limit - closing.length && src[end] !== "\n"; end++) {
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
  try {
    // Native MathML works under the chat's strict CSP, with no injected style
    // attributes, additional fonts, runtime CDN requests, or trusted TeX.
    const math = katex.renderToString(token.content, {
      output: "mathml", displayMode: display, trust: false, strict: "ignore", maxExpand: 100, maxSize: 20,
    });
    return display ? `<div class="math-block" tabindex="0" role="region" aria-label="公式"><div>${math}</div></div>\n`
      : `<span class="math-inline">${math}</span>`;
  } catch {
    return display ? `<div class="math-block math-source">${escapeHtml(token.markup)}</div>\n`
      : `<span class="math-source">${escapeHtml(token.markup)}</span>`;
  }
}
md.renderer.rules.chat_math_inline = (tokens, index) => renderMath(tokens[index], false);
md.renderer.rules.chat_math_block = (tokens, index) => renderMath(tokens[index], true);

const copyIcon = '<svg viewBox="0 0 24 24" aria-hidden="true"><rect x="8" y="8" width="12" height="12" rx="2"/><path d="M16 8V6a2 2 0 0 0-2-2H6a2 2 0 0 0-2 2v8a2 2 0 0 0 2 2h2"/></svg>';
function renderCode(tokens, index, _options, env) {
  const token = tokens[index];
  const language = token.info.trim().split(/\s+/, 1)[0].slice(0, 48);
  const id = escapeHtml(`code:${env.itemId}:${index}`);
  let body = escapeHtml(token.content);
  if (language && token.content.length <= 24_000 && hljs.getLanguage(language)) {
    body = hljs.highlight(token.content, { language, ignoreIllegals: true }).value;
  }
  return `<div class="code-block"><div class="code-header"><span class="code-language">${escapeHtml(language || "纯文本")}</span><button type="button" class="code-copy" data-copy-code data-focus-id="${id}" aria-label="复制代码">${copyIcon}复制</button></div><pre tabindex="0" data-focus-id="${id}:body" aria-label="代码内容"><code>${body}</code></pre></div>\n`;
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
  return md.render(String(text), { itemId, image });
}

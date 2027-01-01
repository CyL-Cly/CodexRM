import assert from "node:assert/strict";
import { performance } from "node:perf_hooks";
import test from "node:test";
import {
  renderChatMarkdown as render,
  clearChatMarkdownCaches,
  getChatMarkdownCacheStats,
} from "./chat-markdown.js";

const lines = (...source) => source.join("\n");

test("renders both inline and display TeX styles as MathML", () => {
  const html = render(lines(
    String.raw`Euler: $e^{i\pi}+1=0$ and \(\frac{1}{2}\).`,
    "", "$$", String.raw`\begin{aligned} a &= \sqrt{2} \\ b &= 3 \end{aligned}`, "$$",
    String.raw`\[\sum_{n=1}^{5}n\]`, "$$x^2$$",
  ));
  assert.equal((html.match(/class="math-inline"/g) || []).length, 2);
  assert.equal((html.match(/display="block"/g) || []).length, 3);
  assert.match(html, /<mfrac>/);
  assert.match(html, /<mtable\b/);
  assert.match(html, /<munderover>/);
  assert.doesNotMatch(html, /\sstyle=/);
});

test("currency, unfinished math and code stay readable", () => {
  const html = render(lines(
    "Prices: $20 and $30. Compare $x$.",
    "`$no_math$` and `$5`", "",
    "~~~text", String.raw`$x$ \(y\)`, "~~~", "",
    String.raw`Not yet: \(x^2`,
  ));
  assert.equal((html.match(/<math /g) || []).length, 1);
  assert.match(html, /Prices: \$20 and \$30\./);
  assert.match(html, /<code>\$no_math\$<\/code>/);
  assert.match(html, /\$x\$ \\\(y\\\)/);
  assert.match(html, /Not yet: \\\(x\^2/);
  const failed = render(String.raw`$\notARealCommand < x$`);
  assert.match(failed, /class="math-source">\$\\notARealCommand &lt; x\$/);
});

test("Markdown handles nested lists, headings, quotes, inline styles and tables without inline CSS", () => {
  const html = render(lines(
    "#### Heading", "", "1. Parent", "   - **bold** / *em* / ~~old~~", "", "> Quote", "", "---", "",
    "| name | value |", "| --- | ---: |", "| `item` | $x$ |",
  ));
  assert.match(html, /<h4>Heading<\/h4>/);
  assert.match(html, /<ol>\s*<li>Parent\s*<ul>/);
  assert.match(html, /<strong>bold<\/strong> \/ <em>em<\/em> \/ <s>old<\/s>/);
  assert.match(html, /<blockquote>\s*<p>Quote<\/p>\s*<\/blockquote>/);
  assert.match(html, /<hr>/);
  assert.match(html, /class="table-scroll".*?<table>/);
  assert.match(html, /<th class="align-right">value<\/th>/);
  assert.match(html, /<td><code>item<\/code><\/td>/);
  assert.doesNotMatch(html, /\sstyle=/);
});

test("streaming fences get a language label, copy control and safe highlighting; unknown languages still render", () => {
  const open = '```ts\nconst x = "<tag>";\n';
  const partial = render(open, 'turn"1');
  assert.match(partial, /class="code-language">ts<\/span>/);
  assert.match(partial, /data-copy-code data-focus-id="code:turn&quot;1:0"/);
  assert.match(partial, /<span class="hljs-keyword">const<\/span>/);
  assert.match(partial, /&lt;tag&gt;/);
  assert.equal(render(`${open}\x60\x60\x60`, 'turn"1'), partial);
  assert.match(render("~~~<unknown>\n  A\t<>\n~~~"), /<code>  A\t&lt;&gt;\n<\/code>/);
  assert.match(render("~~~<unknown>\ntext\n~~~"), /code-language">&lt;unknown&gt;</);
  assert.doesNotMatch(render(`~~~js\nconst x = "${"a".repeat(25_000)}"\n~~~`), /hljs-/);
});

test("line counts and long-block controls follow source lines without changing copy text", () => {
  for (const count of [0, 1, 2, 23, 24, 25]) {
    const code = Array.from({ length: count }, (_, i) => `const row${i} = "<&>";\n`).join("");
    const source = "~~~js\n" + code;
    const html = render(source, 'stream"1');
    assert.equal(render(source + "~~~", 'stream"1'), html);
    assert.equal(html.includes('class="code-lines"'), count >= 2);
    if (count >= 2) assert.ok(html.includes(`class="code-lines">${count} 行</span>`));
    assert.match(html, /data-toggle-wrap data-focus-id="code:stream&quot;1:0:wrap" aria-pressed="false">换行/);
    assert.equal(html.includes('class="code-block is-collapsed"'), count >= 24);
    assert.equal(html.includes("data-toggle-code-expand"), count >= 24);
    if (count >= 24) {
      assert.ok(html.includes(`data-toggle-code-expand="${count}" data-focus-id="code:stream&quot;1:0:expand" aria-expanded="false">展开全部 ${count} 行`));
    }
    assert.match(html, /data-copy-code data-focus-id="code:stream&quot;1:0"/);
    const inner = /<pre[^>]*><code>([\s\S]*?)<\/code><\/pre>/.exec(html)[1];
    assert.equal(decodeEntities(inner.replace(/<[^>]+>/g, "")), code);
  }
  assert.match(render("~~~\r\na\r\n\r\nb"), /class="code-lines">3 行/);
  assert.match(render("    one\n    two\n"), /class="code-lines">2 行/);
  assert.match(render("~~~\n" + "x\n".repeat(23) + "last"), /展开全部 24 行/);
});

test("arbitrary HTML, non-web links and TeX resource commands do not become active HTML", () => {
  const html = render(lines(
    "<b>inline</b><video>", "", "[web](https://example.com/?a=1&b=2)",
    "[local](file:///C:/notes.md) [relative](/private)", "", "![](https://example.com/pixel.png)",
    String.raw`$\href{https://example.com/hidden}{X}$`,
  ));
  assert.match(html, /&lt;b&gt;inline&lt;\/b&gt;&lt;video&gt;/);
  assert.match(html, /<a href="https:\/\/example.com\/\?a=1&amp;b=2" target="_blank" rel="noopener noreferrer">web<\/a>/);
  assert.match(html, /<a>local<\/a> <a>relative<\/a>/);
  assert.equal((html.match(/ href=/g) || []).length, 1);
  assert.doesNotMatch(html, /<img\b|<video>/);
});

test("images use the app's preview callback rather than emitting a source by default", () => {
  const seen = [];
  const html = render('![**Plot**](file:///C:/work/chart.png "Preview")', "item", (...args) => {
    seen.push(args);
    return '<img alt="plot" data-history-image="fixture">';
  });
  assert.deepEqual(seen, [["file:///C:/work/chart.png", "Plot", "item"]]);
  assert.match(html, /data-history-image="fixture"/);
});

function decodeEntities(text) {
  return text
    .replace(/&#x([0-9a-f]+);/gi, (_, hex) => String.fromCodePoint(Number.parseInt(hex, 16)))
    .replace(/&#(\d+);/g, (_, dec) => String.fromCodePoint(Number(dec)))
    .replace(/&quot;/g, '"')
    .replace(/&#39;/g, "'")
    .replace(/&lt;/g, "<")
    .replace(/&gt;/g, ">")
    .replace(/&amp;/g, "&");
}

function openTags(html, tagName) {
  return html.match(new RegExp(`<${tagName}\\b[^>]*>`, "g")) || [];
}

function attributeNames(tag) {
  // Remove full double-quoted attribute values; what remains are tag/attribute names.
  return tag
    .replace(/^<\S+/, "")
    .replace(/="[^"]*"/g, "")
    .replace(/\/?>$/, "")
    .trim()
    .split(/\s+/)
    .filter(Boolean);
}

function sampleMessage(i) {
  return lines(
    `### 模块 ${i} 分析`,
    "",
    `参见 [文档](https://example.com/docs/${i}?a=1&b=2)，复杂度 $O(n^{2})$ 与 \\(\\alpha + \\beta\\)。`,
    "",
    "- 父项",
    "  - 子项 **加粗** 与 \\| 转义",
    "",
    "| 列A | 列B |",
    "| --- | ---: |",
    `| v${i} | ${i * 2} |`,
    "",
    "```ts",
    `export const value${i}: number = ${i};`,
    `console.log("module ${i}");`,
    "```",
    "",
    "$$",
    String.raw`\sum_{k=1}^{n} k = \frac{n(n+1)}{2}`,
    "$$",
  );
}

test("render cache hits on immutable messages and returns byte-identical HTML", () => {
  clearChatMarkdownCaches();
  const texts = Array.from({ length: 40 }, (_, i) => sampleMessage(i));
  const first = texts.map((text, i) => render(text, `cache-a-${i}`));
  const afterCold = getChatMarkdownCacheStats();
  assert.equal(afterCold.renderHits, 0);
  assert.equal(afterCold.renderMisses, 40);
  assert.equal(afterCold.renderSize, 40);

  const second = texts.map((text, i) => render(text, `cache-a-${i}`));
  assert.deepEqual(second, first);
  const afterWarm = getChatMarkdownCacheStats();
  assert.equal(afterWarm.renderHits, 40);
  assert.equal(afterWarm.renderMisses, 40);
  assert.equal(afterWarm.renderSize, 40);
});

test("render cache is LRU-bounded at 200 entries and evicts least-recently-used keys", () => {
  clearChatMarkdownCaches();
  for (let i = 0; i < 200; i++) render(`plain message number ${i}`, "");
  assert.equal(getChatMarkdownCacheStats().renderSize, 200);
  assert.equal(getChatMarkdownCacheStats().renderLimit, 200);

  // Refresh entry 10 so it becomes most-recently-used, then push a new entry to evict entry 0.
  render("plain message number 10", "");
  render("plain message number 200", "");
  const stats = getChatMarkdownCacheStats();
  assert.equal(stats.renderSize, 200);
  assert.equal(stats.renderLimit, 200);

  const missesBefore = stats.renderMisses;
  render("plain message number 10", "");
  assert.equal(getChatMarkdownCacheStats().renderMisses, missesBefore, "recently used entry stays cached");
  render("plain message number 0", "");
  assert.equal(getChatMarkdownCacheStats().renderMisses, missesBefore + 1, "LRU entry 0 was evicted");
  assert.equal(getChatMarkdownCacheStats().renderSize, 200);

  // Distinct itemIds also stay capped at 200.
  for (let i = 0; i < 250; i++) render(sampleMessage(i % 5), `unique-item-${i}`);
  assert.equal(getChatMarkdownCacheStats().renderSize, 200);
});

test("render cache isolates itemId, image callback options and skips oversized inputs", () => {
  clearChatMarkdownCaches();
  const mdText = lines('![plot](file:///C:/work/p.png)', "", "```ts", "const x = 1;", "```");
  const a = render(mdText, "item-alpha");
  const b = render(mdText, "item-beta");
  assert.notEqual(a, b, "different itemIds must not collide in cache");
  assert.ok(a.includes('data-focus-id="code:item-alpha:'), "item-alpha focus id");
  assert.ok(b.includes('data-focus-id="code:item-beta:'), "item-beta focus id");

  clearChatMarkdownCaches();
  const plainDefault = render('![plot](file:///C:/work/p.png)', "img-item");
  const cbA = (src, alt, id) => `<img data-cb="A" data-src="${src}" data-alt="${alt}" data-id="${id}">`;
  const cbB = () => '<img data-cb="B">';
  const withA = render('![plot](file:///C:/work/p.png)', "img-item", cbA);
  const withB = render('![plot](file:///C:/work/p.png)', "img-item", cbB);
  const againA = render('![plot](file:///C:/work/p.png)', "img-item", cbA);
  const againPlain = render('![plot](file:///C:/work/p.png)', "img-item");
  assert.match(withA, /data-cb="A"/);
  assert.match(withB, /data-cb="B"/);
  assert.equal(plainDefault, "<p>plot</p>\n");
  assert.equal(againPlain, plainDefault);
  assert.equal(againA, withA);
  const stats = getChatMarkdownCacheStats();
  assert.ok(stats.renderHits >= 2, "same callback re-render hits cache; distinct callbacks stay separate");

  const fallback = render('![plot](file:///C:/work/p.png)', "err-item", () => { throw new Error("preview failed"); });
  assert.equal(fallback, "<p>plot</p>\n", "failing image callback falls back to escaped alt text");

  clearChatMarkdownCaches();
  const huge = "段落 text ".repeat(30_000);
  assert.ok(huge.length > 200_000);
  render(huge, "huge-item");
  render(huge, "huge-item");
  assert.equal(getChatMarkdownCacheStats().renderSize, 0, "huge inputs do not inflate the render cache");
});

test("append-only streaming replaces superseded prefixes without evicting history messages", () => {
  clearChatMarkdownCaches();
  const history = Array.from({ length: 50 }, (_, i) => sampleMessage(i));
  for (let i = 0; i < history.length; i++) render(history[i], `history-${i}`);
  assert.equal(getChatMarkdownCacheStats().renderSize, 50);

  const fragments = [];
  for (let step = 0; step < 500; step++) {
    if (step % 7 === 0) fragments.push(`\n\n\`\`\`ts\nconst chunk${step} = ${step};\n`);
    else if (step % 7 === 1) fragments.push("\n```\n\n");
    else if (step % 7 === 2) fragments.push(`公式 $x_${step}$ 与 [链接](https://example.com/${step}) `);
    else if (step % 7 === 3) fragments.push("| a | b |\n| - | - |\n");
    else fragments.push(`token-${step} `);
    render(fragments.join(""), "live-streaming-item");
    assert.ok(getChatMarkdownCacheStats().renderSize <= 51, `cache stays flat during streaming at step ${step}`);
  }

  const hitsBefore = getChatMarkdownCacheStats().renderHits;
  for (let i = 0; i < history.length; i++) {
    assert.equal(render(history[i], `history-${i}`), render(history[i], `history-${i}`));
  }
  assert.ok(getChatMarkdownCacheStats().renderHits >= hitsBefore + 50, "history items still hit after 500 streaming frames");
});

test("XSS payloads, entity-encoded and mixed-case unsafe schemes never become active links or HTML", () => {
  const unsafeLinks = [
    "[x](javascript:alert(1))",
    "[x](JaVaScRiPt:alert(1))",
    "[x](<  javascript:alert(1)  >)",
    "[x](<\tjavascript:alert(1)>)",
    "[x](<\u0001javascript:alert(1)>)",
    "[x](java\tscript:alert(1))",
    "[x](%6a%61%76%61%73%63%72%69%70%74:alert(1))",
    "[x](&#106;avascript:alert(1))",
    "[x](&#x6a;avascript:alert(1))",
    "[x](vbscript:msgbox(1))",
    "[x](VBScript:msgbox(1))",
    "[x](data:text/html;base64,PHNjcmlwdD5hbGVydCgxKTwvc2NyaXB0Pg==)",
    "[x](data:image/svg+xml;base64,PHN2ZyBvbmxvYWQ9YWxlcnQoMSk+)",
    "[x](blob:https://example.com/550e8400-e29b-41d4-a716-446655440000)",
    "[x](file:///C:/Windows/System32/drivers/etc/hosts)",
    "[x][ref]\n\n[ref]: javascript:alert(1)",
    "<javascript:alert(1)>",
  ];
  const rawHtml = [
    "<script>alert(1)</script>",
    '<img src="x" onerror="alert(1)">',
    '<a href="javascript:alert(1)" target="_blank">raw</a>',
    '<div style="background:url(javascript:alert(1))" onclick="alert(1)">click</div>',
    String.raw`$\href{javascript:alert(1)}{evil}$`,
  ];
  const html = render([...unsafeLinks, ...rawHtml].join("\n\n"), 'x" onload="alert(1)');

  assert.doesNotMatch(html, /<(?:script|iframe|video|object|embed)\b/i);
  assert.doesNotMatch(html, /<img\b/i, "raw HTML images are never emitted");

  for (const tag of openTags(html, "a")) {
    const names = attributeNames(tag).sort();
    const rawHref = /href="([^"]*)"/.exec(tag)?.[1];
    if (!rawHref) {
      assert.deepEqual(names, [], "inert <a> labels carry no href or extra attributes");
      continue;
    }
    const href = decodeEntities(rawHref);
    assert.ok(
      JSON.stringify(names) === JSON.stringify(["href", "rel"]) || JSON.stringify(names) === JSON.stringify(["href", "rel", "target"]),
      `only allowlisted attributes on link: ${names.join(",")}`,
    );
    assert.match(tag, /rel="noopener noreferrer"/);
    assert.match(href, /^(?:https?:\/\/|mailto:)/i);
    assert.doesNotMatch(href, /[\u0000-\u0020"<>]/);
    assert.doesNotMatch(href, /(?:javascript|vbscript|data)\s*:/i);
    if (href.toLowerCase().startsWith("mailto:")) assert.doesNotMatch(tag, /\starget=/);
  }

  // Escaped raw HTML must remain escaped text, never active markup.
  assert.ok(html.includes("&lt;script&gt;alert(1)&lt;/script&gt;"));
  assert.ok(html.includes("&lt;a href=&quot;javascript:alert(1)&quot;"));
  for (const tag of html.match(/<[a-z][^>]*>/gi) || []) {
    assert.ok(!attributeNames(tag).some((name) => /^on\w*$/i.test(name) || name.toLowerCase() === "style"), `no inline handlers or CSS in ${tag}`);
  }
});

test("http(s) links carry noopener noreferrer, mailto uses safe href, and non-web links stay inert", () => {
  const html = render(lines(
    "[web](https://example.com/a?x=1&y=2) [plain-http](http://example.com/)",
    "[mail](mailto:user@example.com) <mailto:second@example.com>",
    "[file](file:///tmp/x) [rel](/relative/path) [bad](javascript:alert(1)) [empty-mail](mailto:)",
  ));
  assert.match(html, /<a href="https:\/\/example.com\/a\?x=1&amp;y=2" target="_blank" rel="noopener noreferrer">web<\/a>/);
  assert.match(html, /<a href="http:\/\/example.com\/" target="_blank" rel="noopener noreferrer">plain-http<\/a>/);
  assert.match(html, /<a href="mailto:user@example.com" rel="noopener noreferrer">mail<\/a>/);
  assert.match(html, /<a href="mailto:second@example.com" rel="noopener noreferrer">mailto:second@example.com<\/a>/);
  assert.ok(html.includes("<a>file</a> <a>rel</a> [bad](javascript:alert(1)) <a>empty-mail</a>"));
  assert.equal((html.match(/target="_blank"/g) || []).length, 2, "mailto and inert links do not open tabs");
});

test("attribute contexts escape every quote and code blocks expose clean data-lang metadata", () => {
  const trickyId = `id"' onfocus='alert(1)' onmouseover="evil()<tag>&`;
  const html = render('```JS extra="stuff"\nconst a = "<b>";\n```', trickyId);
  for (const tag of html.match(/<[a-z][^>]*>/gi) || []) {
    const names = attributeNames(tag);
    assert.ok(!names.some((n) => /^on/i.test(n)), `no event handler attributes: ${tag}`);
  }
  assert.match(html, /<div class="code-block" data-lang="js">/);
  assert.match(html, /<span class="code-language">JS<\/span>/);
  assert.match(html, /<pre tabindex="0" data-focus-id="[^"]+" aria-label="代码内容"><code>/, "<code> has no attributes so copy selectors stay intact");

  const plain = render('```\n<script>alert("x")</script>\n```');
  assert.match(plain, /data-lang="text"/);
  assert.match(plain, /<span class="code-language">纯文本<\/span>/);
  assert.match(plain, /<code>&lt;script&gt;alert\(&quot;x&quot;\)&lt;\/script&gt;\n<\/code>/);

  const unknown = render("~~~<script>\ntext\n~~~");
  assert.match(unknown, /data-lang="script"/);
  assert.match(unknown, /<span class="code-language">&lt;script&gt;<\/span>/);
  assert.doesNotMatch(unknown, /<script>/);

  const cpp = render("```C++\n#include <vector>\nint main() { return 0; }\n```");
  assert.match(cpp, /data-lang="c\+\+"/);
  assert.match(cpp, /hljs-/);

  const indented = render("    const indented = 1;\n");
  assert.match(indented, /<div class="code-block" data-lang="text">/);
  assert.match(indented, /data-copy-code/);
});

test("code-fence, table and streaming-unclosed-fence edge cases keep DOM and copy contracts", () => {
  const open = '```ts\nconst template = `a|b`;\nconst s = "<tag>";\n';
  assert.equal(render(open, "same-item"), render(`${open}\`\`\``, "same-item"), "unclosed and closed fence HTML match");
  const openHtml = render(open, "same-item");
  assert.equal(openTags(openHtml, "div").filter((t) => t.includes('class="code-block"')).length, 1);
  assert.ok(openHtml.includes('data-lang="ts"'));
  // Copy contract used by app.js: textContent of `.code-block pre > code`.
  const codeInner = /<pre[^>]*><code>([\s\S]*?)<\/code><\/pre>/.exec(openHtml)?.[1];
  assert.ok(codeInner);
  assert.equal(decodeEntities(codeInner.replace(/<[^>]+>/g, "")), 'const template = `a|b`;\nconst s = "<tag>";\n');

  const shortClose = render('~~~js\nlet s = "~~~~";\n~~');
  assert.equal(openTags(shortClose, "div").filter((t) => t.includes('class="code-block"')).length, 1);

  const fenceInTableCode = lines(
    "| 名称 | 表达式 | 对齐 |",
    "| --- | --- | ---: |",
    "| `a\\|b` | $x_1 + y_2$ | [link](https://example.com/?a=1&b=2) |",
  );
  const tableHtml = render(fenceInTableCode, "table-edge");
  assert.match(tableHtml, /<td><code>a\|b<\/code><\/td>/);
  assert.match(tableHtml, /<td class="align-right">.*<\/td>/);
  assert.equal(openTags(tableHtml, "td").length, 3, "escaped pipe inside cell does not create extra columns");
  assert.doesNotMatch(tableHtml, /\sstyle=/);

  const bigTable = lines(
    "| c1 | c2 | c3 | c4 |",
    "| --- | --- | ---: | :---: |",
    ...Array.from({ length: 300 }, (_, r) => `| r${r} \\| esc | \`code${r}\` | ${r} | $x^2$ |`),
  );
  const bigTableHtml = render(bigTable, "big-table");
  assert.equal(openTags(bigTableHtml, "tr").length, 301);
  assert.equal(render(bigTable, "big-table"), bigTableHtml);
});

test("unclosed math openers stay linear-time and never swallow subsequent valid formulas", () => {
  const inline = render(String.raw`\(unfinished \(x^2\)`, "m-inline");
  assert.equal((inline.match(/<math /g) || []).length, 1, "later valid \\(x^2\\) still renders as math");
  assert.match(inline, /\(unfinished/);
  assert.doesNotMatch(inline, /math-source/);

  const block = render("$$unfinished\n\n$$y^2$$", "m-block");
  assert.match(block, /<p>\$\$unfinished<\/p>/);
  assert.doesNotMatch(block, /math-source/);
  assert.equal((block.match(/display="block"/g) || []).length, 1, "later $$y^2$$ renders independently as display math");

  const inlineStart = performance.now();
  const manyOpenInline = render("\\(abc ".repeat(16_000), "stress-inline-open");
  const inlineMs = performance.now() - inlineStart;
  assert.ok(inlineMs < 150, `16000 unclosed \\( openers took ${inlineMs.toFixed(1)} ms (expected linear, < 150 ms)`);
  assert.doesNotMatch(manyOpenInline, /<math /);

  const blockStart = performance.now();
  const manyOpenBlock = render("$$a\n".repeat(8_000), "stress-block-open");
  const blockMs = performance.now() - blockStart;
  assert.ok(blockMs < 200, `8000 unclosed $$ lines took ${blockMs.toFixed(1)} ms (expected linear, < 200 ms)`);
  assert.doesNotMatch(manyOpenBlock, /math-source/);
});

test("repeated long-thread renders hit the cache and are substantially faster", () => {
  clearChatMarkdownCaches();
  const messages = Array.from({ length: 120 }, (_, i) => sampleMessage(i));
  const itemIds = messages.map((_, i) => `thread-item-${i}`);

  // Cold baseline with fresh itemIds per pass (bypasses whole-render cache hits).
  let t0 = performance.now();
  for (let pass = 0; pass < 5; pass++) {
    messages.forEach((text, i) => render(text, `cold-${pass}-${i}`));
  }
  const coldAvgMs = (performance.now() - t0) / 5;

  clearChatMarkdownCaches();
  const expected = messages.map((text, i) => render(text, itemIds[i]));
  const warmStart = performance.now();
  for (let pass = 0; pass < 40; pass++) {
    messages.forEach((text, i) => {
      assert.equal(render(text, itemIds[i]), expected[i], "cached HTML must be byte-identical to cold render");
    });
  }
  const cachedAvgMs = (performance.now() - warmStart) / 40;
  assert.ok(
    cachedAvgMs < coldAvgMs * 0.25,
    `cached thread render (${cachedAvgMs.toFixed(2)} ms) should be far faster than cold (${coldAvgMs.toFixed(2)} ms)`,
  );
});

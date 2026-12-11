import assert from "node:assert/strict";
import test from "node:test";
import { renderChatMarkdown as render } from "./chat-markdown.js";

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

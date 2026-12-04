// Run with: node --test internal/board/web/tests/markdown_test.mjs
import assert from "node:assert/strict";
import { test } from "node:test";
import { createElement } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { Streamdown } from "streamdown";
import { cjk } from "@streamdown/cjk";
import { codePlugin } from "../src/streamdown-code.js";

function render(markdown, streaming = false) {
  return renderToStaticMarkup(
    createElement(
      Streamdown,
      {
        mode: streaming ? "streaming" : "static",
        isAnimating: streaming,
        caret: streaming ? "block" : undefined,
        parseIncompleteMarkdown: true,
        lineNumbers: true,
        shikiTheme: ["github-light", "github-dark"],
        plugins: { cjk, code: codePlugin },
        controls: { code: { copy: true, download: true }, table: { copy: true, download: true, fullscreen: true } },
        linkSafety: { enabled: false },
      },
      markdown,
    ),
  );
}

test("codePlugin produces dual-theme Shiki tokens without WASM", () => {
  const res = codePlugin.highlight({ code: 'func main() { println("hi") }', language: "go" });
  assert.ok(res && Array.isArray(res.tokens) && res.tokens.length === 1);
  const styles = res.tokens[0].map((t) => JSON.stringify(t.htmlStyle || {})).join(" ");
  assert.match(styles, /--shiki-dark/);
});

test("fenced code block renders with language header and copy control", () => {
  const html = render("intro\n```go\nfunc main() {}\n```\nafter");
  assert.match(html, /data-streamdown="code-block"/);
  assert.match(html, /data-streamdown="code-block-header"/);
  assert.match(html, /func main\(\) \{\}/);
  assert.match(html, /<p>after<\/p>/);
});

test("incomplete streaming markdown closes unclosed fence and bold safely", () => {
  const html = render("**正在分析\n```bash\necho hi", true);
  assert.match(html, /data-streamdown="code-block"/);
  assert.match(html, /echo hi/);
});

test("GFM table and CJK bold punctuation render properly", () => {
  const html = render("结论：**「测试通过」**\n\n| A | B |\n| --- | --- |\n| 1 | 2 |");
  assert.match(html, /data-streamdown="strong"[^>]*>「测试通过」<\/span>/);
  assert.match(html, /data-streamdown="table-wrapper"/);
  assert.match(html, /<td[^>]*>2<\/td>/);
});

test("unsafe HTML and javascript URLs are sanitized", () => {
  const html = render('hello <script>alert(1)</script> [click](javascript:alert(2))');
  assert.doesNotMatch(html, /<script/);
  assert.doesNotMatch(html, /javascript:/);
});

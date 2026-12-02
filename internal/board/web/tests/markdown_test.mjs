// Run with: node --test internal/board/web/tests/markdown_test.mjs
import assert from "node:assert/strict";
import { test } from "node:test";
import { renderMarkdown } from "../src/markdown.js";

test("fence with an info string after the language renders a code block", () => {
  const html = renderMarkdown("intro\n```go main.go\nfunc main() {}\n```\nafter");
  assert.match(html, /<div class="conv-code-lang">go<\/div>/);
  assert.match(html, /func main\(\) \{\}/);
  assert.match(html, /<p>after<\/p>/);
});

test("fence with attributes and no closing fence terminates", () => {
  const html = renderMarkdown("```{r} echo=TRUE\nx <- 1");
  assert.match(html, /x &lt;- 1/);
});

test("plain fence keeps working", () => {
  const html = renderMarkdown("```\nraw\n```");
  assert.match(html, /<pre class="conv-code"><code>raw<\/code><\/pre>/);
});

test("link URLs are not rewritten by code spans or emphasis", () => {
  const bold = renderMarkdown("see [docs](https://x.example/a**b**c)");
  assert.match(bold, /<a href="https:\/\/x\.example\/a\*\*b\*\*c"[^>]*>docs<\/a>/);
  const code = renderMarkdown("see [click](https://x.example/`a`/foo)");
  assert.doesNotMatch(code, /<a /);
  assert.match(code, /<code class="conv-inline-code">a<\/code>/);
  const label = renderMarkdown("see [`cfg`](https://x.example/cfg)");
  assert.match(label, /<a href="https:\/\/x\.example\/cfg"[^>]*><code class="conv-inline-code">cfg<\/code><\/a>/);
  const boldLabel = renderMarkdown("see [**bold**](https://x.example/b)");
  assert.match(boldLabel, /<a href="https:\/\/x\.example\/b"[^>]*><strong>bold<\/strong><\/a>/);
});

test("NUL placeholder lookalikes in input do not loop or render undefined", () => {
  const plain = renderMarkdown("\x00T0\x00");
  assert.equal(plain, "<p>T0</p>");
  const inCode = renderMarkdown("`\x00T0\x00`");
  assert.match(inCode, /<code class="conv-inline-code">T0<\/code>/);
  const inLink = renderMarkdown("[\x00T0\x00](https://x.example)");
  assert.match(inLink, /<a href="https:\/\/x\.example"[^>]*>T0<\/a>/);
});

// Run with: node --test internal/board/web/tests/markdown_test.mjs
import assert from "node:assert/strict";
import { test } from "node:test";
import { renderMarkdown } from "../src/markdown.js";

test("fence with an info string after the language renders a code block", () => {
  const html = renderMarkdown("intro\n```go main.go\nfunc main() {}\n```\nafter");
  assert.match(html, /<div class="dsh-code-lang">go<\/div>/);
  assert.match(html, /func main\(\) \{\}/);
  assert.match(html, /<p>after<\/p>/);
});

test("fence with attributes and no closing fence terminates", () => {
  const html = renderMarkdown("```{r} echo=TRUE\nx <- 1");
  assert.match(html, /x &lt;- 1/);
});

test("plain fence keeps working", () => {
  const html = renderMarkdown("```\nraw\n```");
  assert.match(html, /<pre class="dsh-code"><code>raw<\/code><\/pre>/);
});

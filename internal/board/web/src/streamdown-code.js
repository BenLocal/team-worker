// Lean Shiki highlighter plugin for Streamdown using the pure-JS RegExp engine
// (no WASM binary) and a curated set of languages common in agent sessions.
import { createHighlighterCoreSync } from "shiki/core";
import { createJavaScriptRegexEngine } from "shiki/engine/javascript";
import githubLight from "shiki/themes/github-light.mjs";
import githubDark from "shiki/themes/github-dark.mjs";
import langBash from "shiki/langs/shellscript.mjs";
import langC from "shiki/langs/c.mjs";
import langCpp from "shiki/langs/cpp.mjs";
import langCss from "shiki/langs/css.mjs";
import langDiff from "shiki/langs/diff.mjs";
import langDocker from "shiki/langs/dockerfile.mjs";
import langGo from "shiki/langs/go.mjs";
import langHtml from "shiki/langs/html.mjs";
import langIni from "shiki/langs/ini.mjs";
import langJava from "shiki/langs/java.mjs";
import langJs from "shiki/langs/javascript.mjs";
import langJson from "shiki/langs/json.mjs";
import langJsx from "shiki/langs/jsx.mjs";
import langMd from "shiki/langs/markdown.mjs";
import langPy from "shiki/langs/python.mjs";
import langRust from "shiki/langs/rust.mjs";
import langSql from "shiki/langs/sql.mjs";
import langToml from "shiki/langs/toml.mjs";
import langTs from "shiki/langs/typescript.mjs";
import langTsx from "shiki/langs/tsx.mjs";
import langXml from "shiki/langs/xml.mjs";
import langYaml from "shiki/langs/yaml.mjs";

const LANG_ALIASES = {
  sh: "shellscript",
  bash: "shellscript",
  zsh: "shellscript",
  shell: "shellscript",
  console: "shellscript",
  golang: "go",
  py: "python",
  js: "javascript",
  mjs: "javascript",
  cjs: "javascript",
  ts: "typescript",
  mts: "typescript",
  yml: "yaml",
  md: "markdown",
  docker: "dockerfile",
  rs: "rust",
  "c++": "cpp",
  cc: "cpp",
  cxx: "cpp",
  h: "c",
  hpp: "cpp",
  cfg: "ini",
  conf: "ini",
  properties: "ini",
  jsonc: "json",
};

const SUPPORTED = new Set([
  "shellscript", "c", "cpp", "css", "diff", "dockerfile", "go", "html", "ini",
  "java", "javascript", "json", "jsx", "markdown", "python", "rust", "sql",
  "toml", "typescript", "tsx", "xml", "yaml",
  ...Object.keys(LANG_ALIASES),
]);

let highlighter = null;

function getHighlighter() {
  if (!highlighter) {
    highlighter = createHighlighterCoreSync({
      themes: [githubLight, githubDark],
      langs: [
        langBash, langC, langCpp, langCss, langDiff, langDocker, langGo,
        langHtml, langIni, langJava, langJs, langJson, langJsx, langMd,
        langPy, langRust, langSql, langToml, langTs, langTsx, langXml, langYaml,
      ],
      engine: createJavaScriptRegexEngine({ forgiving: true }),
    });
  }
  return highlighter;
}

function resolveLanguage(language) {
  const key = String(language || "").trim().toLowerCase();
  return LANG_ALIASES[key] || key;
}

export const codePlugin = {
  name: "shiki",
  type: "code-highlighter",
  getThemes() {
    return ["github-light", "github-dark"];
  },
  getSupportedLanguages() {
    return Array.from(SUPPORTED);
  },
  supportsLanguage(language) {
    return SUPPORTED.has(String(language || "").trim().toLowerCase());
  },
  highlight({ code, language }) {
    const resolved = resolveLanguage(language);
    if (!SUPPORTED.has(resolved)) return null;
    try {
      return getHighlighter().codeToTokens(String(code ?? ""), {
        lang: resolved,
        themes: {
          light: "github-light",
          dark: "github-dark",
        },
        defaultColor: "light",
      });
    } catch {
      return null;
    }
  },
};

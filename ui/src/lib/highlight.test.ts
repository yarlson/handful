import type { RootContent } from "hast"
import { assert, test, vi } from "vitest"
import type { DiffLine } from "./diff"
import { highlight, highlightDiff } from "./highlight"

// classed lists the class and text of each highlighted span.
function classed(nodes: RootContent[] | null): string[] {
  return (nodes ?? []).flatMap((n) =>
    n.type !== "element"
      ? []
      : [`${[n.properties.className].flat().join(" ")}: ${textOf(n.children)}`, ...classed(n.children)],
  )
}
const textOf = (nodes: RootContent[]): string =>
  nodes.map((n) => (n.type === "text" ? n.value : n.type === "element" ? textOf(n.children) : "")).join("")

test("code in a known language comes back as classed spans with the same text", () => {
  const nodes = highlight('const n: number = 1 // one\nlet s = "x"', "typescript")
  assert.equal(textOf(nodes ?? []), 'const n: number = 1 // one\nlet s = "x"')
  assert.includeMembers(classed(nodes), [
    "hljs-keyword: const",
    "hljs-number: 1",
    "hljs-comment: // one",
    'hljs-string: "x"',
  ])
})

test("each of the 12 languages and their usual aliases highlight", () => {
  for (const language of [
    "bash",
    "sh",
    "zsh",
    "css",
    "diff",
    "go",
    "golang",
    "javascript",
    "js",
    "jsx",
    "json",
    "python",
    "py",
    "sql",
    "typescript",
    "ts",
    "tsx",
    "xml",
    "html",
    "svg",
    "yaml",
    "yml",
    "markdown",
    "md",
  ]) {
    assert.isNotNull(highlight("x", language), language)
  }
})

test("a diff marks its added and removed lines", () => {
  assert.includeMembers(classed(highlight("-old\n+new", "diff")), ["hljs-deletion: -old", "hljs-addition: +new"])
})

test("a language it does not know, or none, gives no highlighting", () => {
  assert.isNull(highlight("x", "cobol"))
  assert.isNull(highlight("x", ""))
  assert.isNull(highlight("x", "text"))
})

const line = (kind: DiffLine["kind"], text: string): DiffLine => ({ kind, text })
const added = (path: string, text: string) => highlightDiff([line("add", text)], path)

test("a file's extension picks the language of its diff", () => {
  for (const [path, text, want] of [
    ["run.sh", "if true", "hljs-keyword: if"],
    ["run.bash", "if true", "hljs-keyword: if"],
    ["run.zsh", "if true", "hljs-keyword: if"],
    ["a.css", "color: red;", "hljs-attribute: color"],
    ["a.diff", "-old", "hljs-deletion: -old"],
    ["a.patch", "-old", "hljs-deletion: -old"],
    ["main.go", "return nil", "hljs-keyword: return"],
    ["a.js", "return x", "hljs-keyword: return"],
    ["a.jsx", "return x", "hljs-keyword: return"],
    ["a.mjs", "return x", "hljs-keyword: return"],
    ["a.cjs", "return x", "hljs-keyword: return"],
    ["a.json", '"a": 1', 'hljs-attr: "a"'],
    ["a.jsonc", '"a": 1', 'hljs-attr: "a"'],
    ["a.md", "# Title", "hljs-section: # Title"],
    ["a.markdown", "# Title", "hljs-section: # Title"],
    ["a.py", "def f(): pass", "hljs-keyword: def"],
    ["a.pyi", "def f(): pass", "hljs-keyword: def"],
    ["a.sql", "SELECT 1", "hljs-keyword: SELECT"],
    ["a.ts", "let n: number", "hljs-built_in: number"],
    ["a.tsx", "let n: number", "hljs-built_in: number"],
    ["a.mts", "let n: number", "hljs-built_in: number"],
    ["a.cts", "let n: number", "hljs-built_in: number"],
    ["a.xml", "<b/>", "hljs-name: b"],
    ["a.html", "<b/>", "hljs-name: b"],
    ["a.htm", "<b/>", "hljs-name: b"],
    ["a.xhtml", "<b/>", "hljs-name: b"],
    ["a.svg", "<b/>", "hljs-name: b"],
    ["a.xsl", "<b/>", "hljs-name: b"],
    ["a.xsd", "<b/>", "hljs-name: b"],
    ["a.plist", "<b/>", "hljs-name: b"],
    ["a.yaml", "a: 1", "hljs-attr: a:"],
    ["a.yml", "a: 1", "hljs-attr: a:"],
    ["/w/SCHEMA.SQL", "SELECT 1", "hljs-keyword: SELECT"],
    ["/w/site.css/main.go", "return nil", "hljs-keyword: return"],
  ])
    assert.include(classed(added(path, text)?.[0] ?? null), want, path)
})

test("a diff of a file with an unknown extension, or none, is not highlighted, and that is no error", () => {
  const error = vi.spyOn(console, "error")
  for (const path of ["/w/a.txt", "/w/Makefile", "/w/conf.go/Makefile", "/w/go", "a.constructor", "a.", ""])
    assert.isNull(added(path, "return 1"), path)
  assert.lengthOf(error.mock.calls, 0)
})

test("each side of a hunk is highlighted as one text, and each line keeps its own text", () => {
  const lines = [
    line("hunk", "@@ -1,5 +1,5 @@"),
    line("context", "/* one"),
    line("remove", "return 1 */"),
    line("remove", "return 2"),
    line("note", "No newline at end of file"),
    line("add", "return 3"),
    line("context", "return 4"),
    line("hunk", "@@ -20,1 +20,2 @@"),
    line("context", "return 5"),
    line("add", ""),
  ]
  const marked = highlightDiff(lines, "a.go") ?? []
  assert.deepEqual(
    marked.map((nodes) => nodes && classed(nodes)),
    [
      undefined,
      ["hljs-comment: /* one"],
      ["hljs-comment: return 1 */"],
      ["hljs-keyword: return", "hljs-number: 2"],
      undefined,
      ["hljs-comment: return 3"],
      ["hljs-comment: return 4"],
      undefined,
      ["hljs-keyword: return", "hljs-number: 5"],
      [],
    ],
  )
  lines.forEach((l, i) => {
    if (marked[i]) assert.equal(textOf(marked[i]), l.text)
  })
})

test("a line's nodes are its text and its spans, and nothing else", () => {
  assert.deepEqual(highlightDiff([line("add", "return x")], "a.go"), [
    [
      {
        type: "element",
        tagName: "span",
        properties: { className: ["hljs-keyword"] },
        children: [{ type: "text", value: "return" }],
      },
      { type: "text", value: " x" },
    ],
  ])
})

test("a span inside a span that goes over several lines keeps both classes on each line", () => {
  const marked = highlightDiff([line("add", 'x = f"""a {1 +'), line("add", "2} b"), line("add", 'c"""')], "a.py")
  assert.deepEqual(
    marked?.map((nodes) => nodes && classed(nodes)),
    [
      ['hljs-string: f"""a {1 +', "hljs-subst: {1 +", "hljs-number: 1"],
      ["hljs-string: 2} b", "hljs-subst: 2}", "hljs-number: 2"],
      ['hljs-string: c"""'],
    ],
  )
})

test("a diff over 64 Ki characters on both sides, or with a line over 2000, stays plain", () => {
  const ones = (n: number) => "1".repeat(n)
  assert.isNotNull(added("a.go", ones(2000)))
  assert.isNull(added("a.go", ones(2001)))
  // 64 lines of 1023 characters and a newline are 64 Ki.
  const full = Array.from({ length: 64 }, () => line("add", ones(1023)))
  assert.isNotNull(highlightDiff(full, "a.go"))
  assert.isNull(highlightDiff([...full, line("add", "")], "a.go"))
  // A context line is on both sides when the hunk removes a line.
  const context = Array.from({ length: 64 }, () => line("context", ones(1023)))
  assert.isNotNull(highlightDiff(context, "a.go"))
  assert.isNotNull(highlightDiff([...context.slice(0, 31), line("remove", "")], "a.go"))
  assert.isNull(highlightDiff([...context.slice(0, 32), line("remove", "")], "a.go"))
})

test("a diff with no lines has nothing to highlight", () => {
  assert.deepEqual(highlightDiff([], "a.go"), [])
})

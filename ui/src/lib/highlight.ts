// highlight marks up code in the 12 languages that chats show most. The UI loads this module
// with a dynamic import the first time a code block or a diff renders, so the JS loaded before
// then does not grow.
import { createLowlight } from "lowlight"
import bash from "highlight.js/lib/languages/bash"
import css from "highlight.js/lib/languages/css"
import diff from "highlight.js/lib/languages/diff"
import go from "highlight.js/lib/languages/go"
import javascript from "highlight.js/lib/languages/javascript"
import json from "highlight.js/lib/languages/json"
import markdown from "highlight.js/lib/languages/markdown"
import python from "highlight.js/lib/languages/python"
import sql from "highlight.js/lib/languages/sql"
import typescript from "highlight.js/lib/languages/typescript"
import xml from "highlight.js/lib/languages/xml"
import yaml from "highlight.js/lib/languages/yaml"
import type { Element, ElementContent, RootContent, Text } from "hast"
import { extension } from "@/lib/attachments"
import type { DiffLine } from "@/lib/diff"

const lowlight = createLowlight({ bash, css, diff, go, javascript, json, markdown, python, sql, typescript, xml, yaml })

// highlight returns code as highlighted hast nodes, or null for a language it does not know
// (aliases such as ts, sh, html and yml count). Only span elements and text come out.
export function highlight(code: string, language: string): RootContent[] | null {
  if (!language || !lowlight.registered(language)) return null
  return markUp(code, language)
}

// markUp is null when the highlighter fails on the code: it runs while a message renders, and an
// error there would take down the chat.
function markUp(code: string, language: string): RootContent[] | null {
  try {
    return lowlight.highlight(language, code).children
  } catch (e) {
    console.error(`The highlighter failed on ${language} code:`, e)
    return null
  }
}

// languages maps a file's extension to the language that its diff is marked up in.
const languages = new Map(
  Object.entries({
    bash: ["sh", "bash", "zsh"],
    css: ["css"],
    diff: ["diff", "patch"],
    go: ["go"],
    javascript: ["js", "jsx", "mjs", "cjs"],
    json: ["json", "jsonc"],
    markdown: ["md", "markdown"],
    python: ["py", "pyi"],
    sql: ["sql"],
    typescript: ["ts", "tsx", "mts", "cts"],
    xml: ["xml", "html", "htm", "xhtml", "svg", "xsl", "xsd", "plist"],
    yaml: ["yaml", "yml"],
  }).flatMap(([language, extensions]) => extensions.map((e) => [e, language] as const)),
)

// Above these sizes, in characters, a diff stays plain: the page waits while text is marked up, and
// on some text, such as one long line, the time grows with its square. maxDiff counts both sides,
// so each diff that the server stores (at most 32 KB) is under it.
const maxDiff = 64 * 1024
const maxLine = 2000

// highlightDiff marks up each line of a diff for the language of the file at path; hunk headers
// and notes get undefined. It is null for a file of no known language and for a diff that is too
// large. Each side of a hunk is marked up as one text, so a comment that spans lines is right.
export function highlightDiff(lines: DiffLine[], path: string): (RootContent[] | undefined)[] | null {
  const language = languages.get(extension(path))
  if (!language) return null
  const sides = hunkSides(lines)
  const size = sides.flat().reduce((sum, i) => sum + lines[i].text.length + 1, 0)
  if (size > maxDiff || lines.some((l) => l.text.length > maxLine)) return null
  const marked: (RootContent[] | undefined)[] = lines.map(() => undefined)
  for (const side of sides) {
    const nodes = markUp(side.map((i) => lines[i].text).join("\n"), language)
    if (!nodes) return null
    const split = splitLines(nodes)
    side.forEach((line, i) => (marked[line] = split[i]))
  }
  return marked
}

// hunkSides lists the lines, by index, of each hunk's old side and then its new side. An old side
// without a removed line is left out, because the new side has all its lines.
function hunkSides(lines: DiffLine[]): number[][] {
  const hunks: { old: number[]; new: number[] }[] = [{ old: [], new: [] }]
  lines.forEach(({ kind }, i) => {
    if (kind === "hunk") hunks.push({ old: [], new: [] })
    const hunk = hunks[hunks.length - 1]
    if (kind === "context" || kind === "remove") hunk.old.push(i)
    if (kind === "context" || kind === "add") hunk.new.push(i)
  })
  return hunks.flatMap((h) => (h.old.some((i) => lines[i].kind === "remove") ? [h.old, h.new] : [h.new]))
}

// splitLines splits highlighted nodes at each newline. A span over several lines comes back as
// one span on each. The highlighter makes only elements and text.
function splitLines(nodes: RootContent[]): RootContent[][] {
  const lines: RootContent[][] = [[]]
  for (const node of nodes as (Element | Text)[]) {
    const [first, ...rest]: RootContent[] =
      node.type === "text"
        ? node.value.split("\n").map((value) => ({ type: "text", value }))
        : splitLines(node.children).map((children) => ({ ...node, children: children as ElementContent[] }))
    lines[lines.length - 1].push(first)
    for (const part of rest) lines.push([part])
  }
  return lines
}

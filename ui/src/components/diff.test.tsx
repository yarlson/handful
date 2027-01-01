import { renderToStaticMarkup } from "react-dom/server"
import { assert, beforeAll, test } from "vitest"
import type { Bot, Entry } from "@/lib/api"
import { EntryView } from "./chat.tsx"
import { loadHighlighter } from "./code-block.tsx"

beforeAll(async () => {
  await loadHighlighter()
})

const chat: Bot = {
  id: "b",
  kind: "agent",
  name: "Ann",
  instructions: "",
  createdAt: 0,
  updatedAt: 0,
  running: false,
  tasks: [],
}
const show = (kind: "activity" | "approval", body: object) =>
  renderToStaticMarkup(
    <EntryView
      entry={{ id: "e", botId: "b", seq: 1, rev: 1, turnId: "t", createdAt: 0, kind, body } as Entry}
      chat={chat}
      skillIds={[]}
      expanded
    />,
  )
const editRow = (path: string, before: string, after: string) =>
  show("activity", {
    tool: "Edit",
    summary: path,
    status: "ok",
    diff: {
      added: 1,
      removed: 1,
      hunks: [{ oldStart: 1, oldLines: 1, newStart: 1, newLines: 1, lines: [`-${before}`, `+${after}`] }],
    },
  })
const approval = (tool: string, input: object) => show("approval", { tool, input, status: "pending" })
const edit = (path: string, before: string, after: string) =>
  approval("Edit", { file_path: path, old_string: before, new_string: after })
const write = (path: string, content: string) => approval("Write", { file_path: path, content })

// code lists the class and markup of each diff line: its background, its sign and its text.
const code = (html: string) =>
  [...html.matchAll(/<tr class="([^"]*)">(.*?)<\/tr>/g)].map(([, row, cells]) => {
    const [sign, text] = [...cells.matchAll(/<td class="([^"]*)">(.*?)<\/td>/g)].slice(-2)
    return { row, sign: [sign[1].split(" ").at(-1), sign[2]], color: text[1].split(" ").at(-1), text: text[2] }
  })

const keyword = '<span class="hljs-keyword">return</span>'
const number = (n: number) => `<span class="hljs-number">${n}</span>`
const removed = {
  row: "bg-destructive/10",
  sign: ["text-destructive", "-"],
  color: "text-foreground",
  text: `${keyword} ${number(1)}`,
}
const added = {
  row: "bg-success/10",
  sign: ["text-success-foreground", "+"],
  color: "text-foreground",
  text: `${keyword} ${number(2)}`,
}

test("an Edit row, an Edit approval and a Write approval highlight the code and keep each line's sign and background", () => {
  assert.deepEqual(code(editRow("/w/main.go", "return 1", "return 2")), [removed, added])
  assert.deepEqual(code(edit("/w/main.go", "return 1", "return 2")), [removed, added])
  assert.deepEqual(code(write("/w/main.go", "return 2\n")), [added])
})

test("a diff of a file with an unknown extension stays plain, in its lines' colours", () => {
  for (const html of [editRow("/w/a.txt", "return 1", "return 2"), edit("/w/a.txt", "return 1", "return 2")]) {
    assert.notInclude(html, "hljs-")
    assert.deepEqual(
      code(html).map(({ row, text }) => [row, text]),
      [
        ["bg-destructive/10 text-destructive", "return 1"],
        ["bg-success/10 text-success-foreground", "return 2"],
      ],
    )
  }
  assert.notInclude(write("/w/Makefile", "return 2\n"), "hljs-")
})

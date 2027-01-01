import { assert, test, vi } from "vitest"
import { highlight, highlightDiff } from "./highlight"

vi.mock("lowlight", () => ({
  createLowlight: () => ({
    registered: () => true,
    highlight: () => {
      throw new Error("broken grammar")
    },
  }),
}))

test("code that the highlighter fails on stays plain, and the console names its language", () => {
  const error = vi.spyOn(console, "error").mockImplementation(() => {})
  assert.isNull(highlight("x", "go"))
  assert.isNull(highlightDiff([{ kind: "add", text: "x" }], "a.py"))
  assert.deepEqual(
    error.mock.calls.map(([message, e]) => [message, (e as Error).message]),
    [
      ["The highlighter failed on go code:", "broken grammar"],
      ["The highlighter failed on python code:", "broken grammar"],
    ],
  )
})

import { assert, test } from "vitest"
import { engineHints, engineName, engineOptions, eventRunsOff, onClaudeCode } from "./engines"
import type { Engine } from "./api"

const CODEX_HINT =
  "To use Codex, install the Codex CLI and its ACP adapter and sign in with codex login. Then reopen this tab."
const ANTIGRAVITY_HINT =
  "To use Antigravity, install the Antigravity CLI and sign in to it in a terminal. Then reopen this tab."

test("every engine is offered when the server finds both programs", () => {
  const programs = { codex: { installed: true }, antigravity: { installed: true } }
  assert.deepEqual(engineOptions(programs), [
    { value: "claude", label: "Claude Code", disabled: false },
    { value: "codex", label: "Codex", disabled: false },
    { value: "antigravity", label: "Antigravity", disabled: false },
  ])
  assert.deepEqual(engineHints(programs), [])
})

test("an engine whose program is missing is disabled, marked and explained", () => {
  const programs = { codex: { installed: false }, antigravity: { installed: true } }
  assert.deepEqual(engineOptions(programs), [
    { value: "claude", label: "Claude Code", disabled: false },
    { value: "codex", label: "Codex (not installed)", disabled: true },
    { value: "antigravity", label: "Antigravity", disabled: false },
  ])
  assert.deepEqual(engineHints(programs), [CODEX_HINT])
})

test("both hints show, Codex first, when neither program is found", () => {
  const programs = { codex: { installed: false }, antigravity: { installed: false } }
  assert.deepEqual(
    engineOptions(programs).map((o) => [o.label, o.disabled]),
    [
      ["Claude Code", false],
      ["Codex (not installed)", true],
      ["Antigravity (not installed)", true],
    ],
  )
  assert.deepEqual(engineHints(programs), [CODEX_HINT, ANTIGRAVITY_HINT])
})

test("until the programs load, no engine is marked or explained", () => {
  assert.deepEqual(
    engineOptions(null).map((o) => [o.label, o.disabled]),
    [
      ["Claude Code", false],
      ["Codex", false],
      ["Antigravity", false],
    ],
  )
  assert.deepEqual(engineHints(null), [])
})

test("routines take event runs only on Claude Code; other engines are named", () => {
  assert.deepEqual(
    [undefined, "claude", "codex", "antigravity"].map((e) => eventRunsOff(e as Engine | undefined)),
    [undefined, undefined, "Codex", "Antigravity"],
  )
})

test("a bot without an engine runs on Claude Code", () => {
  const engines = [undefined, "claude", "codex", "antigravity"] as const
  assert.deepEqual(engines.map(engineName), ["Claude Code", "Claude Code", "Codex", "Antigravity"])
  assert.deepEqual(engines.map(onClaudeCode), [true, true, false, false])
})

import { renderToStaticMarkup } from "react-dom/server"
import { assert, test } from "vitest"
import type { Entry, RoutineRun } from "@/lib/api"
import { RunTranscriptView, type Loaded } from "./run-view.tsx"

const chat = { id: "bot-1", name: "Ana", members: undefined }
const run: RoutineRun = {
  id: "run-1",
  botId: "bot-1",
  routineId: "r-1",
  routine: "Digest",
  trigger: "started by the user, with Run now",
  status: "done with 1 action not approved",
  ended: true,
  skipped: false,
  createdAt: Date.parse("2026-12-03T08:00:00Z"),
  startedAt: Date.parse("2026-12-03T08:01:00Z"),
  finishedAt: Date.parse("2026-12-03T08:03:00Z"),
}
const base = { botId: "bot-1", rev: 1, turnId: "run-1", createdAt: run.startedAt ?? 0 }
const entries: Entry[] = [
  {
    ...base,
    id: "e1",
    seq: 1,
    kind: "activity",
    body: { tool: "Bash", status: "done", summary: "gh issue list", subagent: false },
  },
  { ...base, id: "e2", seq: 2, kind: "bot", body: { text: "Two new issues.", fallback: false, routine: "Digest" } },
  { ...base, id: "e3", seq: 3, kind: "event", body: { type: "run-result", text: "Checked **two** issues." } },
]
const page = (loaded: Partial<Loaded> = {}) =>
  renderToStaticMarkup(
    <RunTranscriptView
      loaded={{ run, prompt: "Sum up the new issues.", entries, ...loaded }}
      chat={chat}
      now={run.finishedAt ?? 0}
      expanded={new Set()}
      onExpand={() => {}}
    />,
  )

test("an open run shows its routine, trigger, status, start, the message it started with and its entries", () => {
  const html = page()
  assert.include(html, "Routine &quot;Digest&quot;</h1>")
  assert.include(html, "started by the user, with Run now")
  assert.include(html, "done with 1 action not approved")
  assert.include(html, "Started ")
  assert.include(html, "Sum up the new issues.")
  assert.include(html, "gh issue list")
  assert.include(html, "Two new issues.")
})

test("an open run shows its final text as the bot's final reply, in markdown", () => {
  assert.match(page(), /Final reply of Ana<\/p>.*<strong>two<\/strong>/s)
})

test("an open run is read-only: it has no composer", () => {
  const html = page()
  assert.notInclude(html, "<textarea")
  assert.notInclude(html, "composer")
})

test("a run that has not started says when it was queued, and a run with no entries says so", () => {
  const html = page({ run: { ...run, status: "queued", ended: false, startedAt: null, finishedAt: null }, entries: [] })
  assert.include(html, "Queued ")
  assert.include(html, "Nothing yet.")
})

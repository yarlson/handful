import { afterEach, assert, test, vi } from "vitest"
import type { Entry, RoutineRun } from "./api"
import { OPEN_RUN, RUN_ENTRY, announceRunEntry, openRun, runDuration, runEntriesWith, runWithLine } from "./runs"

afterEach(() => vi.unstubAllGlobals())

const entry = (id: string, seq: number, turnId = "run-1", rev = 1): Entry => ({
  id,
  botId: "bot-1",
  seq,
  rev,
  turnId,
  createdAt: 1000,
  kind: "activity",
  body: { tool: "Bash", status: "done", summary: "ls", subagent: false },
})

const run: RoutineRun = {
  id: "run-1",
  botId: "bot-1",
  routineId: "r-1",
  routine: "Digest",
  trigger: "started by the user, with Run now",
  status: "running",
  ended: false,
  skipped: false,
  createdAt: 1000,
  startedAt: 2000,
  finishedAt: null,
}

test("openRun and announceRunEntry send their window events with the run id and the entry", () => {
  const target = new EventTarget()
  vi.stubGlobal("window", target)
  const got: [string, unknown][] = []
  for (const type of [OPEN_RUN, RUN_ENTRY]) {
    target.addEventListener(type, (e) => got.push([type, (e as CustomEvent).detail]))
  }
  const e = entry("e1", 1)
  openRun("run-1")
  announceRunEntry(e)
  announceRunEntry(null)
  assert.deepEqual(got, [
    ["handful:open-run", "run-1"],
    ["handful:run-entry", e],
    ["handful:run-entry", null],
  ])
})

test("a run's entries take only the run's own entries, in chat order", () => {
  const got = runEntriesWith([entry("b", 5)], [entry("c", 9), entry("other", 7, "turn-2"), entry("a", 2)], "run-1")
  assert.deepEqual(
    got.map((e) => e.id),
    ["a", "b", "c"],
  )
})

test("an entry the run has changes to a newer or the same revision, never to an older one", () => {
  const had = [entry("card", 3, "run-1", 2)]
  assert.equal(runEntriesWith(had, [entry("card", 3, "run-1", 3)], "run-1")[0].rev, 3)
  assert.equal(runEntriesWith(had, [entry("card", 3, "run-1", 1)], "run-1")[0].rev, 2)
  const same = { ...entry("card", 3, "run-1", 2), createdAt: 5 }
  assert.equal(runEntriesWith(had, [same], "run-1")[0].createdAt, 5)
})

test("the run's chat line sets its status and whether it ended", () => {
  const line: Entry = {
    ...entry("run-1", 4, ""),
    kind: "event",
    body: { type: "event-run", status: "cancelled", ended: true },
  }
  assert.deepEqual(runWithLine(run, line), { ...run, status: "cancelled", ended: true })
})

test("an entry that is not the run's chat line leaves the run as it is", () => {
  const otherLine: Entry = { ...entry("run-2", 4, ""), kind: "event", body: { type: "event-run", status: "done" } }
  const otherEvent: Entry = { ...entry("run-1", 4, ""), kind: "event", body: { type: "renamed", status: "done" } }
  assert.equal(runWithLine(run, otherLine), run)
  assert.equal(runWithLine(run, otherEvent), run)
  assert.equal(runWithLine(run, entry("run-1", 4)), run)
})

test("an entry of another kind with the run's id and a line's fields leaves the run as it is", () => {
  const body = { tool: "Bash", status: "done" as const, summary: "ls", subagent: false, type: "event-run", ended: true }
  assert.equal(runWithLine(run, { ...entry("run-1", 4, ""), kind: "activity", body }), run)
})

test("a line without a status or an end keeps the run's", () => {
  const line: Entry = { ...entry("run-1", 4, ""), kind: "event", body: { type: "event-run" } }
  assert.deepEqual(runWithLine(run, line), run)
})

const durations: [number, number, string][] = [
  [0, 0, "0 s"],
  [0, 59_499, "59 s"],
  [0, 59_500, "1 min"],
  [0, 125_000, "2 min 5 s"],
  [0, 3_599_000, "59 min 59 s"],
  [0, 3_600_000, "1 h"],
  [0, 3_900_000, "1 h 5 min"],
  [0, 7_259_000, "2 h"],
  [5000, 1000, "0 s"],
]

test("a run's duration is in words", () => {
  for (const [startedAt, finishedAt, want] of durations) {
    assert.equal(runDuration(startedAt, finishedAt), want, `${startedAt} to ${finishedAt}`)
  }
})

test("a run that has not ended or never started has no duration", () => {
  assert.isNull(runDuration(1000, null))
  assert.isNull(runDuration(null, 5000))
})

// Event runs: the window events that open a run and carry the server's entries to an open run,
// how an open run's entries and status follow those entries, and a run's duration in words.

import type { Entry, RoutineRun } from "@/lib/api"

// RUN_PAGE is the most entries one page of GET /api/runs/{id} holds (core.MaxRunPage); a shorter
// page is the run's last.
export const RUN_PAGE = 500

// OPEN_RUN is the event that asks the app to open an event run's transcript over the chat.
export const OPEN_RUN = "handful:open-run"
export function openRun(id: string) {
  window.dispatchEvent(new CustomEvent(OPEN_RUN, { detail: id }))
}

// RUN_ENTRY is the event that carries each entry of the server's stream to an open run, or null
// after the stream reconnects, when the open run loads again.
export const RUN_ENTRY = "handful:run-entry"
export function announceRunEntry(entry: Entry | null) {
  window.dispatchEvent(new CustomEvent(RUN_ENTRY, { detail: entry }))
}

// runEntriesWith adds the entries of run id among incoming to entries, in chat order. An entry
// that is there already changes only to a newer revision, such as a decided approval card.
export function runEntriesWith(entries: readonly Entry[], incoming: readonly Entry[], id: string): Entry[] {
  const byId = new Map(entries.map((e) => [e.id, e]))
  for (const e of incoming) {
    const had = byId.get(e.id)
    if (e.turnId === id && (!had || e.rev >= had.rev)) byId.set(e.id, e)
  }
  return [...byId.values()].sort((a, b) => a.seq - b.seq)
}

// runWithLine returns run with the status of entry when entry is the run's chat line.
export function runWithLine(run: RoutineRun, entry: Entry): RoutineRun {
  if (entry.id !== run.id || entry.kind !== "event" || entry.body.type !== "event-run") return run
  return { ...run, status: entry.body.status ?? run.status, ended: entry.body.ended ?? run.ended }
}

// runDuration words how long a run ran, such as "2 min 5 s", or returns null for a run that has
// not ended or never started.
export function runDuration(startedAt: number | null, finishedAt: number | null): string | null {
  if (startedAt === null || finishedAt === null) return null
  const s = Math.max(0, Math.round((finishedAt - startedAt) / 1000))
  if (s < 60) return `${s} s`
  if (s < 3600) return s % 60 ? `${Math.floor(s / 60)} min ${s % 60} s` : `${s / 60} min`
  const m = Math.floor((s % 3600) / 60)
  return m ? `${Math.floor(s / 3600)} h ${m} min` : `${Math.floor(s / 3600)} h`
}

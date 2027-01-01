// EscapePress is the composer when Escape is pressed. handled: a layer above it (a menu or a
// dialog) took the key already. stopping: a stop of this turn is on its way.
export type EscapePress = {
  handled: boolean
  menuOpen: boolean
  browsing: boolean
  answering: boolean
  running: boolean
  stopping: boolean
}

// escapeAction tells what Escape in the composer does: it closes the innermost open thing first,
// the / or @ menu, then the history walk, then the answer to a question, and only then stops the
// running turn. It returns null when there is nothing to do.
export function escapeAction(p: EscapePress): "menu" | "browse" | "answer" | "stop" | null {
  if (p.handled) return null
  if (p.menuOpen) return "menu"
  if (p.browsing) return "browse"
  if (p.answering) return "answer"
  if (p.running && !p.stopping) return "stop"
  return null
}

// withState returns the change that a state event makes to the bots. An event without chatTurn
// clears the old value.
export function withState(ev: { botId: string; running: boolean; chatTurn?: boolean }) {
  return <B extends { id: string }>(bots: B[]): B[] =>
    bots.map((b) => (b.id === ev.botId ? { ...b, running: ev.running, chatTurn: ev.chatTurn } : b))
}

// chatTurnRuns tells whether Stop turn has a turn to stop in the chat. running is also true for a
// bot's turn in a room, the board's work and an idle compaction, which Stop turn leaves alone. A
// server that sends no chatTurn leaves only running to go by.
export function chatTurnRuns(bot: { running: boolean; chatTurn?: boolean }): boolean {
  return bot.chatTurn ?? bot.running
}

// turnStoppable tells whether the chat shows Stop turn beside Stop: when stopping only the turn
// keeps something that Stop ends, the background tasks or, in a room or a team, the queued
// turns and the board.
export function turnStoppable(bot: {
  running: boolean
  chatTurn?: boolean
  kind: "agent" | "room"
  tasks: unknown[]
}): boolean {
  return chatTurnRuns(bot) && (bot.kind === "room" || bot.tasks.length > 0)
}

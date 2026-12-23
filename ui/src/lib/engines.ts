// The engines a bot can run on: their names, the options of the Engine select and the hints for
// engines whose program the server does not find.

import type { Engine, Engines } from "./api"

const NAMES: Record<Engine, string> = { claude: "Claude Code", codex: "Codex", antigravity: "Antigravity" }

// engineName names a bot's engine; a bot without one runs on Claude Code.
export function engineName(engine: Engine | undefined): string {
  return NAMES[engine ?? "claude"]
}

// onClaudeCode tells whether a bot runs on Claude Code, as every bot without an engine does.
export function onClaudeCode(engine: Engine | undefined): boolean {
  return !engine || engine === "claude"
}

const HINTS: Record<keyof Engines, string> = {
  codex: "To use Codex, install the Codex CLI and its ACP adapter and sign in with codex login. Then reopen this tab.",
  antigravity: "To use Antigravity, install the Antigravity CLI and sign in to it in a terminal. Then reopen this tab.",
}

export type EngineOption = { value: Engine; label: string; disabled: boolean }

function missing(programs: Engines | null, engine: Engine): boolean {
  return engine !== "claude" && programs !== null && !programs[engine].installed
}

// engineOptions are the options of the select. Until programs load, no option is marked.
export function engineOptions(programs: Engines | null): EngineOption[] {
  return (Object.keys(NAMES) as Engine[]).map((value) =>
    missing(programs, value)
      ? { value, label: `${NAMES[value]} (not installed)`, disabled: true }
      : { value, label: NAMES[value], disabled: false },
  )
}

// engineHints are the hints under the select, one for each engine whose program is missing.
export function engineHints(programs: Engines | null): string[] {
  return (Object.keys(HINTS) as (keyof Engines)[]).filter((e) => missing(programs, e)).map((e) => HINTS[e])
}

// eventRunsOff is the name of a bot's engine when its routines take no runs with text and no
// trigger URLs: every engine but Claude Code.
export function eventRunsOff(engine: Engine | undefined): string | undefined {
  return onClaudeCode(engine) ? undefined : engineName(engine)
}

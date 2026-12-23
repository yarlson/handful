import { DropdownMenu } from "radix-ui"
import { renderToStaticMarkup } from "react-dom/server"
import { assert, test, vi } from "vitest"
import type { Bot, GitHubTrigger, Routine, RoutineRun } from "@/lib/api"
import { failed, saved } from "@/lib/save"
import {
  AllowedTools,
  EventTriggerItem,
  GitHubTriggerForm,
  LimitsFields,
  MemoryFact,
  RoutineForm,
  RoutineItem,
  RunHistoryList,
  RunNowForm,
  SaveNote,
  SettingsTab,
  TriggerUrlPanel,
} from "./bot-panel.tsx"
import { limitsDraft } from "@/lib/routines"

test("a save that worked shows as a plain note", () => {
  const html = renderToStaticMarkup(<SaveNote result={saved()} />)
  assert.include(html, "Saved.")
  assert.include(html, 'data-save="saved"')
  assert.include(html, "text-muted-foreground")
  assert.notInclude(html, "text-destructive")
})

test("a failed save shows as an error", () => {
  const html = renderToStaticMarkup(<SaveNote result={failed("name is taken")} />)
  assert.include(html, "name is taken")
  assert.include(html, 'data-save="failed"')
  assert.include(html, "text-destructive")
  assert.notInclude(html, "text-muted-foreground")
})

test("nothing shows before the first save", () => {
  assert.equal(renderToStaticMarkup(<SaveNote result={null} />), "")
})

const agent: Bot = {
  id: "bot-ana",
  kind: "agent",
  name: "Ana",
  instructions: "",
  createdAt: 0,
  updatedAt: 0,
  running: false,
  tasks: [],
  hue: "violet",
}
const settings = (bot: Bot) => renderToStaticMarkup(<SettingsTab bot={bot} version={0} onDeleted={() => {}} />)
// swatches returns the hue of each colour swatch and whether it is picked.
const swatches = (html: string) =>
  [...html.matchAll(/<button type="button" role="radio" aria-checked="(true|false)"[^>]*value="(\w+)"/g)].map((m) => [
    m[2],
    m[1] === "true",
  ])

test("a bot's settings show the five colours with its stored one picked", () => {
  const html = settings(agent)
  assert.include(html, '<span id="bot-hue-label" class="mb-1 text-sm font-medium">Colour</span>')
  assert.match(html, /<div role="radiogroup"[^>]*aria-labelledby="bot-hue-label"/)
  assert.deepEqual(swatches(html), [
    ["sky", false],
    ["emerald", false],
    ["violet", true],
    ["fuchsia", false],
    ["lime", false],
  ])
  assert.include(html, "text-violet-700 dark:text-violet-400")
})

test("a bot's settings show the full path of its Claude Code folder", () => {
  const html = settings({ ...agent, configDir: "/Users/ana/.handful/bots/bot-ana/claude" })
  assert.include(html, "Claude Code folder")
  assert.include(
    html,
    '<code class="font-mono text-xs [overflow-wrap:anywhere]">/Users/ana/.handful/bots/bot-ana/claude</code>',
  )
  assert.include(html, ">Copy path</button>")
})

test("settings without a Claude Code folder, as a room's, show none", () => {
  assert.notInclude(settings(agent), "Claude Code folder")
})

test("a bot's Instructions field says that they are the CLAUDE.md in its Claude Code folder", () => {
  const html = settings({ ...agent, configDir: "/Users/ana/.handful/bots/bot-ana/claude" })
  assert.match(html, /<textarea[^>]*aria-describedby="bot-instructions-file"/)
  assert.include(
    html,
    '<p id="bot-instructions-file" class="text-muted-foreground text-xs">Kept in <code>CLAUDE.md</code> in the bot&#x27;s Claude Code folder, where you can also edit it by hand.</p>',
  )
  const room = settings({ ...agent, kind: "room", hue: undefined })
  assert.notInclude(room, "CLAUDE.md")
  assert.notInclude(room, "aria-describedby")
})

test("a bot on Codex or Antigravity has a Bot folder, and its engine gets the instructions in every turn", () => {
  for (const [engine, name] of [
    ["codex", "Codex"],
    ["antigravity", "Antigravity"],
  ] as const) {
    const html = settings({ ...agent, engine, configDir: "/Users/ana/.handful/bots/bot-ana/claude" })
    assert.include(html, ">Bot folder</label>")
    assert.include(
      html,
      `>Kept in <code>CLAUDE.md</code> in the bot folder, where you can also edit it by hand. Handful gives it to ${name} in every turn.</p>`,
    )
    assert.notInclude(html, "Claude Code folder")
    assert.equal(html.split(`>${name} default</span>`).length - 1, 2)
  }
})

test("a bot's settings show its engine above Model and effort, with the help line", () => {
  const html = settings({ ...agent, engine: "codex" })
  const engine = html.indexOf('for="bot-engine">Engine</label>')
  assert.isAbove(engine, -1)
  assert.isAbove(html.indexOf("Model and effort</legend>"), engine)
  assert.match(html, /id="bot-engine"[^>]*aria-describedby="bot-engine-help"/)
  assert.include(html, '<span data-slot="select-value" style="pointer-events:none">Codex</span>')
  assert.include(
    html,
    '<p id="bot-engine-help" class="text-muted-foreground text-xs">Applies from the bot&#x27;s next turn, which starts a new session. The bot keeps its chat, memory, files and board work.</p>',
  )
})

test("a bot with no engine from the server shows Claude Code", () => {
  assert.include(settings(agent), '<span data-slot="select-value" style="pointer-events:none">Claude Code</span>')
})

test("a room's settings have no engine to pick", () => {
  const room = settings({ ...agent, kind: "room", hue: undefined })
  assert.notInclude(room, "Engine")
  assert.notInclude(room, "new session")
})

test("a room's settings have no colour to pick", () => {
  assert.deepEqual(swatches(settings({ ...agent, kind: "room", hue: undefined })), [])
})

test("a team's settings have one Save for every field, off while nothing changed", () => {
  const team: Bot = {
    ...agent,
    id: "team-dev",
    kind: "room",
    hue: undefined,
    members: [{ id: "bot-ana", name: "Ana" }],
    team: { leadId: "bot-ana", agreement: "", goalBudget: 0 },
  }
  const html = settings(team)
  assert.include(html, 'id="team-settings-agreement"')
  const saves = [...html.matchAll(/<button[^>]*>Save[^<]*<\/button>/g)].map((m) => m[0])
  assert.lengthOf(saves, 1)
  assert.include(saves[0], "disabled")
})

test("a team's Reviewer comes right after Lead, None by default, with its help", () => {
  const team: Bot = {
    ...agent,
    id: "team-dev",
    kind: "room",
    hue: undefined,
    members: [
      { id: "bot-ana", name: "Ana" },
      { id: "bot-bo", name: "Bo" },
    ],
    team: { leadId: "bot-ana", agreement: "", goalBudget: 0 },
  }
  const html = settings(team)
  const lead = html.indexOf('for="team-settings-lead"')
  const reviewer = html.indexOf('for="team-settings-reviewer"')
  assert.isAbove(reviewer, lead)
  assert.isBelow(reviewer, html.indexOf('for="team-settings-agreement"'))
  const field = html.slice(reviewer, html.indexOf('for="team-settings-agreement"'))
  assert.match(field, /id="team-settings-reviewer"[^>]*aria-describedby="team-settings-reviewer-help"/)
  assert.include(field, ">None<")
  assert.include(
    field,
    "Reviews each step of the team&#x27;s tasks. With None, the lead reviews. The working agreement can say otherwise.",
  )
  assert.include(settings({ ...team, team: { ...team.team!, reviewerId: "bot-bo" } }), ">Bo<")
})

test("a fact in the log tier shows the tier's own name", () => {
  const fact = {
    id: "m1",
    scope: "agent",
    tier: "log",
    fact: "Ships on Fridays",
    learnedBy: "bot",
    createdAt: 1,
  } as const
  const html = renderToStaticMarkup(<MemoryFact fact={fact} when={() => "today"} onForget={() => {}} />)
  assert.match(html, />log<\/span>/)
  assert.notInclude(html, "journal")
})

test("a bot with no allowed tools shows None", () => {
  const html = renderToStaticMarkup(<AllowedTools grants={[]} onRevoke={() => {}} />)
  assert.include(html, "None. Each command and file change asks first.")
})

test("allowed tools show each tool with its own Revoke", () => {
  const html = renderToStaticMarkup(<AllowedTools grants={["Bash(go test:*)"]} onRevoke={() => {}} />)
  assert.include(html, 'aria-label="Revoke Bash(go test:*)"')
  assert.notInclude(html, "None.")
})

const fact = {
  id: "m1",
  scope: "agent",
  tier: "profile",
  fact: "Ships on Fridays",
  learnedBy: "bot",
  createdAt: 1,
} as const

test("Forget opens a confirm instead of forgetting at once", () => {
  const html = renderToStaticMarkup(<MemoryFact fact={fact} when={() => "today"} onForget={() => {}} />)
  const forget = html.match(/<button[^>]*aria-label="Forget"[^>]*>/)?.[0] ?? ""
  assert.include(forget, 'aria-haspopup="dialog"')
})

test("Forget shows on keyboard focus, on touch screens and while its confirm is open", () => {
  const html = renderToStaticMarkup(<MemoryFact fact={fact} when={() => "today"} onForget={() => {}} />)
  const forget = html.match(/<button[^>]*aria-label="Forget"[^>]*>/)?.[0] ?? ""
  assert.include(forget, "focus-visible:opacity-100")
  assert.include(forget, "pointer-coarse:opacity-100")
  assert.include(forget, "data-[state=open]:opacity-100")
})

const routine: Routine = {
  id: "r1",
  botId: "bot-ana",
  name: "Brief",
  prompt: "Brief me",
  schedule: "17 9 * * 1-5",
  enabled: true,
  nextRunAt: 1,
  lastRunAt: null,
  lastRunBy: "",
  createdAt: 1,
  limits: { maxTurns: 100, maxBudgetUsd: 0, allowGrants: false },
  triggerUrl: false,
  githubTriggers: [],
}

const item = (r: Routine, eventRunsOff?: string) =>
  renderToStaticMarkup(
    <RoutineItem
      routine={r}
      eventRunsOff={eventRunsOff}
      when={() => "today"}
      version={0}
      onEnabled={() => {}}
      onRun={async () => {}}
      onEdit={() => {}}
      onDelete={() => {}}
      onNewToken={async () => "TOKEN"}
      onDeleteToken={async () => {}}
      onAddGitHubTrigger={async () => {}}
      onRemoveGitHubTrigger={() => {}}
      onRead={() => {}}
    />,
  )

test("Delete routine opens a confirm instead of deleting at once", () => {
  const remove = item(routine).match(/<button[^>]*aria-label="Delete routine: Brief"[^>]*>/)?.[0] ?? ""
  assert.include(remove, 'aria-haspopup="dialog"')
})

test("a routine shows its schedule in words, its next run and its actions", () => {
  const html = item(routine)
  assert.include(html, ">Weekdays at 09:17</span>")
  assert.notInclude(html, "<code")
  assert.include(html, "next today")
  assert.include(html, "Run now")
  assert.include(html, "Edit")
})

test("each routine's controls carry the routine's name, so rows tell apart", () => {
  const html = item(routine)
  for (const label of ["Enabled: Brief", "Run now: Brief", "Edit: Brief", "Delete routine: Brief"])
    assert.include(html, `aria-label="${label}"`)
})

test("a routine whose schedule has no words shows the cron line", () => {
  assert.match(item({ ...routine, schedule: "0 9,17 * * *" }), /<code[^>]*>0 9,17 \* \* \*<\/code>/)
})

test("a paused routine shows Paused instead of its next run", () => {
  const html = item({ ...routine, enabled: false })
  assert.include(html, "Paused")
  assert.notInclude(html, "next today")
})

test("a routine with no schedule says it runs only on Run now, and Paused when paused", () => {
  const html = item({ ...routine, schedule: "", nextRunAt: null })
  assert.include(html, "Runs only on Run now")
  assert.notInclude(html, "next ")
  assert.notInclude(html, "Paused")
  assert.include(item({ ...routine, schedule: "", nextRunAt: null, enabled: false }), "Paused")
})

test("a routine lists its triggers and has an Add trigger menu", () => {
  const html = item({ ...routine, triggerUrl: true })
  assert.match(html, /<ul aria-labelledby="[^"]+"[^>]*>.*Weekdays at 09:17.*Trigger URL<\/button><\/li><\/ul>/)
  assert.match(html, /<button[^>]*aria-label="Trigger URL: Brief"[^>]*>/)
  assert.match(html, /<button[^>]*aria-label="Add trigger: Brief"[^>]*aria-haspopup="menu"[^>]*>/)
  assert.notInclude(html, "GitHub")
})

test("a routine with only a trigger URL does not say it runs only on Run now", () => {
  const html = item({ ...routine, schedule: "", nextRunAt: null, triggerUrl: true })
  assert.notInclude(html, "Runs only on Run now")
  assert.include(html, 'aria-label="Trigger URL: Brief"')
  assert.notInclude(item(routine), 'aria-label="Trigger URL: Brief"')
})

const githubTrigger: GitHubTrigger = {
  id: "g1",
  routineId: "r1",
  repo: "Owner/Repo",
  category: "pull_request",
  action: "opened",
  filters: [{ field: "base_branch", op: "equals", value: "main" }],
  skipMine: true,
  skipBots: true,
  createdAt: 1,
  state: "Checked 08:41",
  filteredToday: 14,
  note: "",
}

test("a GitHub trigger shows what it watches, its state, its filtered count and Remove", () => {
  const html = item({ ...routine, schedule: "", nextRunAt: null, githubTriggers: [githubTrigger] })
  assert.notInclude(html, "Runs only on Run now")
  assert.include(html, "GitHub: Owner/Repo, pull request opened")
  assert.include(html, "where base branch equals &quot;main&quot;")
  assert.include(html, "Checked 08:41 · 14 events filtered out today")
  assert.notInclude(html, "run it")
  const remove =
    html.match(/<button[^>]*aria-label="Remove GitHub trigger: Brief, Owner\/Repo, pull request opened"[^>]*>/)?.[0] ??
    ""
  assert.include(remove, 'aria-haspopup="dialog"')
})

test("a GitHub trigger shows its error state, its skips that are off and its missed-events note", () => {
  const html = item({
    ...routine,
    githubTriggers: [
      {
        ...githubTrigger,
        action: "",
        filters: [],
        skipMine: false,
        skipBots: false,
        state: "Not signed in to the GitHub CLI",
        filteredToday: 1,
        note: "Some events may be missed: more than GitHub keeps came while Handful was off.",
      },
    ],
  })
  assert.include(html, "GitHub: Owner/Repo, any pull request event</span>")
  assert.include(
    html,
    "Not signed in to the GitHub CLI · 1 event filtered out today · my account&#x27;s events run it · bot accounts&#x27; events run it",
  )
  assert.include(html, ">Some events may be missed: more than GitHub keeps came while Handful was off.</span>")
})

test("the GitHub event form has the repository, the event, both skips on with the hint, and the delay", () => {
  const html = renderToStaticMarkup(<GitHubTriggerForm onSave={async () => {}} onCancel={() => {}} />)
  assert.match(html, /<label[^>]*>Repository<\/label><input[^>]*placeholder="owner\/name"/)
  assert.include(html, ">Pull request</span>")
  assert.include(html, ">any action</span>")
  assert.include(html, "Add filter")
  assert.equal(html.match(/role="switch" aria-checked="true"/g)?.length, 2)
  assert.include(html, ">Skip events by my GitHub account</label>")
  assert.include(html, ">Skip events by bot accounts</label>")
  assert.include(
    html,
    "Your own pull requests, merges, labels and issues will not start this routine. Your bots act as you on GitHub, so this stops loops.",
  )
  assert.notInclude(html, "With this off")
  assert.include(html, "GitHub events reach Handful within minutes, sometimes hours.")
  assert.match(html, /<button[^>]*type="submit"[^>]*disabled=""[^>]*>Save<\/button>/)
})

const panel = (r: Routine, token: string | null, offOn?: string) => {
  vi.stubGlobal("window", { location: { origin: "http://127.0.0.1:7777" } })
  try {
    return renderToStaticMarkup(
      <TriggerUrlPanel
        routine={r}
        token={token}
        offOn={offOn}
        onNewToken={async () => {}}
        onDeleteToken={async () => {}}
      />,
    )
  } finally {
    vi.unstubAllGlobals()
  }
}

test("a routine without a trigger URL shows the URL and Generate token only", () => {
  const html = panel(routine, null)
  assert.include(html, ">http://127.0.0.1:7777/api/routines/r1/fire</code>")
  assert.include(html, "Generate token")
  assert.notInclude(html, "Regenerate")
  assert.notInclude(html, "Delete token")
  assert.notInclude(html, "curl ")
})

test("a token the user just made shows once, with Copy and a curl example", () => {
  const html = panel({ ...routine, triggerUrl: true }, "ABC123")
  assert.include(html, ">ABC123</code>")
  assert.include(html, "Copy token")
  assert.include(html, "Handful can&#x27;t show it again after you close this.")
  assert.include(
    html,
    `curl -X POST http://127.0.0.1:7777/api/routines/r1/fire \\\n  -H &quot;Authorization: Bearer ABC123&quot; \\\n  -H &quot;Content-Type: application/json&quot; \\\n  -d &#x27;{&quot;text&quot;: &quot;Deploy 412 finished. Smoke test failed.&quot;}&#x27;</pre>`,
  )
  assert.include(html, "Copy example")
})

test("a routine with a trigger URL offers Regenerate and Delete token, and never its token", () => {
  const html = panel({ ...routine, triggerUrl: true }, null)
  assert.include(html, "Regenerate")
  assert.include(html, "Delete token")
  assert.notInclude(html, "Generate token<")
  assert.notInclude(html, "curl ")
  assert.notInclude(html, "Copy token")
})

test("a routine's Runs button shows its run history on demand", () => {
  assert.match(item(routine), /<button[^>]*aria-label="Runs: Brief"[^>]*aria-expanded="false"[^>]*>/)
})

const historyRun: RoutineRun = {
  id: "run-1",
  botId: "b1",
  routineId: "r1",
  routine: "Brief",
  trigger: "started by the user, with Run now",
  status: "done",
  ended: true,
  skipped: false,
  createdAt: 1000,
  startedAt: 2000,
  finishedAt: 127_000,
}

test("the run history shows each run's time, trigger, status, duration and Open run", () => {
  const html = renderToStaticMarkup(
    <RunHistoryList
      runs={[
        historyRun,
        {
          ...historyRun,
          id: "skip-1",
          status: "skipped: hourly limit",
          skipped: true,
          startedAt: null,
          finishedAt: null,
        },
        { ...historyRun, id: "run-0", status: "cancelled: routine changed", startedAt: null, finishedAt: 3000 },
      ]}
      when={(ms) => `at ${ms}`}
      onOpen={() => {}}
    />,
  )
  const rows = html.split("<li").slice(1)
  assert.lengthOf(rows, 3)
  for (const text of ["at 1000", "started by the user, with Run now", "done", "2 min 5 s", "Open run"]) {
    assert.include(rows[0], text)
  }
  assert.include(rows[1], "skipped: hourly limit")
  assert.notInclude(rows[1], "Open run", "a skipped event has no run to open")
  assert.include(rows[2], "cancelled: routine changed")
  assert.include(rows[2], "Open run")
  assert.notInclude(rows[2], " s<", "a run that never started has no duration")
})

test("an empty run history says there are no runs", () => {
  assert.include(renderToStaticMarkup(<RunHistoryList runs={[]} when={() => ""} onOpen={() => {}} />), "No runs yet.")
})

test("the routine form marks the schedule optional and says how event text arrives", () => {
  const html = renderToStaticMarkup(<RoutineForm onSave={async () => {}} onCancel={() => {}} />)
  assert.match(html, /<label[^>]*>Schedule <span[^>]*>\(optional\)<\/span><\/label>/)
  assert.include(html, "Event text arrives in a routine-fire-payload block. Say in the prompt what to do with it.")
  assert.match(html, /<textarea[^>]*aria-describedby="[^"]*-prompt-help"/)
})

test("a routine with a name and a prompt but no schedule can be saved", () => {
  const html = renderToStaticMarkup(
    <RoutineForm routine={{ ...routine, schedule: "" }} onSave={async () => {}} onCancel={() => {}} />,
  )
  assert.notMatch(html, /<button[^>]*type="submit"[^>]*disabled/)
  assert.include(html, "Empty: no schedule.")
})

test("the routine form shows the routine and its schedule in words", () => {
  const html = renderToStaticMarkup(<RoutineForm routine={routine} onSave={async () => {}} onCancel={() => {}} />)
  assert.include(html, 'value="Brief"')
  assert.include(html, ">Brief me</textarea>")
  assert.include(html, 'value="17 9 * * 1-5"')
  assert.include(html, "Weekdays at 09:17")
})

test("a new routine's form explains the schedule forms and cannot be saved empty", () => {
  const html = renderToStaticMarkup(<RoutineForm onSave={async () => {}} onCancel={() => {}} />)
  assert.include(html, "@every 2h")
  assert.match(html, /<button[^>]*type="submit"[^>]*disabled=""[^>]*>Save<\/button>/)
})

test("Run now opens a dialog instead of running at once", () => {
  const run = item(routine).match(/<button[^>]*aria-label="Run now: Brief"[^>]*>/)?.[0] ?? ""
  assert.include(run, 'aria-haspopup="dialog"')
})

test("the Run now dialog takes optional text for the run", () => {
  const html = renderToStaticMarkup(<RunNowForm onRun={async () => {}} onCancel={() => {}} />)
  assert.match(html, /<label[^>]*for="([^"]+)-text"[^>]*>Text for this run<\/label><textarea[^>]*id="\1-text"/)
  assert.include(html, "Optional. With text, the routine runs in a new session with fewer tools")
  assert.match(html, /<button[^>]*type="submit"[^>]*>(?:(?!<\/button>).)*Run<\/button>/)
  assert.notMatch(html, /<button[^>]*type="submit"[^>]*disabled/)
})

test("the edit form of a routine shows its limits, and a new routine's form does not", () => {
  const html = renderToStaticMarkup(
    <RoutineForm routine={routine} limits={routine.limits} onSave={async () => {}} onCancel={() => {}} />,
  )
  assert.include(html, "<legend")
  assert.include(html, "Stop a run after")
  assert.include(html, 'value="100"')
  assert.include(html, "Spending limit per run")
  assert.include(html, "Let event runs use the tools I always allow for this bot")
  assert.notInclude(
    renderToStaticMarkup(<RoutineForm onSave={async () => {}} onCancel={() => {}} />),
    "Stop a run after",
  )
})

const limits = (l: Partial<typeof routine.limits>, error: string | null = null) =>
  renderToStaticMarkup(
    <LimitsFields draft={limitsDraft({ ...routine.limits, ...l })} error={error} onChange={() => {}} />,
  )

test("the spending limit is off by default and shows the estimate text only when on", () => {
  const estimate =
    "Estimate at list price. On a Claude subscription this is not what you pay, and one step can go past it."
  assert.notInclude(limits({}), estimate)
  assert.notInclude(limits({}), "Spending limit in US dollars")
  const on = limits({ maxBudgetUsd: 2.5 })
  assert.include(on, estimate)
  assert.match(on, /aria-label="Spending limit in US dollars"[^>]*value="2.5"/)
})

test("a turn limit that is off shows an empty, disabled field", () => {
  assert.match(limits({ maxTurns: 0 }), /<input[^>]*disabled=""[^>]*placeholder="off"[^>]*value=""/)
})

test("a limits error shows under the Limits section", () => {
  assert.include(
    limits({}, "The turn limit must be a whole number from 1 to 500, or off."),
    "from 1 to 500, or off.</p>",
  )
})

test("for a bot on Codex, Run now takes no text and says it runs as on the schedule", () => {
  const html = renderToStaticMarkup(<RunNowForm noText onRun={async () => {}} onCancel={() => {}} />)
  assert.include(html, "Runs with text need a bot on Claude Code. This run runs as on the routine&#x27;s schedule.")
  assert.notInclude(html, "<textarea")
  assert.notInclude(html, "Text for this run")
  assert.notInclude(html, "Optional. With text")
  assert.match(html, /<button[^>]*type="submit"[^>]*>(?:(?!<\/button>).)*Run<\/button>/)
})

const menu = (off: boolean) =>
  renderToStaticMarkup(
    <DropdownMenu.Root open>
      <DropdownMenu.Trigger>Add trigger</DropdownMenu.Trigger>
      <DropdownMenu.Content>
        <EventTriggerItem off={off} onSelect={() => {}}>
          Trigger URL
        </EventTriggerItem>
      </DropdownMenu.Content>
    </DropdownMenu.Root>,
  )

test("Add trigger disables Trigger URL with why for a bot that is not on Claude Code", () => {
  assert.match(
    menu(true),
    /<div role="menuitem" aria-disabled="true"[^>]*>Trigger URL<span[^>]*>Needs a bot on Claude Code<\/span><\/div>/,
  )
  assert.match(menu(false), /<div role="menuitem" class="[^"]*"[^>]*>Trigger URL<\/div>/)
  assert.notInclude(menu(false), "Needs a bot on Claude Code")
})

test("a trigger URL and a GitHub trigger made before a switch to Codex show as off", () => {
  const r = { ...routine, triggerUrl: true, githubTriggers: [githubTrigger] }
  const html = item(r, "Codex")
  assert.match(html, />Trigger URL<\/button><span> · off: needs a bot on Claude Code<\/span><\/li>/)
  assert.include(html, "GitHub: Owner/Repo, pull request opened<span> · off: needs a bot on Claude Code</span>")
  assert.notInclude(item(r), "off: needs")
})

test("the dialog of an off trigger URL says why, keeps Delete token and drops Regenerate", () => {
  const html = panel({ ...routine, triggerUrl: true }, null, "Antigravity")
  assert.include(
    html,
    "This URL is off while the bot runs on Antigravity. Switch the bot back to Claude Code to use it, or delete the token.",
  )
  assert.include(html, "Delete token")
  assert.notInclude(html, "Regenerate")
  assert.notInclude(panel({ ...routine, triggerUrl: true }, null), "This URL is off")
})

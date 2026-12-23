import { useCallback, useEffect, useId, useRef, useState } from "react"
import { DropdownMenu, RadioGroup as RadioGroupPrimitive } from "radix-ui"
import { ChevronDown, History, Pencil, Play, Plus, Trash2, X } from "lucide-react"
import {
  api,
  type Bot,
  type Engine,
  type GitHubCategory,
  type GitHubFilter,
  type GitHubTrigger,
  type GitHubTriggerSpec,
  type Member,
  type Memory,
  type Routine,
  type RoutineLimits,
  type RoutineRun,
  type RoutineText,
} from "@/lib/api"
import { ARTIFACT_KINDS, artifactAuthor } from "@/lib/artifacts"
import { latestOnly } from "@/lib/latest"
import { Badge } from "@/components/ui/badge"
import { Checkbox } from "@/components/ui/checkbox"
import { Button } from "@/components/ui/button"
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  DialogTrigger,
} from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Confirm } from "@/components/confirm"
import { useUnsavedEdits } from "@/components/leave"
import { OptionSelect } from "@/components/option-select"
import { RadioGroup } from "@/components/ui/radio-group"
import { Switch } from "@/components/ui/switch"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { Textarea } from "@/components/ui/textarea"
import {
  draftOf,
  leadEdit,
  rebase,
  reviewerCandidates,
  savePlan,
  unsaved,
  withEngine,
  type BotDraft,
  type TeamDraft,
} from "@/lib/bot-settings"
import { failed, modelError, saved, type SaveResult } from "@/lib/save"
import { panelTabs, shownTab, type PanelTab, type Reading } from "@/lib/place"
import { skillLayerLabel } from "@/lib/skills"
import { contextLine, usageKey, type Usage } from "@/lib/usage"
import { cn } from "@/lib/utils"
import { botColor, hues } from "@/lib/bot-color"
import { ChatIcon } from "@/components/bot-colors"
import { BotDot } from "@/components/bot-dot"
import { useRights } from "@/lib/session"
import { BoardTab } from "@/components/board"
import { FALLBACK_ALIASES, ModelChip, ModelEffortFields, NOTHING_INHERITED, useDefaults } from "@/components/model"
import { ignoredNote, inheritedFromGlobal, overrides, sourceLine } from "@/lib/model"
import { forgetHistory, withStorage } from "@/lib/history"
import { dateTime } from "@/lib/dates"
import {
  fieldOfError,
  limitsDraft,
  limitsOf,
  scheduleInWords,
  type LimitsDraft,
  type RoutineField,
} from "@/lib/routines"
import { runDuration } from "@/lib/runs"
import { engineHints, engineName, engineOptions, eventRunsOff, onClaudeCode } from "@/lib/engines"
import {
  ACTIONS,
  CATEGORIES,
  eventWords,
  FIELDS,
  filteredLine,
  filterWords,
  isYesNo,
  MAX_FILTERS,
  newDraft,
  newFilter,
  opsOf,
  skipOff,
  specOf,
  withCategory,
  withField,
} from "@/lib/github-triggers"
import { useNow } from "@/components/now"
import { copyLabel, useCopy } from "@/components/copy"

// useWhen formats a time as a day and a time; its clock ticks each minute, so Today becomes
// Yesterday after midnight.
function useWhen() {
  const now = useNow(60_000)
  return (ms: number | null) => (ms ? dateTime(ms, now) : "—")
}

// useLoad fetches data and fetches it again whenever key changes. Only the
// newest request's result applies, and a success clears an earlier error.
export function useLoad<T>(load: () => Promise<T>, key: string) {
  const [data, setData] = useState<T | null>(null)
  const [error, setError] = useState<string | null>(null)
  // rev counts the loads that succeeded, so views of the data can reload what they derive from it.
  const [rev, setRev] = useState(0)
  const loadRef = useRef(load)
  loadRef.current = load
  const [run] = useState(latestOnly)
  const reload = useCallback(() => {
    run(
      loadRef.current(),
      (d) => {
        setData(d)
        setError(null)
        setRev((r) => r + 1)
      },
      (e) => setError(e.message),
    )
  }, [run])
  useEffect(reload, [reload, key])
  return { data, error, reload, setError, rev }
}

// AddFactForm saves a fact as the user's own; bots trust standing rules only from such facts.
function AddFactForm({ bot, onAdded, onError }: { bot: Bot; onAdded: () => void; onError: (message: string) => void }) {
  const [fact, setFact] = useState("")
  const [shared, setShared] = useState(false)
  const [always, setAlways] = useState(true)
  const own = bot.team ? "team" : "agent"
  const add = async () => {
    try {
      await api.addMemory(bot.id, {
        scope: shared ? "user" : own,
        tier: always ? "profile" : "log",
        fact,
      })
      setFact("")
      onAdded()
    } catch (e) {
      onError((e as Error).message)
    }
  }
  return (
    <div className="flex flex-col gap-2 rounded-md border p-2">
      <Textarea
        placeholder={`A rule or fact for ${bot.name}, from you`}
        value={fact}
        onChange={(e) => setFact(e.target.value)}
        rows={2}
      />
      <div className="flex flex-wrap items-center gap-3 text-xs">
        <label className="flex items-center gap-1">
          <Checkbox checked={always} onCheckedChange={(v) => setAlways(v === true)} />
          Always in mind
        </label>
        <label className="flex items-center gap-1">
          <Checkbox checked={shared} onCheckedChange={(v) => setShared(v === true)} />
          Shared with all bots
        </label>
        <Button size="xs" className="ml-auto" disabled={!fact.trim()} onClick={() => void add()}>
          Add
        </Button>
      </div>
    </div>
  )
}

const scopeLabel: Record<Memory["scope"], string> = {
  agent: "this bot",
  team: "this team",
  user: "shared",
}

// revealed shows a row's control on hover, on keyboard focus, on touch screens and while
// its confirm is open.
const revealed =
  "opacity-0 group-hover:opacity-100 focus-visible:opacity-100 pointer-coarse:opacity-100 data-[state=open]:opacity-100"

// MemoryFact is one remembered fact: its text, tier, scope, author and date, and Forget.
export function MemoryFact({
  fact: m,
  when,
  onForget,
}: {
  fact: Memory
  when: (ms: number | null) => string
  onForget: () => void
}) {
  return (
    <div className="group flex items-start gap-2 rounded-md border p-2 text-sm">
      <div className="flex-1">
        <p>{m.fact}</p>
        <div className="mt-1 flex gap-1">
          <Badge variant={m.tier === "profile" ? "default" : "secondary"}>{m.tier}</Badge>
          <Badge variant="outline">{scopeLabel[m.scope]}</Badge>
          {m.learnedBy === "user" && <Badge variant="outline">from you</Badge>}
          <span className="text-muted-foreground text-xs">{when(m.createdAt)}</span>
        </div>
      </div>
      <Confirm question="Forget this fact?" action="Forget" onConfirm={onForget}>
        <Button size="icon" variant="ghost" aria-label="Forget" className={revealed}>
          <Trash2 />
        </Button>
      </Confirm>
    </div>
  )
}

function MemoryTab({ bot, version }: { bot: Bot; version: number }) {
  const when = useWhen()
  const { data, error, reload, setError } = useLoad(() => api.memory(bot.id), `${bot.id}:${version}`)
  const remove = async (id: string) => {
    try {
      await api.deleteMemory(id)
      reload()
    } catch (e) {
      setError((e as Error).message)
    }
  }
  return (
    <div className="flex flex-col gap-2">
      <AddFactForm bot={bot} onAdded={reload} onError={setError} />
      {error && <p className="text-destructive text-xs">{error}</p>}
      {data?.length === 0 && (
        <p className="text-muted-foreground text-sm">
          Nothing remembered yet.{" "}
          {bot.team ? "The members save team facts as they work." : `${bot.name} saves facts as you talk.`}
        </p>
      )}
      {data?.map((m: Memory) => (
        <MemoryFact key={m.id} fact={m} when={when} onForget={() => void remove(m.id)} />
      ))}
    </div>
  )
}

// RunNowForm runs a routine now, with optional text for the run, or, with noText, as on its
// schedule. An error, such as an hourly limit with the time when the routine accepts runs again,
// shows in the form.
export function RunNowForm({
  noText,
  onRun,
  onCancel,
}: {
  noText?: boolean
  onRun: (text: string) => Promise<unknown>
  onCancel: () => void
}) {
  const [text, setText] = useState("")
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)
  const id = useId()
  const run = async () => {
    setBusy(true)
    setError(null)
    try {
      await onRun(text)
    } catch (e) {
      setError((e as Error).message)
    } finally {
      setBusy(false)
    }
  }
  return (
    <form
      className="flex flex-col gap-3"
      onSubmit={(e) => {
        e.preventDefault()
        void run()
      }}
    >
      {noText ? (
        <p className="text-xs">Runs with text need a bot on Claude Code. This run runs as on the routine's schedule.</p>
      ) : (
        <div className="flex flex-col gap-1.5">
          <Label htmlFor={`${id}-text`}>Text for this run</Label>
          <Textarea
            id={`${id}-text`}
            rows={5}
            value={text}
            onChange={(e) => {
              setText(e.target.value)
              setError(null)
            }}
            aria-describedby={`${id}-help`}
          />
          <p id={`${id}-help`} className="text-muted-foreground text-xs">
            Optional. With text, the routine runs in a new session with fewer tools, and the text reaches it as
            untrusted data in a routine-fire-payload block. Without text, it runs as on its schedule.
          </p>
        </div>
      )}
      {error && (
        <p role="alert" className="text-destructive text-xs">
          {error}
        </p>
      )}
      <DialogFooter>
        <Button type="button" variant="ghost" onClick={onCancel}>
          Cancel
        </Button>
        <Button type="submit" disabled={busy}>
          <Play /> Run
        </Button>
      </DialogFooter>
    </form>
  )
}

// RunHistoryList is a routine's run history, newest first: each event run with its time,
// trigger, status, duration and Open run, and each event that the hourly limit skipped.
export function RunHistoryList({
  runs,
  when,
  onOpen,
}: {
  runs: RoutineRun[]
  when: (ms: number | null) => string
  onOpen: (id: string) => void
}) {
  if (runs.length === 0) return <p className="text-muted-foreground text-xs">No runs yet.</p>
  return (
    <ul className="flex flex-col gap-1 text-xs">
      {runs.map((run) => (
        <li key={run.id} className="flex flex-wrap items-center gap-x-1.5">
          <span>{when(run.createdAt)}</span>
          <span aria-hidden>·</span>
          <span className="text-muted-foreground min-w-0">{run.trigger}</span>
          <span aria-hidden>·</span>
          <span>{run.status}</span>
          {runDuration(run.startedAt, run.finishedAt) && (
            <>
              <span aria-hidden>·</span>
              <span className="text-muted-foreground">{runDuration(run.startedAt, run.finishedAt)}</span>
            </>
          )}
          {!run.skipped && (
            <Button size="xs" variant="ghost" className="ml-auto" onClick={() => onOpen(run.id)}>
              Open run
            </Button>
          )}
        </li>
      ))}
    </ul>
  )
}

function RunHistory({
  routine,
  version,
  when,
  onRead,
}: {
  routine: Routine
  version: number
  when: (ms: number | null) => string
  onRead: (r: Reading) => void
}) {
  const { data, error } = useLoad(() => api.routineRuns(routine.id), `${routine.id}:${version}`)
  return (
    <section aria-label={`Runs: ${routine.name}`} className="mt-2 border-t pt-2">
      {error && <p className="text-destructive text-xs">{error}</p>}
      {data && <RunHistoryList runs={data} when={when} onOpen={(id) => onRead({ kind: "run", id })} />}
    </section>
  )
}

// TriggerUrlPanel shows a routine's trigger URL on this Handful and its token actions. token is
// the token that the user just made: it shows only until the dialog closes, since the server keeps
// only its hash. offOn names the bot's engine while the URL is off.
export function TriggerUrlPanel({
  routine: r,
  token,
  offOn,
  onNewToken,
  onDeleteToken,
}: {
  routine: Routine
  token: string | null
  offOn?: string
  onNewToken: () => Promise<unknown>
  onDeleteToken: () => Promise<unknown>
}) {
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)
  const [urlCopy, copyUrl] = useCopy()
  const [tokenCopy, copyToken] = useCopy()
  const [exampleCopy, copyExample] = useCopy()
  const shownUrl = useRef<HTMLElement>(null)
  const shownToken = useRef<HTMLElement>(null)
  const shownExample = useRef<HTMLPreElement>(null)
  const act = async (f: () => Promise<unknown>) => {
    setBusy(true)
    setError(null)
    try {
      await f()
    } catch (e) {
      setError((e as Error).message)
    } finally {
      setBusy(false)
    }
  }
  const url = `${window.location.origin}/api/routines/${r.id}/fire`
  const example = [
    `curl -X POST ${url} \\`,
    `  -H "Authorization: Bearer ${token}" \\`,
    `  -H "Content-Type: application/json" \\`,
    `  -d '{"text": "Deploy 412 finished. Smoke test failed."}'`,
  ].join("\n")
  return (
    <div className="flex min-w-0 flex-col gap-3 text-sm">
      <p className="text-muted-foreground text-xs">
        A program on this computer starts this routine with a POST to this URL. The routine's token goes in an
        Authorization: Bearer header, and the request's text reaches the run as untrusted data.
      </p>
      <div className="flex flex-col gap-1.5">
        <Label>URL</Label>
        <code ref={shownUrl} className="font-mono text-xs [overflow-wrap:anywhere]">
          {url}
        </code>
        <div>
          <Button size="sm" variant="outline" onClick={() => copyUrl(url, () => shownUrl.current)}>
            {copyLabel(urlCopy, "Copy URL")}
          </Button>
        </div>
      </div>
      {token && (
        <div className="flex flex-col gap-1.5">
          <Label>Token</Label>
          <code ref={shownToken} className="font-mono text-xs [overflow-wrap:anywhere]">
            {token}
          </code>
          <p className="text-xs font-medium">Copy the token now. Handful can't show it again after you close this.</p>
          <div>
            <Button size="sm" variant="outline" onClick={() => copyToken(token, () => shownToken.current)}>
              {copyLabel(tokenCopy, "Copy token")}
            </Button>
          </div>
          <Label>Example</Label>
          <pre
            ref={shownExample}
            className="bg-sidebar-foreground/5 overflow-x-auto rounded-sm p-2 font-mono text-xs whitespace-pre"
          >
            {example}
          </pre>
          <div>
            <Button size="sm" variant="outline" onClick={() => copyExample(example, () => shownExample.current)}>
              {copyLabel(exampleCopy, "Copy example")}
            </Button>
          </div>
        </div>
      )}
      {!r.triggerUrl && !token && <p className="text-xs">The URL works once the routine has a token.</p>}
      {offOn && (
        <p className="text-xs font-medium">
          This URL is off while the bot runs on {offOn}. Switch the bot back to Claude Code to use it, or delete the
          token.
        </p>
      )}
      {error && (
        <p role="alert" className="text-destructive text-xs">
          {error}
        </p>
      )}
      <DialogFooter>
        {r.triggerUrl ? (
          <>
            <Confirm
              question="Delete the token? The trigger URL stops working."
              action="Delete token"
              onConfirm={() => void act(onDeleteToken)}
            >
              <Button variant="ghost" disabled={busy}>
                <Trash2 /> Delete token
              </Button>
            </Confirm>
            {!offOn && (
              <Confirm
                question="Make a new token? The old one stops working at once."
                action="Regenerate"
                onConfirm={() => void act(onNewToken)}
              >
                <Button variant="outline" disabled={busy}>
                  Regenerate
                </Button>
              </Confirm>
            )}
          </>
        ) : (
          <Button disabled={busy} onClick={() => void act(onNewToken)}>
            Generate token
          </Button>
        )}
      </DialogFooter>
    </div>
  )
}

// GitHubTriggerForm makes a GitHub trigger for a routine. The server checks on save that the
// GitHub CLI login can read the repository; its error shows in the form.
export function GitHubTriggerForm({
  onSave,
  onCancel,
}: {
  onSave: (spec: GitHubTriggerSpec) => Promise<unknown>
  onCancel: () => void
}) {
  const [draft, setDraft] = useState(newDraft)
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)
  const id = useId()
  const edit = (d: GitHubTriggerSpec) => {
    setDraft(d)
    setError(null)
  }
  const editFilter = (i: number, f: GitHubFilter | null) =>
    edit({ ...draft, filters: draft.filters.flatMap((g, j) => (j !== i ? [g] : f ? [f] : [])) })
  const save = async () => {
    setBusy(true)
    try {
      await onSave(specOf(draft))
    } catch (e) {
      setError((e as Error).message)
    } finally {
      setBusy(false)
    }
  }
  const fields = FIELDS[draft.category]
  return (
    <form
      className="flex min-w-0 flex-col gap-3 text-sm"
      onSubmit={(e) => {
        e.preventDefault()
        void save()
      }}
    >
      <div className="flex flex-col gap-1.5">
        <Label htmlFor={`${id}-repo`}>Repository</Label>
        <Input
          id={`${id}-repo`}
          className="font-mono"
          placeholder="owner/name"
          value={draft.repo}
          onChange={(e) => edit({ ...draft, repo: e.target.value })}
        />
      </div>
      <div className="flex flex-col gap-1.5">
        <Label htmlFor={`${id}-category`}>Event</Label>
        <div className="flex gap-2">
          <OptionSelect
            id={`${id}-category`}
            value={draft.category}
            options={CATEGORIES}
            onChange={(v) => edit(withCategory(draft, v as GitHubCategory))}
          />
          <OptionSelect
            label="Action"
            value={draft.action}
            options={[
              { value: "", label: "any action" },
              ...ACTIONS[draft.category].map((a) => ({ value: a, label: a })),
            ]}
            onChange={(action) => edit({ ...draft, action })}
          />
        </div>
      </div>
      {fields.length > 0 && (
        <fieldset className="flex min-w-0 flex-col gap-1.5">
          <legend className="mb-1.5 text-sm font-medium">
            Filters <span className="text-muted-foreground font-normal">(optional, all must match)</span>
          </legend>
          {draft.filters.map((f, i) => (
            <div key={i} className="flex min-w-0 items-center gap-1">
              <OptionSelect
                label={`Filter ${i + 1} field`}
                value={f.field}
                options={fields}
                onChange={(field) => editFilter(i, withField(f, field))}
              />
              <OptionSelect
                label={`Filter ${i + 1} operator`}
                value={f.op}
                options={opsOf(f.field)}
                onChange={(op) => editFilter(i, { ...f, op })}
              />
              {isYesNo(f.field) ? (
                <OptionSelect
                  label={`Filter ${i + 1} value`}
                  value={f.value}
                  options={[
                    { value: "true", label: "true" },
                    { value: "false", label: "false" },
                  ]}
                  onChange={(value) => editFilter(i, { ...f, value })}
                />
              ) : (
                <Input
                  aria-label={`Filter ${i + 1} value`}
                  className="min-w-0"
                  value={f.value}
                  onChange={(e) => editFilter(i, { ...f, value: e.target.value })}
                />
              )}
              <Button
                type="button"
                size="icon-xs"
                variant="ghost"
                aria-label={`Remove filter ${i + 1}`}
                onClick={() => editFilter(i, null)}
              >
                <X />
              </Button>
            </div>
          ))}
          <Button
            type="button"
            size="xs"
            variant="ghost"
            className="self-start"
            disabled={draft.filters.length >= MAX_FILTERS}
            onClick={() => edit({ ...draft, filters: [...draft.filters, newFilter(draft.category)] })}
          >
            <Plus /> Add filter
          </Button>
        </fieldset>
      )}
      <div className="flex flex-col gap-1">
        <div className="flex items-center gap-2">
          <Switch
            id={`${id}-mine`}
            checked={draft.skipMine}
            aria-describedby={`${id}-mine-help`}
            onCheckedChange={(skipMine) => edit({ ...draft, skipMine })}
          />
          <Label htmlFor={`${id}-mine`} className="font-normal">
            Skip events by my GitHub account
          </Label>
        </div>
        <p id={`${id}-mine-help`} className="text-muted-foreground text-xs">
          Your own pull requests, merges, labels and issues will not start this routine. Your bots act as you on GitHub,
          so this stops loops.
        </p>
      </div>
      <div className="flex items-center gap-2">
        <Switch
          id={`${id}-bots`}
          checked={draft.skipBots}
          onCheckedChange={(skipBots) => edit({ ...draft, skipBots })}
        />
        <Label htmlFor={`${id}-bots`} className="font-normal">
          Skip events by bot accounts
        </Label>
      </div>
      {skipOff(draft) && (
        <p className="text-xs font-medium">
          Your bots act on GitHub as you. With this off, a bot's own action can start this routine again.
        </p>
      )}
      <p className="text-muted-foreground text-xs">GitHub events reach Handful within minutes, sometimes hours.</p>
      {error && (
        <p role="alert" className="text-destructive text-xs">
          {error}
        </p>
      )}
      <DialogFooter>
        <Button type="button" variant="outline" onClick={onCancel}>
          Cancel
        </Button>
        <Button type="submit" disabled={busy || !draft.repo.trim()}>
          Save
        </Button>
      </DialogFooter>
    </form>
  )
}

// GitHubTriggerLine is one GitHub trigger in a routine's Triggers list: what it watches, the
// state of its polls, how many events it filtered out today, and Remove.
export function GitHubTriggerLine({
  trigger: t,
  routine,
  off,
  onRemove,
}: {
  trigger: GitHubTrigger
  routine: string
  off?: boolean
  onRemove: () => void
}) {
  const words = `${t.repo}, ${eventWords(t)}`
  return (
    <li className="flex items-start gap-2">
      <div className="flex min-w-0 flex-1 flex-col">
        <span className="[overflow-wrap:anywhere]">
          GitHub: {words}
          {off && <span> · off: needs a bot on Claude Code</span>}
          {t.filters.length > 0 && (
            <span className="text-muted-foreground"> · where {t.filters.map(filterWords).join(", ")}</span>
          )}
        </span>
        <span className="text-muted-foreground">
          {t.state} · {filteredLine(t.filteredToday)}
          {!t.skipMine && " · my account's events run it"}
          {!t.skipBots && " · bot accounts' events run it"}
        </span>
        {t.note && <span className="font-medium">{t.note}</span>}
      </div>
      <Confirm
        question="Remove this GitHub trigger? Its events stop starting this routine."
        action="Remove"
        onConfirm={onRemove}
      >
        <Button size="icon-xs" variant="ghost" aria-label={`Remove GitHub trigger: ${routine}, ${words}`}>
          <Trash2 />
        </Button>
      </Confirm>
    </li>
  )
}

const menuItem =
  "focus:bg-accent focus:text-accent-foreground flex cursor-default items-center rounded-sm px-2 py-1.5 text-sm outline-none select-none"

// EventTriggerItem is an Add trigger item for a trigger that starts runs with text. With off, it
// is disabled and says why.
export function EventTriggerItem({
  off,
  onSelect,
  children,
}: {
  off: boolean
  onSelect: () => void
  children: string
}) {
  if (!off)
    return (
      <DropdownMenu.Item className={menuItem} onSelect={onSelect}>
        {children}
      </DropdownMenu.Item>
    )
  return (
    <DropdownMenu.Item
      disabled
      className="text-muted-foreground flex cursor-default flex-col items-start rounded-sm px-2 py-1.5 text-sm outline-none select-none"
    >
      {children}
      <span className="text-xs">Needs a bot on Claude Code</span>
    </DropdownMenu.Item>
  )
}

// RoutineItem is one routine: its name, prompt and triggers, with its actions and its run history.
// eventRunsOff names the bot's engine when it is not Claude Code: then the routine takes no runs
// with text and its trigger URL and GitHub triggers are off.
export function RoutineItem({
  routine: r,
  eventRunsOff,
  when,
  version,
  onEnabled,
  onRun,
  onEdit,
  onDelete,
  onNewToken,
  onDeleteToken,
  onAddGitHubTrigger,
  onRemoveGitHubTrigger,
  onRead,
}: {
  routine: Routine
  eventRunsOff?: string
  when: (ms: number | null) => string
  version: number
  onEnabled: (enabled: boolean) => void
  onRun: (text: string) => Promise<unknown>
  onEdit: () => void
  onDelete: () => void
  onNewToken: () => Promise<string>
  onDeleteToken: () => Promise<unknown>
  onAddGitHubTrigger: (spec: GitHubTriggerSpec) => Promise<unknown>
  onRemoveGitHubTrigger: (id: string) => void
  onRead: (r: Reading) => void
}) {
  const words = scheduleInWords(r.schedule)
  const [running, setRunning] = useState(false)
  const [history, setHistory] = useState(false)
  const [triggerUrl, setTriggerUrl] = useState(false)
  const [token, setToken] = useState<string | null>(null)
  const [github, setGitHub] = useState(false)
  const triggers = useId()
  return (
    <div className="rounded-md border p-2 text-sm">
      <div className="flex items-center gap-2">
        <span className="flex-1 font-medium">{r.name}</span>
        <Switch aria-label={`Enabled: ${r.name}`} checked={r.enabled} onCheckedChange={onEnabled} />
      </div>
      <p className="text-muted-foreground mt-1 text-xs">{r.prompt}</p>
      <div className="mt-2 flex flex-col gap-1 text-xs">
        <div className="flex items-center gap-2">
          <span id={triggers} className="text-muted-foreground">
            Triggers
          </span>
          {!r.enabled && <span className="text-muted-foreground">· Paused</span>}
          <DropdownMenu.Root>
            <DropdownMenu.Trigger asChild>
              <Button size="xs" variant="ghost" className="ml-auto" aria-label={`Add trigger: ${r.name}`}>
                <Plus /> Add trigger <ChevronDown />
              </Button>
            </DropdownMenu.Trigger>
            <DropdownMenu.Portal>
              <DropdownMenu.Content
                align="end"
                sideOffset={4}
                className="bg-popover text-popover-foreground z-50 min-w-36 rounded-md border p-1 shadow-md"
              >
                <DropdownMenu.Item className={menuItem} onSelect={onEdit}>
                  Schedule
                </DropdownMenu.Item>
                <EventTriggerItem off={!!eventRunsOff} onSelect={() => setGitHub(true)}>
                  GitHub event
                </EventTriggerItem>
                <EventTriggerItem off={!!eventRunsOff} onSelect={() => setTriggerUrl(true)}>
                  Trigger URL
                </EventTriggerItem>
              </DropdownMenu.Content>
            </DropdownMenu.Portal>
          </DropdownMenu.Root>
        </div>
        {r.schedule || r.triggerUrl || r.githubTriggers.length > 0 ? (
          <ul aria-labelledby={triggers} className="flex flex-col gap-1">
            {r.schedule && (
              <li className="flex flex-wrap items-center gap-x-2">
                {words ? (
                  <span title={r.schedule}>{words}</span>
                ) : (
                  <code className="bg-sidebar-foreground/5 shrink-0 rounded-sm px-1 whitespace-nowrap">
                    {r.schedule}
                  </code>
                )}
                {r.enabled && <span className="text-muted-foreground min-w-0">next {when(r.nextRunAt)}</span>}
              </li>
            )}
            {r.triggerUrl && (
              <li>
                <Button
                  size="xs"
                  variant="link"
                  className="h-auto p-0"
                  aria-label={`Trigger URL: ${r.name}`}
                  onClick={() => setTriggerUrl(true)}
                >
                  Trigger URL
                </Button>
                {eventRunsOff && <span> · off: needs a bot on Claude Code</span>}
              </li>
            )}
            {r.githubTriggers.map((t) => (
              <GitHubTriggerLine
                key={t.id}
                trigger={t}
                routine={r.name}
                off={!!eventRunsOff}
                onRemove={() => onRemoveGitHubTrigger(t.id)}
              />
            ))}
          </ul>
        ) : (
          <span>Runs only on Run now</span>
        )}
      </div>
      <Dialog
        open={triggerUrl}
        onOpenChange={(open) => {
          setTriggerUrl(open)
          if (!open) setToken(null)
        }}
      >
        <DialogContent>
          <DialogHeader>
            <DialogTitle>Trigger URL: {r.name}</DialogTitle>
            <DialogDescription className="sr-only">The routine's trigger URL and its token.</DialogDescription>
          </DialogHeader>
          <TriggerUrlPanel
            routine={r}
            token={token}
            offOn={eventRunsOff}
            onNewToken={async () => setToken(await onNewToken())}
            onDeleteToken={async () => {
              await onDeleteToken()
              setToken(null)
            }}
          />
        </DialogContent>
      </Dialog>
      <Dialog open={github} onOpenChange={setGitHub}>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>GitHub event: {r.name}</DialogTitle>
            <DialogDescription className="sr-only">
              Run the routine on each matching event of a GitHub repository.
            </DialogDescription>
          </DialogHeader>
          <GitHubTriggerForm
            onSave={async (spec) => {
              await onAddGitHubTrigger(spec)
              setGitHub(false)
            }}
            onCancel={() => setGitHub(false)}
          />
        </DialogContent>
      </Dialog>
      <div className="mt-1 flex items-center justify-end gap-1">
        <Button
          size="xs"
          variant="ghost"
          className="mr-auto"
          aria-label={`Runs: ${r.name}`}
          aria-expanded={history}
          onClick={() => setHistory(!history)}
        >
          <History /> Runs
        </Button>
        <Dialog open={running} onOpenChange={setRunning}>
          <DialogTrigger asChild>
            <Button size="xs" variant="ghost" aria-label={`Run now: ${r.name}`}>
              <Play /> Run now
            </Button>
          </DialogTrigger>
          <DialogContent>
            <DialogHeader>
              <DialogTitle>Run {r.name} now</DialogTitle>
              <DialogDescription className="sr-only">
                Run the routine now, with optional text for this run.
              </DialogDescription>
            </DialogHeader>
            <RunNowForm
              noText={!!eventRunsOff}
              onRun={async (text) => {
                await onRun(text)
                setRunning(false)
              }}
              onCancel={() => setRunning(false)}
            />
          </DialogContent>
        </Dialog>
        <Button size="xs" variant="ghost" aria-label={`Edit: ${r.name}`} onClick={onEdit}>
          <Pencil /> Edit
        </Button>
        <Confirm question="Delete this routine?" action="Delete" onConfirm={onDelete}>
          <Button size="xs" variant="ghost" aria-label={`Delete routine: ${r.name}`}>
            <Trash2 />
          </Button>
        </Confirm>
      </div>
      {history && <RunHistory routine={r} version={version} when={when} onRead={onRead} />}
    </div>
  )
}

// LimitsFields edits the limits of a routine's event runs.
export function LimitsFields({
  draft,
  error,
  onChange,
}: {
  draft: LimitsDraft
  error: string | null
  onChange: (change: Partial<LimitsDraft>) => void
}) {
  const id = useId()
  return (
    <fieldset className="flex flex-col gap-2" aria-describedby={`${id}-help${error ? ` ${id}-error` : ""}`}>
      <legend className="text-sm font-medium">Limits</legend>
      <p id={`${id}-help`} className="text-muted-foreground text-xs">
        For runs that start with text, such as Run now with text. Scheduled runs have no limits.
      </p>
      <div className="flex items-center gap-2 text-sm">
        <Switch aria-label="Turn limit" checked={draft.turnsOn} onCheckedChange={(on) => onChange({ turnsOn: on })} />
        <Label htmlFor={`${id}-turns`} className="font-normal">
          Stop a run after
        </Label>
        <Input
          id={`${id}-turns`}
          className="h-7 w-20"
          inputMode="numeric"
          disabled={!draft.turnsOn}
          value={draft.turnsOn ? draft.turns : ""}
          placeholder="off"
          onChange={(e) => onChange({ turns: e.target.value })}
        />
        <span>agent turns</span>
      </div>
      <div className="flex flex-col gap-1">
        <div className="flex items-center gap-2 text-sm">
          <Switch
            id={`${id}-budget-on`}
            checked={draft.budgetOn}
            onCheckedChange={(on) => onChange({ budgetOn: on })}
          />
          <Label htmlFor={`${id}-budget-on`} className="font-normal">
            Spending limit per run
          </Label>
          {draft.budgetOn && (
            <>
              <span aria-hidden>$</span>
              <Input
                aria-label="Spending limit in US dollars"
                className="h-7 w-24"
                inputMode="decimal"
                value={draft.budget}
                onChange={(e) => onChange({ budget: e.target.value })}
                aria-describedby={`${id}-budget-help`}
              />
            </>
          )}
        </div>
        {draft.budgetOn && (
          <p id={`${id}-budget-help`} className="text-muted-foreground text-xs">
            Estimate at list price. On a Claude subscription this is not what you pay, and one step can go past it.
          </p>
        )}
      </div>
      <div className="flex items-center gap-2 text-sm">
        <Switch
          id={`${id}-grants`}
          checked={draft.allowGrants}
          onCheckedChange={(on) => onChange({ allowGrants: on })}
        />
        <Label htmlFor={`${id}-grants`} className="font-normal">
          Let event runs use the tools I always allow for this bot
        </Label>
      </div>
      {error && (
        <p id={`${id}-error`} className="text-destructive text-xs">
          {error}
        </p>
      )}
    </fieldset>
  )
}

const noRoutine: RoutineText = { name: "", prompt: "", schedule: "" }

// RoutineForm creates or edits a routine. A server error shows next to the field it is about.
// With limits, it edits them too; a new routine starts with the server's default limits.
export function RoutineForm({
  routine = noRoutine,
  limits,
  onSave,
  onCancel,
}: {
  routine?: RoutineText
  limits?: RoutineLimits
  onSave: (routine: RoutineText, limits?: RoutineLimits) => Promise<unknown>
  onCancel: () => void
}) {
  const [text, setText] = useState(routine)
  const [limitsText, setLimitsText] = useState(limits && limitsDraft(limits))
  const [limitsError, setLimitsError] = useState<string | null>(null)
  const [error, setError] = useState<{ field: RoutineField | null; message: string } | null>(null)
  const [busy, setBusy] = useState(false)
  const id = useId()
  const edit = (change: Partial<RoutineText>) => {
    setText((t) => ({ ...t, ...change }))
    setError(null)
  }
  const save = async () => {
    const parsed = limitsText && limitsOf(limitsText)
    if (parsed && "error" in parsed) {
      setLimitsError(parsed.error)
      return
    }
    setBusy(true)
    try {
      await onSave(
        { name: text.name.trim(), prompt: text.prompt.trim(), schedule: text.schedule.trim() },
        parsed?.limits,
      )
    } catch (e) {
      const message = (e as Error).message
      setError({ field: fieldOfError(message), message })
    } finally {
      setBusy(false)
    }
  }
  const fieldError = (field: RoutineField) =>
    error?.field === field ? (
      <p id={`${id}-${field}-error`} className="text-destructive text-xs">
        {error.message}
      </p>
    ) : null
  const invalid = (field: RoutineField, help?: string) => ({
    "aria-invalid": error?.field === field || undefined,
    "aria-describedby": [help, error?.field === field && `${id}-${field}-error`].filter(Boolean).join(" ") || undefined,
  })
  const words = scheduleInWords(text.schedule)
  return (
    <form
      className="flex flex-col gap-3 rounded-md border p-2"
      onSubmit={(e) => {
        e.preventDefault()
        void save()
      }}
    >
      <div className="flex flex-col gap-1.5">
        <Label htmlFor={`${id}-name`}>Name</Label>
        <Input
          id={`${id}-name`}
          value={text.name}
          onChange={(e) => edit({ name: e.target.value })}
          {...invalid("name")}
        />
        {fieldError("name")}
      </div>
      <div className="flex flex-col gap-1.5">
        <Label htmlFor={`${id}-prompt`}>What to do each time</Label>
        <Textarea
          id={`${id}-prompt`}
          rows={3}
          value={text.prompt}
          onChange={(e) => edit({ prompt: e.target.value })}
          {...invalid("prompt", `${id}-prompt-help`)}
        />
        <p id={`${id}-prompt-help`} className="text-muted-foreground text-xs">
          Event text arrives in a routine-fire-payload block. Say in the prompt what to do with it.
        </p>
        {fieldError("prompt")}
      </div>
      <div className="flex flex-col gap-1.5">
        <Label htmlFor={`${id}-schedule`}>
          Schedule <span className="text-muted-foreground font-normal">(optional)</span>
        </Label>
        <Input
          id={`${id}-schedule`}
          className="font-mono"
          placeholder="17 9 * * 1-5"
          value={text.schedule}
          onChange={(e) => edit({ schedule: e.target.value })}
          {...invalid("schedule", `${id}-schedule-help`)}
        />
        <p id={`${id}-schedule-help`} className="text-muted-foreground text-xs">
          {text.schedule.trim() && words
            ? words
            : "Five cron fields (minute, hour, day of month, month, weekday), such as 17 9 * * 1-5, or @daily, @hourly or @every 2h. Times are this computer's. Empty: no schedule."}
        </p>
        {fieldError("schedule")}
      </div>
      {limitsText && (
        <LimitsFields
          draft={limitsText}
          error={limitsError}
          onChange={(change) => {
            setLimitsText({ ...limitsText, ...change })
            setLimitsError(null)
            setError(null)
          }}
        />
      )}
      {error && error.field === null && <p className="text-destructive text-xs">{error.message}</p>}
      <div className="flex justify-end gap-2">
        <Button type="button" size="sm" variant="outline" onClick={onCancel}>
          Cancel
        </Button>
        <Button type="submit" size="sm" disabled={busy || !text.name.trim() || !text.prompt.trim()}>
          Save
        </Button>
      </div>
    </form>
  )
}

function RoutinesTab({ bot, version, onRead }: { bot: Bot; version: number; onRead: (r: Reading) => void }) {
  const when = useWhen()
  const { data, error, reload, setError } = useLoad(() => api.routines(bot.id), `${bot.id}:${version}`)
  // editing is the id of the routine in its form, "new" for a new one, or null.
  const [editing, setEditing] = useState<string | null>(null)
  const off = eventRunsOff(bot.engine)
  const act = async (f: () => Promise<unknown>) => {
    try {
      await f()
      reload()
    } catch (e) {
      setError((e as Error).message)
    }
  }
  const saved = async (f: () => Promise<unknown>) => {
    await f()
    setEditing(null)
    reload()
  }
  return (
    <div className="flex flex-col gap-2">
      {editing === "new" ? (
        <RoutineForm
          onSave={(text) => saved(() => api.createRoutine(bot.id, text))}
          onCancel={() => setEditing(null)}
        />
      ) : (
        <Button size="sm" variant="outline" className="self-start" onClick={() => setEditing("new")}>
          <Plus /> New routine
        </Button>
      )}
      {error && <p className="text-destructive text-xs">{error}</p>}
      {data?.length === 0 && editing !== "new" && (
        <p className="text-muted-foreground text-sm">
          No routines. Add one, or ask {bot.name} for anything recurring, like "every weekday at 8:10, brief me".
        </p>
      )}
      {data?.map((r: Routine) =>
        editing === r.id ? (
          <RoutineForm
            key={r.id}
            routine={r}
            limits={off ? undefined : r.limits}
            onSave={(text, limits) => saved(() => api.updateRoutine(r.id, { ...text, limits }))}
            onCancel={() => setEditing(null)}
          />
        ) : (
          <RoutineItem
            key={r.id}
            routine={r}
            eventRunsOff={off}
            when={when}
            version={version}
            onEnabled={(v) => void act(() => api.updateRoutine(r.id, { enabled: v }))}
            onRun={async (text) => {
              await api.runRoutine(r.id, text)
              reload()
            }}
            onEdit={() => setEditing(r.id)}
            onDelete={() => void act(() => api.deleteRoutine(r.id))}
            onNewToken={async () => {
              const { token } = await api.newRoutineToken(r.id)
              reload()
              return token
            }}
            onDeleteToken={async () => {
              await api.deleteRoutineToken(r.id)
              reload()
            }}
            onAddGitHubTrigger={async (spec) => {
              await api.addGitHubTrigger(r.id, spec)
              reload()
            }}
            onRemoveGitHubTrigger={(id) => void act(() => api.deleteGitHubTrigger(r.id, id))}
            onRead={onRead}
          />
        ),
      )}
    </div>
  )
}

// SkillsTab lists the skills that a bot loads: its own, then the shared ones, each with the bots
// it is for.
function SkillsTab({ bot, version, onRead }: { bot: Bot; version: number; onRead: (r: Reading) => void }) {
  const { data, error } = useLoad(() => api.botSkills(bot.id), `${bot.id}:${version}`)
  return (
    <div className="flex flex-col gap-2">
      {error && <p className="text-destructive text-xs">{error}</p>}
      {data?.length === 0 && (
        <p className="text-muted-foreground text-sm">
          No skills yet. Bots save a skill when you finish a process you will repeat.
        </p>
      )}
      {data?.map((s) => (
        <button
          key={`${s.layer}:${s.id}`}
          type="button"
          className="hover:bg-muted transition-colors duration-(--duration-fast) rounded-md border p-2 text-left text-sm"
          onClick={() => onRead({ kind: s.layer === "bot" ? "bot-skill" : "skill", id: s.id })}
        >
          <span className="flex items-center justify-between gap-2">
            <span className="font-medium">{s.name}</span>
            <Badge variant={s.layer === "bot" ? "secondary" : "outline"} className="shrink-0">
              {skillLayerLabel(s)}
            </Badge>
          </span>
          <p className="text-muted-foreground text-xs">{s.description}</p>
        </button>
      ))}
    </div>
  )
}

// ArtifactsTab lists the documents that all bots share. Bots write them; the user reads, sends
// and deletes them in the reader.
function ArtifactsTab({ agents, version, onRead }: { agents: Bot[]; version: number; onRead: (r: Reading) => void }) {
  const when = useWhen()
  const [kind, setKind] = useState("")
  const [query, setQuery] = useState("")
  const { data, error } = useLoad(() => api.artifacts({ kind, query }), `${version}:${kind}:${query}`)
  return (
    <div className="flex flex-col gap-2">
      <div className="flex gap-2">
        <OptionSelect
          label="Kind"
          className="w-auto shrink-0"
          value={kind}
          options={[{ value: "", label: "All kinds" }, ...ARTIFACT_KINDS.map((k) => ({ value: k, label: k }))]}
          onChange={setKind}
        />
        <Input
          aria-label="Search artifacts"
          placeholder="Search"
          className="h-8"
          value={query}
          onChange={(e) => setQuery(e.target.value)}
        />
      </div>
      {error && <p className="text-destructive text-xs">{error}</p>}
      {data?.length === 0 && (
        <p className="text-muted-foreground text-sm">
          {kind || query.trim()
            ? "No artifacts match."
            : "No artifacts yet. Bots save plans, reviews and reports here for each other."}
        </p>
      )}
      {data?.map((a) => (
        <button
          key={a.id}
          type="button"
          className="hover:bg-muted transition-colors duration-(--duration-fast) rounded-md border p-2 text-left text-sm"
          onClick={() => onRead({ kind: "artifact", id: a.id })}
        >
          <span className="font-medium">{a.title}</span>
          <div className="mt-1 flex items-center gap-1 text-xs">
            <Badge variant="secondary">{a.kind}</Badge>
            <span className="text-muted-foreground">
              {artifactAuthor(a.authorId, agents)} · {when(a.updatedAt)}
            </span>
          </div>
        </button>
      ))}
    </div>
  )
}

// SaveNote shows a form's last save: plain when it worked, as an error when it failed.
export function SaveNote({ result }: { result: SaveResult }) {
  if (!result) return null
  return (
    <output
      data-save={result.ok ? "saved" : "failed"}
      className={cn("text-xs", result.ok ? "text-muted-foreground" : "text-destructive")}
    >
      {result.text}
    </output>
  )
}

function MembersTab({ room, agents }: { room: Bot; agents: Bot[] }) {
  const [members, setMembers] = useState<Set<string>>(new Set((room.members ?? []).map((m) => m.id)))
  const [result, setResult] = useState<SaveResult>(null)
  useEffect(() => setMembers(new Set((room.members ?? []).map((m) => m.id))), [room.id, room.members])
  const save = async () => {
    try {
      await api.setRoomMembers(room.id, [...members])
      setResult(saved())
    } catch (e) {
      setResult(failed((e as Error).message))
    }
  }
  const defaults = useDefaults()
  const aliases = defaults?.modelAliases ?? FALLBACK_ALIASES
  const seated = (room.members ?? []).filter((m) => m.effective)
  return (
    <div className="flex flex-col gap-2 text-sm">
      {seated.length > 0 && (
        <ul
          className="flex flex-col gap-2 border-b pb-3"
          aria-label={room.team ? "Members' models in this team" : "Members' models"}
        >
          {seated.map((m) => (
            <li key={m.id} className="flex min-w-0 flex-col gap-0.5">
              <div className="flex min-w-0 items-center gap-2">
                <ChatIcon chat={{ id: m.id, kind: "agent" }} />
                <span className="flex-1 truncate font-medium">{m.name}</span>
                {m.effective && <ModelChip effective={m.effective} engine={m.engine} aliases={aliases} who={m.name} />}
              </div>
              {m.effective && (
                <span className="text-muted-foreground text-xs">{sourceLine(m.effective, m.engine)}</span>
              )}
            </li>
          ))}
        </ul>
      )}
      <p className="text-muted-foreground text-xs">
        {room.team
          ? "A post from you wakes the members it @mentions, or the lead when it mentions none. @here wakes every member."
          : "Members take turns in the room. A post wakes the members it @mentions, or all members when it mentions none."}
      </p>
      {agents.map((a) => (
        <label key={a.id} className="flex items-center gap-2">
          <Checkbox
            checked={members.has(a.id)}
            onCheckedChange={(v) =>
              setMembers((prev) => {
                const next = new Set(prev)
                if (v === true) next.add(a.id)
                else next.delete(a.id)
                return next
              })
            }
          />
          <ChatIcon chat={a} />
          {a.name}
        </label>
      ))}
      <div className="flex items-center gap-2">
        <Button size="sm" disabled={members.size === 0} onClick={() => void save()}>
          Save members
        </Button>
        <SaveNote result={result} />
      </div>
    </div>
  )
}

const deleteNote = {
  bot: "This deletes its conversation, its own memory, its routines and its working directory. Shared memory and skills stay.",
  room: "This deletes the room and its conversation. The member bots stay.",
  team: "This deletes the team, its conversation, its team memory and its shared folder. The member bots stay.",
}

function memberOption(m: Member) {
  const label = (
    <>
      <ChatIcon chat={{ id: m.id, kind: "agent" }} />
      {m.name}
    </>
  )
  return { value: m.id, label }
}

// TeamFields edits what a team adds to its room: the lead, the reviewer, the working agreement, the turns
// per day, the decision time, the inbox limits and the member defaults.
function TeamFields({
  team,
  draft,
  onDraft,
}: {
  team: Bot
  draft: TeamDraft
  onDraft: (edit: Partial<TeamDraft>) => void
}) {
  const defaults = useDefaults()
  const members = team.members ?? []
  return (
    <div className="flex flex-col gap-3 border-t pt-3">
      <div className="flex flex-col gap-1.5">
        <Label htmlFor="team-settings-lead">Lead</Label>
        <OptionSelect
          id="team-settings-lead"
          value={draft.leadId}
          options={members.map(memberOption)}
          onChange={(leadId) => onDraft(leadEdit(draft, leadId))}
        />
      </div>
      <div className="flex flex-col gap-1.5">
        <Label htmlFor="team-settings-reviewer">Reviewer</Label>
        <OptionSelect
          id="team-settings-reviewer"
          value={draft.reviewerId}
          describedBy="team-settings-reviewer-help"
          options={[{ value: "", label: "None" }, ...reviewerCandidates(members, draft.leadId).map(memberOption)]}
          onChange={(reviewerId) => onDraft({ reviewerId })}
        />
        <p id="team-settings-reviewer-help" className="text-muted-foreground text-xs">
          Reviews each step of the team's tasks. With None, the lead reviews. The working agreement can say otherwise.
        </p>
      </div>
      <div className="flex flex-col gap-1.5">
        <Label htmlFor="team-settings-agreement">Working agreement</Label>
        <Textarea
          id="team-settings-agreement"
          rows={5}
          placeholder="How the team works and when work is done."
          value={draft.agreement}
          onChange={(e) => onDraft({ agreement: e.target.value })}
        />
        <p className="text-muted-foreground text-xs">
          In the team, it overrides each member's instructions on how work is done and checked.
        </p>
      </div>
      <div className="flex flex-col gap-1.5">
        <Label htmlFor="team-settings-budget">Turns per day</Label>
        <Input
          id="team-settings-budget"
          type="number"
          min={0}
          max={10000}
          value={draft.budget}
          aria-describedby="team-settings-budget-help"
          onChange={(e) => onDraft({ budget: e.target.value })}
        />
        <p id="team-settings-budget-help" className="text-muted-foreground text-xs">
          Every turn of the team's members counts, chat included; the lead's decisions don't. At the limit the team
          pauses until midnight. 0 is no limit: the Work tab then shows the day's count and, after a week, a suggested
          limit.
        </p>
      </div>
      <div className="flex flex-col gap-1.5">
        <Label htmlFor="team-settings-decision">Decision time, in minutes</Label>
        <Input
          id="team-settings-decision"
          type="number"
          min={5}
          max={1440}
          value={draft.decision}
          aria-describedby="team-settings-decision-help"
          onChange={(e) => onDraft({ decision: e.target.value })}
        />
        <p id="team-settings-decision-help" className="text-muted-foreground text-xs">
          How long a task may wait in the inbox for the lead's decision, counting only time when the lead can act. After
          that, it needs you.
        </p>
      </div>
      <fieldset className="flex flex-col gap-1.5">
        <legend className="mb-1 text-sm font-medium">Inbox limits</legend>
        <div className="flex items-center gap-2 text-sm">
          <Label htmlFor="team-settings-inbox-max" className="font-normal">
            Holds at most
          </Label>
          <Input
            id="team-settings-inbox-max"
            type="number"
            min={1}
            max={50}
            className="w-16"
            value={draft.inboxMax}
            onChange={(e) => onDraft({ inboxMax: e.target.value })}
          />
          <Label htmlFor="team-settings-inbox-sender" className="font-normal">
            From one team, at most
          </Label>
          <Input
            id="team-settings-inbox-sender"
            type="number"
            min={1}
            max={50}
            className="w-16"
            value={draft.perSender}
            onChange={(e) => onDraft({ perSender: e.target.value })}
          />
        </div>
        <p className="text-muted-foreground text-xs">
          Other teams can't send more while the inbox is full. Your own tasks always land.
        </p>
      </fieldset>
      <fieldset className="flex flex-col gap-3">
        <legend className="mb-1 text-sm font-medium">Member defaults</legend>
        <ModelEffortFields
          id="team-default"
          modelLabel="Default model for members"
          effortLabel="Default effort for members"
          model={draft.defaultModel}
          effort={draft.defaultEffort}
          onModel={(defaultModel) => onDraft({ defaultModel })}
          onEffort={(defaultEffort) => onDraft({ defaultEffort })}
          inherited={defaults ? inheritedFromGlobal(defaults) : NOTHING_INHERITED}
          defaults={defaults}
        />
        <p className="text-muted-foreground text-xs">
          Members without their own model or effort use these in this team. {overrides(members)} of {members.length}{" "}
          members override the model.
        </p>
      </fieldset>
    </div>
  )
}

// EngineField is the Engine select of a bot. It asks the server which programs it finds each
// time it mounts, so that a program installed meanwhile shows after the tab or dialog reopens.
export function EngineField({ id, engine, onEngine }: { id: string; engine: Engine; onEngine: (e: Engine) => void }) {
  const programs = useLoad(api.engines, "engines")
  const hints = engineHints(programs.data)
  return (
    <div className="flex flex-col gap-1.5">
      <Label htmlFor={`${id}-engine`}>Engine</Label>
      <OptionSelect
        id={`${id}-engine`}
        value={engine}
        options={engineOptions(programs.data)}
        onChange={(e) => onEngine(e as Engine)}
        describedBy={`${id}-engine-help`}
      />
      {hints.map((hint) => (
        <p key={hint} className="text-muted-foreground text-xs">
          {hint}
        </p>
      ))}
      {programs.error && <p className="text-destructive text-xs">{programs.error}</p>}
      <p id={`${id}-engine-help`} className="text-muted-foreground text-xs">
        Applies from the bot's next turn, which starts a new session. The bot keeps its chat, memory, files and board
        work.
      </p>
    </div>
  )
}

// ContextNote is the line about the bot's context and its last turn; nothing before a turn is
// recorded.
export function ContextNote({ usage }: { usage: Usage | null | undefined }) {
  const line = contextLine(usage)
  return line && <p className="text-muted-foreground text-xs">{line}</p>
}

// HueSwatches picks a bot's colour from the palette; the choice saves with the other settings.
function HueSwatches({ hue, onHue }: { hue: string; onHue: (hue: string) => void }) {
  return (
    <div className="flex flex-col gap-1.5">
      <span id="bot-hue-label" className="mb-1 text-sm font-medium">
        Colour
      </span>
      <RadioGroup aria-labelledby="bot-hue-label" className="flex gap-1" value={hue} onValueChange={onHue}>
        {hues.map((h) => {
          const name = h[0].toUpperCase() + h.slice(1)
          return (
            <RadioGroupPrimitive.Item
              key={h}
              value={h}
              title={name}
              aria-label={name}
              className="focus-visible:ring-ring/50 data-[state=checked]:border-foreground hover:bg-muted grid size-9 cursor-pointer place-items-center rounded-full border-2 border-transparent transition-colors outline-none focus-visible:ring-3"
            >
              <BotDot className={cn("size-5", botColor("", h).text)} />
            </RadioGroupPrimitive.Item>
          )
        })}
      </RadioGroup>
    </div>
  )
}

// AllowedTools lists the tools a bot may use without asking, each with Revoke; null is
// still loading.
export function AllowedTools({ grants, onRevoke }: { grants: string[] | null; onRevoke: (grant: string) => void }) {
  return (
    <div className="flex flex-col gap-1.5">
      <Label>Always allowed tools</Label>
      {grants?.length === 0 && (
        <p className="text-muted-foreground text-xs">None. Each command and file change asks first.</p>
      )}
      <div className="flex flex-wrap gap-1">
        {grants?.map((g) => (
          <Badge key={g} variant="secondary" className="gap-1">
            {g}
            <Button
              variant="ghost"
              size="icon-xs"
              className="-mr-1.5 size-4 rounded-full"
              aria-label={`Revoke ${g}`}
              onClick={() => onRevoke(g)}
            >
              <X />
            </Button>
          </Badge>
        ))}
      </div>
    </div>
  )
}

// ConfigFolder shows the full path of a bot's own folder, where its own skills go.
export function ConfigFolder({ path, engine }: { path: string; engine: Engine }) {
  const [copyState, copy] = useCopy()
  const shown = useRef<HTMLElement>(null)
  return (
    <div className="flex flex-col gap-1.5">
      <Label>{onClaudeCode(engine) ? "Claude Code folder" : "Bot folder"}</Label>
      <code ref={shown} className="font-mono text-xs [overflow-wrap:anywhere]">
        {path}
      </code>
      <p className="text-muted-foreground text-xs">
        Skills in its <code>skills</code> folder are for this bot only and win over shared skills with the same name.
      </p>
      <div>
        <Button size="sm" variant="outline" onClick={() => copy(path, () => shown.current)}>
          {copyLabel(copyState, "Copy path")}
        </Button>
      </div>
    </div>
  )
}

export function SettingsTab({ bot, version, onDeleted }: { bot: Bot; version: number; onDeleted: () => void }) {
  // base is the saved values: the bot's, or what this tab saved before the bot reloads. A
  // reload gives each field the user did not edit its new value.
  const fresh = draftOf(bot)
  const freshKey = JSON.stringify(fresh)
  const [loaded, setLoaded] = useState(freshKey)
  const [base, setBase] = useState(fresh)
  const [draft, setDraft] = useState(fresh)
  if (loaded !== freshKey) {
    setLoaded(freshKey)
    setBase(fresh)
    setDraft(rebase(draft, base, fresh))
  }
  const dirty = unsaved(draft, base)
  useUnsavedEdits(dirty)
  const [result, setResult] = useState<SaveResult>(null)
  const edit = (e: Partial<BotDraft>) => {
    setDraft((d) => ({ ...d, ...e }))
    setResult(null)
  }
  const editTeam = (e: Partial<TeamDraft>) => {
    setDraft((d) => ({ ...d, team: d.team && { ...d.team, ...e } }))
    setResult(null)
  }
  const [confirm, setConfirm] = useState(false)
  const defaults = useDefaults()
  const isRoom = bot.kind === "room"
  const what = bot.team ? "team" : isRoom ? "room" : "bot"
  const grants = useLoad(() => (isRoom ? Promise.resolve([]) : api.grants(bot.id)), `${bot.id}`)
  const usage = useLoad(() => (isRoom ? Promise.resolve(null) : api.usage(bot.id)), usageKey(bot, version))
  const save = async () => {
    const plan = savePlan(draft, base, isRoom)
    if ("error" in plan) return setResult(failed(plan.error))
    try {
      if (plan.bot) {
        await api.updateBot(bot.id, plan.bot)
        setBase((b) => ({ ...draft, team: b.team }))
      }
      if (plan.team) {
        await api.updateTeam(bot.id, plan.team)
        setBase(draft)
      }
      setResult(saved(isRoom ? "Saved." : "Saved. Applies from the next turn."))
    } catch (e) {
      setResult(failed((e as Error).message))
    }
  }
  const remove = async () => {
    try {
      await api.deleteBot(bot.id)
      withStorage((store) => forgetHistory(store, bot.id), undefined)
      onDeleted()
    } catch (e) {
      setResult(failed((e as Error).message))
    }
  }
  return (
    <div className="flex flex-col gap-3 text-sm">
      <div className="flex flex-col gap-1.5">
        <Label htmlFor="bot-name">Name</Label>
        <Input id="bot-name" value={draft.name} onChange={(e) => edit({ name: e.target.value })} />
      </div>
      {!isRoom && <HueSwatches hue={draft.hue} onHue={(hue) => edit({ hue })} />}
      <div className="flex flex-col gap-1.5">
        <Label htmlFor="bot-instructions">{isRoom ? "Purpose" : "Instructions"}</Label>
        <Textarea
          id="bot-instructions"
          rows={6}
          value={draft.instructions}
          onChange={(e) => edit({ instructions: e.target.value })}
          aria-describedby={bot.configDir ? "bot-instructions-file" : undefined}
        />
        {bot.configDir && (
          <p id="bot-instructions-file" className="text-muted-foreground text-xs">
            {onClaudeCode(draft.engine) ? (
              <>
                Kept in <code>CLAUDE.md</code> in the bot's Claude Code folder, where you can also edit it by hand.
              </>
            ) : (
              <>
                Kept in <code>CLAUDE.md</code> in the bot folder, where you can also edit it by hand. Handful gives it
                to {engineName(draft.engine)} in every turn.
              </>
            )}
          </p>
        )}
      </div>
      {!isRoom && (
        <EngineField id="bot" engine={draft.engine} onEngine={(engine) => edit(withEngine(draft, base, engine))} />
      )}
      {!isRoom && (
        <fieldset className="flex flex-col gap-3">
          <legend className="mb-1 text-sm font-medium">Model and effort</legend>
          <ModelEffortFields
            key={`${bot.id}:${draft.engine}`}
            id="bot"
            engine={draft.engine}
            model={draft.model}
            effort={draft.effort}
            onModel={(model) => edit({ model })}
            onEffort={(effort) => edit({ effort })}
            inherited={defaults ? inheritedFromGlobal(defaults) : NOTHING_INHERITED}
            defaults={defaults}
            invalid={modelError(result)}
          />
          {bot.effective?.modelId && (
            <p className="text-muted-foreground text-xs">
              Now runs on <code>{bot.effective.modelId}</code>
              {bot.effective.effort ? `; requested effort ${bot.effective.effort}.` : "."}
            </p>
          )}
          <p className="text-muted-foreground text-xs">
            Applies from the bot's next turn. Switching models makes that turn slower and costlier.
          </p>
          {onClaudeCode(draft.engine) && defaults && ignoredNote(defaults) && (
            <p className="text-muted-foreground text-xs">{ignoredNote(defaults)}</p>
          )}
          <ContextNote usage={usage.data} />
        </fieldset>
      )}
      {bot.team && draft.team && <TeamFields team={bot} draft={draft.team} onDraft={editTeam} />}
      <div className="flex items-center gap-2">
        <Button size="sm" disabled={!dirty} onClick={() => void save()}>
          Save
        </Button>
        <SaveNote result={result} />
      </div>
      {!isRoom && (
        <AllowedTools grants={grants.data} onRevoke={(g) => void api.revokeGrant(bot.id, g).then(grants.reload)} />
      )}
      {bot.configDir && <ConfigFolder path={bot.configDir} engine={draft.engine} />}
      <div className="border-t pt-3">
        <Button size="sm" variant="destructive" onClick={() => setConfirm(true)}>
          Delete {what}
        </Button>
      </div>
      <Dialog open={confirm} onOpenChange={setConfirm}>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>Delete {bot.name}?</DialogTitle>
            <DialogDescription>{deleteNote[what]}</DialogDescription>
          </DialogHeader>
          <DialogFooter>
            <Button variant="ghost" onClick={() => setConfirm(false)}>
              Cancel
            </Button>
            <Button variant="destructive" onClick={() => void remove()}>
              Delete
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </div>
  )
}

// BotPanel shows what the bot keeps: memory, routines, shared skills, shared
// artifacts and settings.
// For a room it shows the members and settings. version changes whenever the
// transcript changes, which refreshes the lists.
export function BotPanel({
  bot,
  agents,
  version,
  onDeleted,
  tab,
  onTab,
  onRead,
  teams = [],
  onOpenInbox,
  paused,
  onClose,
}: {
  bot: Bot
  agents: Bot[]
  // onClose closes the panel; its button shows only where the panel covers the chat.
  onClose?: () => void
  // teams are the app's teams, to send tasks to.
  teams?: Bot[]
  // onOpenInbox opens the team's inbox.
  onOpenInbox?: () => void
  // paused names a drain that holds the Now task (an update or a restart), or is null.
  paused?: string | null
  version: number
  onDeleted: () => void
  // tab is the tab asked for; the panel shows its first tab when it has no such tab.
  tab: PanelTab | null
  onTab: (tab: PanelTab) => void
  // onRead opens an artifact, a skill or an event run in the reader.
  onRead: (r: Reading) => void
}) {
  const rights = useRights()
  const tabs = panelTabs(bot, rights.computer)
  const shown = shownTab(tabs, tab)
  const content = (t: PanelTab) => {
    switch (t) {
      case "board":
        return <BoardTab team={bot} version={version} teams={teams} onOpenInbox={onOpenInbox} paused={paused} />
      case "members":
        return <MembersTab room={bot} agents={agents} />
      case "memory":
        return <MemoryTab bot={bot} version={version} />
      case "routines":
        return <RoutinesTab bot={bot} version={version} onRead={onRead} />
      case "skills":
        return <SkillsTab bot={bot} version={version} onRead={onRead} />
      case "artifacts":
        return <ArtifactsTab agents={agents} version={version} onRead={onRead} />
      case "settings":
        return <SettingsTab bot={bot} version={version} onDeleted={onDeleted} />
    }
  }
  return (
    <Tabs value={shown} onValueChange={(v) => onTab(v as PanelTab)} className="flex h-full flex-col gap-0">
      <div className="flex h-12 shrink-0 items-center gap-1 border-b px-3 max-md:h-14">
        <TabsList className="bg-sidebar-foreground/5 w-full max-md:h-12">
          {/* text-xs fits five tabs into the panel's narrowest width, beside the Close panel button. */}
          {tabs.map((t) => (
            <TabsTrigger key={t.tab} value={t.tab} className={cn(tabs.length > 4 && "px-0.5 text-xs")}>
              {t.label}
            </TabsTrigger>
          ))}
        </TabsList>
        {onClose && (
          <Button
            size="icon-sm"
            variant="ghost"
            className="shrink-0 max-md:size-11"
            aria-label="Close panel"
            onClick={onClose}
          >
            <X />
          </Button>
        )}
      </div>
      <div className="relative min-h-0 flex-1 overflow-y-auto p-3">
        <TabsContent key={`${bot.id}:${shown}`} value={shown}>
          {content(shown)}
        </TabsContent>
      </div>
    </Tabs>
  )
}

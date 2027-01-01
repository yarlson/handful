import { artifactsPath, type ArtifactFilter, type ArtifactKind } from "./artifacts"
import { errorMessage } from "./errors"
import type { ServerVersion } from "./updates"
import type { Key, Plain, SettingsView } from "./settings"
import type { ItemEvent, OpenQuestion, QuestionState, Waiting } from "./questions"
import type { Budget } from "./tasks"
import type { Defaults, Effective } from "./model"
import type { Proxy, Scope } from "./phones"
import type { Usage } from "./usage"
import type { PlanWindow } from "./usage-banner"
import type { Period } from "./usage-view"

export type Member = { id: string; name: string; engine?: Engine; effective?: Effective }

// TeamSettings is what a team adds to its room. leadId is the current lead; reviewerId is the
// member that reviews each step, never the lead, and "" for none.
export type TeamSettings = {
  leadId: string
  reviewerId?: string
  agreement: string
  goalBudget: number
  defaultModel?: string
  defaultEffort?: string
  // The team's inbox holds at most inboxMax tasks, and inboxPerSender from one sending team.
  inboxMax?: number
  inboxPerSender?: number
  decisionMinutes?: number // how long a task may wait in the inbox for the lead's decision
  dailyBudget?: number // turns the team may start in a day; 0 is no limit
}

// The program a bot runs its turns on; rooms and teams have none.
export type Engine = "claude" | "codex" | "antigravity"

// Engines says, for each engine but Claude Code, whether the server finds its program.
export type Engines = Record<Exclude<Engine, "claude">, { installed: boolean }>

export type Bot = {
  id: string
  kind: "agent" | "room"
  members?: Member[]
  team?: TeamSettings
  attention?: "approval" | "question" | "goal" | "model"
  name: string
  instructions: string
  model?: string // "" inherits
  effort?: string // "" inherits
  role?: string // "builder" for Builder; absent on other bots and rooms
  hue?: string // a bot's colour, one of hues in bot-color.ts; absent on rooms, teams and older servers
  engine?: Engine // absent on rooms, teams and older servers, where every bot runs on Claude Code
  effective?: Effective // its values in its direct chat; absent on rooms
  configDir?: string // a bot's own Claude Code folder; absent on rooms and older servers
  noCompact?: boolean // the bot's engine lists no /compact, so the chat menu doesn't offer it
  openQuestions?: number
  incomingHandoffs?: number // on a team: the tasks in its inbox that wait for its lead
  createdAt: number
  updatedAt: number
  running: boolean
  chatTurn?: boolean // whether Stop turn has a turn to stop in the chat; absent on older servers
  tasks: BackgroundTask[]
}

// A file to send: its content in base64 and its name on the user's device.
export type OutgoingFile = { data: string; name: string }

// A background shell, monitor or subagent that a bot runs between turns.
export type BackgroundTask = { id: string; description: string; bot?: string; botId?: string }

// reactions are the user's emoji on a message, in the order of REACTIONS.
// media are the stored file names; names and sizes are each file's display name and bytes, in
// the same order. Messages sent before files had names have only media.
export type UserBody = {
  text: string
  media?: string[]
  names?: string[]
  sizes?: number[]
  reactions?: string[]
  answers?: string[]
}
export type BotBody = {
  text: string
  media?: string[]
  names?: string[]
  sizes?: number[]
  fallback: boolean
  needsReply?: boolean
  question?: string // the one-line question, when it has one
  questionState?: QuestionState
  answeredBy?: string
  closedAt?: number
  speakerId?: string
  speakerName?: string
  reactions?: string[]
  model?: string // what the turn that wrote it asked for
  modelId?: string // what Claude Code reported running
  effort?: string
  routine?: string // the routine of the event run that posted it; absent for other turns
}
export type AgentBody = {
  direction: "in" | "out"
  peerId: string
  peerName: string
  text: string
  priority: boolean
  held?: boolean
  reactions?: string[]
}
export type EventBody = {
  type: string
  text?: string
  from?: string
  to?: string
  botId?: string
  // An "event-run" line: the run (its turn id), its routine and trigger, and its status in words.
  run?: string
  routineId?: string
  routine?: string
  trigger?: string
  status?: string
  ended?: boolean
}
export type ActivityBody = {
  bot?: string
  botId?: string
  tool: string
  summary: string
  status: "running" | "done" | "error"
  subagent: boolean
  output?: string
  diff?: ActivityDiff // Edit and Write; absent on older entries
}
// ActivityDiff is what an Edit or Write call changed. A truncated diff was too large to store and
// has only its counts.
export type ActivityDiff = { added: number; removed: number; truncated?: boolean; hunks?: DiffHunk[] }
// DiffHunk is one hunk of a unified diff. Each line starts with " ", "-", "+" or "\".
export type DiffHunk = { oldStart: number; oldLines: number; newStart: number; newLines: number; lines: string[] }
export type ApprovalBody = {
  bot?: string
  botId?: string
  tool: string
  input: unknown
  status: "pending" | "allowed" | "denied" | "expired"
  decision?: Decision
  decidedOn?: string // the paired phone that decided; absent for the computer
  expiry?: "limit" | "turn-ended" | "restart" // why an expired card expired; absent on older cards
  run?: string // the routine and the trigger of the event run that asks; absent for other turns
}
export type Decision = "once" | "always" | "deny"

type EntryBase = {
  id: string
  botId: string
  seq: number
  rev: number
  turnId: string
  createdAt: number
}
export type Entry =
  | (EntryBase & { kind: "user"; body: UserBody })
  | (EntryBase & { kind: "bot"; body: BotBody })
  | (EntryBase & { kind: "event"; body: EventBody })
  | (EntryBase & { kind: "activity"; body: ActivityBody })
  | (EntryBase & { kind: "approval"; body: ApprovalBody })
  | (EntryBase & { kind: "agent"; body: AgentBody })

export type Memory = {
  id: string
  scope: "agent" | "user" | "team"
  tier: "profile" | "log" | "note"
  fact: string
  learnedBy: string
  createdAt: number
}

export type Routine = {
  id: string
  botId: string
  name: string
  prompt: string
  schedule: string
  enabled: boolean
  nextRunAt: number | null
  lastRunAt: number | null
  lastRunBy: string
  createdAt: number
  limits: RoutineLimits
  // triggerUrl is whether the routine has a trigger URL; its token never comes back from the server.
  triggerUrl: boolean
  githubTriggers: GitHubTrigger[]
}

export type GitHubCategory = "pull_request" | "issue" | "release"

// GitHubFilter is one filter row of a GitHub trigger; field and op are the server's names, such
// as "base_branch" and "is_one_of".
export type GitHubFilter = { field: string; op: string; value: string }

// GitHubTriggerSpec is a new GitHub trigger; action "" is any action of the category.
export type GitHubTriggerSpec = {
  repo: string
  category: GitHubCategory
  action: string
  filters: GitHubFilter[]
  skipMine: boolean
  skipBots: boolean
}

// GitHubTrigger is a saved GitHub trigger. state is the state of the repository's polls, such
// as "Checked 08:41" or why the last poll failed; note warns that some events may be missed.
export type GitHubTrigger = GitHubTriggerSpec & {
  id: string
  routineId: string
  createdAt: number
  state: string
  filteredToday: number
  note: string
}

// RoutineLimits bound each event run of a routine; 0 turns a limit off.
export type RoutineLimits = { maxTurns: number; maxBudgetUsd: number; allowGrants: boolean }

// RoutineRun is one row of a routine's run history: an event run, or an event that the hourly
// limit skipped (skipped, with no run to open). Times are Unix milliseconds.
export type RoutineRun = {
  id: string
  botId: string
  routineId: string
  routine: string
  trigger: string
  status: string
  ended: boolean
  skipped: boolean
  createdAt: number
  startedAt: number | null
  finishedAt: number | null
}

// RunTranscript is one page of an event run's transcript; prompt, the message the run started
// with, comes on the first page only.
export type RunTranscript = { run: RoutineRun; prompt?: string; entries: Entry[] }

// RoutineText is what the user types for a routine.
export type RoutineText = { name: string; prompt: string; schedule: string }

export type Artifact = {
  id: string
  kind: ArtifactKind
  title: string
  content?: string // only when the artifact is read by id
  authorId: string // a bot id, or "user"
  tags: string[]
  links: string[]
  createdAt: number
  updatedAt: number
}

// A skill is shared by all bots, or in one bot's own layer ("bot"). replaced marks a shared skill
// that the bot's own skill with the same id hides from that bot.
export type Skill = {
  id: string
  name: string
  description: string
  body?: string
  layer: "shared" | "bot"
  replaced?: boolean
}

export type Goal = {
  id: string
  teamId: string
  text: string
  // incoming and later are in the inbox; queued is planned; active and paused are Now;
  // delivered is done and waits for approval; done is approved; declined is pushed back.
  state: "active" | "delivered" | "paused" | "done" | "ended" | "queued" | "incoming" | "later" | "declined" | "stopped"
  budget: number
  used: number
  queuePos: number // 1-based place in the queue; 0 unless queued
  createdAt: number
  // Where the task came from: the user, another team (or the user for it), or a member.
  origin?: "user" | "handoff" | "proposal"
  fromTeamId?: string
  fromBotId?: string
  fromGoalId?: string
  brief?: string
  artifactIds?: string[]
  intakeNote?: string // the lead's latest question, deferral note or push-back reason
  askedAt?: number // >0 while a question waits for the sender's answer
  askRounds?: number
  depth?: number
  needsUser?: boolean // only the user decides on it now
  missedAt?: number // ms when the lead's decision time ran out
  decisionMs?: number // decision time counted so far
  pinned?: boolean
  // dismissedAt is when the sender put this sent task away; it then shows under Earlier.
  dismissedAt?: number
  laterUntil?: number // ms when a deferred task returns to the inbox
  passes?: number
  passedBy?: string // "Passed to Dev by Product Lead"
  waitsOnItemId?: string // the sender's step that waits on it
}

export type Item = {
  id: string
  teamId: string
  goalId: string
  title: string
  brief: string
  acceptance: string
  state: "todo" | "doing" | "review" | "done" | "blocked" | "dropped"
  ownerId: string
  reviewerId: string
  dependsOn: string[]
  result: string
  note: string
  reviewRounds: number
  createdAt?: number
  updatedAt: number
  // The change request the owner works on: the latest, while no submission came after it.
  latestChange?: { round: number; by: string; at: number; text: string }
  eventCount?: number
  historyFrom?: number // set when the item is older than its history
}

// Board is a team's Now task, or its latest one, with the task's steps, the team's other
// tasks by state, and the names of the teams they came from or went to.
export type Board = {
  goal: Goal | null
  items: Item[]
  handedOver?: Goal[] // the tasks this team sent in the last 30 days, newest first
  inbox?: Goal[] // tasks that wait for the lead's decision, oldest first
  plan?: Goal[] // taken tasks, in order
  done?: Goal[] // closed tasks that wait for approval
  stopped?: Goal[] // stopped tasks, newest first; reopening returns one to the inbox
  offTask?: OffTask // the team's turns on no task in the last hour
  budget?: Budget // the team's turns today against its daily limit
  teams: Record<string, string>
}

// NeedsYouItem is one thing only the user can settle: a result to approve, a decision a
// lead missed, a task asked about or passed on too often, or an open question.
export type NeedsYouItem = {
  kind: "approve" | "missed" | "stuck" | "question" | "budget_warning" | "budget_reached"
  chatId: string
  goalId?: string
  entryId: string
  text: string
  lead?: string
  reason?: string
  at: number
}

// OffTaskTurn is a team's turn that was on no task: who ran it, when, and its first line.
export type OffTaskTurn = { turnId: string; botId: string; botName: string; startedAt: number; firstLine: string }
export type OffTask = { count: number; turns: OffTaskTurn[] }

// NewTask is a task the user sends a team; startNow puts it at the top of the plan.
export type NewTask = { text: string; brief?: string; artifactIds?: string[]; startNow?: boolean }

// Connector is an external MCP server. The API never returns its tokens or headers.
export type Connector = {
  name: string
  url: string
  bots: string[]
  status: "static" | "connected" | "needs-sign-in" | "expired"
}

export type ServerEvent =
  | { type: "entry"; botId: string; entry: Entry }
  | { type: "run-entry"; botId: string; entry: Entry } // shown only in its event run's transcript
  | { type: "state"; botId: string; running: boolean; chatTurn?: boolean }
  | { type: "tasks"; botId: string; tasks: BackgroundTask[] }
  | { type: "bots" }
  | { type: "pause"; pausedUntil?: string }
  | { type: "drain"; draining: boolean }
  | { type: "restart"; state: "waiting" | "cancelled" | "expired" | "restarting" }
  | { type: "pair" }
  | { type: "planWindows"; planWindows: PlanWindow[] }

// BotSpend is what a bot's turns cost in a period, in US dollars at list price, the helpers they
// started and the tokens they used. The cost is 0 when the bot's engine reports none.
export type BotSpend = { botId: string; costUsd: number; helpers: number; tokens: number }

// ApiError is a request that failed, with its HTTP status.
export class ApiError extends Error {
  readonly status: number
  constructor(message: string, status: number) {
    super(message)
    this.status = status
  }
}

// isNotFound tells whether an error is the server's 404.
export function isNotFound(e: unknown): boolean {
  return e instanceof ApiError && e.status === 404
}

async function request<T>(method: string, path: string, body?: unknown): Promise<T> {
  const res = await fetch(path, {
    method,
    headers: body === undefined ? undefined : { "Content-Type": "application/json" },
    body: body === undefined ? undefined : JSON.stringify(body),
  })
  if (res.status === 401) keyLost()
  if (!res.ok) {
    let message = `${method} ${path} failed with ${res.status}`
    try {
      const data = (await res.json()) as { error?: string }
      if (data.error) message = data.error
    } catch {
      // The body is not JSON; keep the status message.
    }
    throw new ApiError(errorMessage(message), res.status)
  }
  if (res.status === 204) return undefined as T
  return (await res.json()) as T
}

// Session is what the server knows of this browser: phone is true for a paired phone, with its
// scope and name; lost is a phone whose session no longer works, which pairs again. On the
// computer, key says whether the browser has Handful's key, which writes need; keyFile is the
// file that holds it, when it doesn't.
export type Session = {
  phone: boolean
  scope?: Scope
  device?: string
  lost?: boolean
  key?: boolean
  keyFile?: string
}

// keyLost runs when a write gets 401: the browser's key is gone or the server's changed.
let keyLost = () => {}

// onKeyLost sets what runs when a write gets 401.
export function onKeyLost(fn: () => void) {
  keyLost = fn
}

// session asks the server for this browser's session; a 401 is a phone without one.
async function session(): Promise<Session> {
  const res = await fetch("/api/session")
  if (res.status === 401) return { phone: true, lost: true }
  if (!res.ok) throw new Error(`GET /api/session failed with ${res.status}`)
  return (await res.json()) as Session
}

// PairRequest is a phone that typed a working code and waits for the user's decision.
export type PairRequest = { id: string; name: string; scope: Scope; pairedBy?: string; expiresAt: number }

// PhoneAccess is Settings › Phones: whether the phone address is open, its settings, the open
// pairing code, the waiting pair request and a pause after wrong codes (all times in ms).
export type PhoneAccess = {
  on: boolean
  addr: string
  proxy: Proxy
  hosts: string[]
  teamDomain: string
  aud: string
  pairing: { codeExpiresAt?: number; scope?: Scope; request?: PairRequest; lockedUntil?: number }
}

// PhoneSession is a paired phone in the Phones list.
export type PhoneSession = {
  id: string
  name: string
  scope: Scope
  pairedBy?: string
  createdAt: number
  lastSeenAt: number
  revokedAt?: number
}

export const api = {
  listBots: () => request<Bot[]>("GET", "/api/bots"),
  version: () => request<ServerVersion>("GET", "/api/version"),
  // session says whether this browser is a paired phone.
  session,
  // saveKey gives this browser Handful's key, pasted from the key file; a wrong key throws.
  saveKey: (key: string) => request<void>("POST", "/api/key", { key }),
  phone: () => request<PhoneAccess>("GET", "/api/phone"),
  phoneOn: (on: { proxy: Proxy; hosts: string[]; teamDomain?: string; aud?: string }) =>
    request<PhoneAccess>("POST", "/api/phone/on", on),
  phoneOff: () => request<void>("POST", "/api/phone/off", {}),
  startPairing: (scope: Scope) =>
    request<{ code: string; pairing: PhoneAccess["pairing"] }>("POST", "/api/phone/pairing", { scope }),
  setPairingScope: (scope: Scope) => request<PhoneAccess["pairing"]>("PATCH", "/api/phone/pairing", { scope }),
  decidePairing: (id: string, decision: "allow" | "deny") =>
    request<void>("POST", `/api/phone/pairing/${encodeURIComponent(id)}`, { decision }),
  phoneSessions: () => request<PhoneSession[]>("GET", "/api/phone/sessions"),
  revokePhone: (id: string) => request<void>("DELETE", `/api/phone/sessions/${encodeURIComponent(id)}`),
  revokeAllPhones: () => request<void>("DELETE", "/api/phone/sessions"),
  // The phone's own pairing: it sends the typed code, then asks until the computer decides.
  pair: (code: string, deviceName: string) => request<{ state: string }>("POST", "/pair", { code, deviceName }),
  pairStatus: () => request<{ state: "waiting" | "approved" | "denied" }>("GET", "/pair-status"),
  settings: () => request<SettingsView>("GET", "/api/settings"),
  // The welcome notice after the data moved to ~/.handful shows until the user closes it.
  moveNotice: () => request<{ show: boolean }>("GET", "/api/move-notice"),
  closeMoveNotice: () => request<void>("POST", "/api/move-notice/close", {}),
  // A null value removes the key from config.json, so its default applies.
  patchSettings: (patch: Partial<Record<Key, Plain | null>>) => request<SettingsView>("PATCH", "/api/settings", patch),
  resetSettingsFile: () => request<SettingsView>("PUT", "/api/settings/file", {}),
  restart: (when: "now" | "idle") => request<ServerVersion>("POST", "/api/restart", { when }),
  // Cancels a waiting settings restart; the updater's own wait stays.
  cancelRestart: () => request<unknown>("DELETE", "/api/restart"),
  reorderBots: (ids: string[]) => request<void>("PUT", "/api/bots/order", { ids }),
  createBot: (name: string, instructions: string, values: { model?: string; effort?: string; engine?: Engine } = {}) =>
    request<Bot>("POST", "/api/bots", { name, instructions, ...values }),
  engines: () => request<Engines>("GET", "/api/engines"),
  defaults: () => request<Defaults>("GET", "/api/defaults"),
  createRoom: (name: string, instructions: string, memberIds: string[]) =>
    request<Bot>("POST", "/api/rooms", { name, instructions, memberIds }),
  setRoomMembers: (id: string, memberIds: string[]) => request<Bot>("PUT", `/api/rooms/${id}/members`, { memberIds }),
  createTeam: (team: { name: string; instructions: string; memberIds: string[]; leadId: string; agreement: string }) =>
    request<Bot>("POST", "/api/teams", team),
  updateTeam: (id: string, patch: Partial<TeamSettings>) => request<Bot>("PATCH", `/api/teams/${id}`, patch),
  board: (id: string) => request<Board>("GET", `/api/teams/${id}/board`),
  extendGoal: (id: string, turns: number) => request<Goal>("POST", `/api/goals/${id}/extend`, { turns }),
  startNextGoal: (teamId: string) => request<Goal>("POST", `/api/teams/${teamId}/goal-queue/start`, {}),
  handOver: (toTeamId: string, h: { fromTeamId?: string; text: string; brief?: string; artifactIds?: string[] }) =>
    request<Goal>("POST", `/api/teams/${toTeamId}/handoffs`, h),
  userTask: (teamId: string, t: NewTask) => request<Goal>("POST", `/api/teams/${teamId}/tasks`, t),
  orderPlan: (teamId: string, order: string[]) => request<void>("POST", `/api/teams/${teamId}/plan`, { order }),
  // position is the place in the plan, from 1; 0 is the end.
  takeTask: (id: string, position = 0) => request<Goal>("POST", `/api/tasks/${id}/take`, { position }),
  pushBack: (id: string, text: string) => request<Goal>("POST", `/api/tasks/${id}/push-back`, { text }),
  answerTask: (id: string, text: string) => request<Goal>("POST", `/api/tasks/${id}/answer`, { text }),
  pinTask: (id: string, pinned: boolean) => request<Goal>(pinned ? "POST" : "DELETE", `/api/tasks/${id}/pin`, {}),
  stopTask: (id: string) => request<Goal>("POST", `/api/tasks/${id}/stop`, {}),
  reopenTask: (id: string) => request<Goal>("POST", `/api/tasks/${id}/reopen`, {}),
  withdrawTask: (id: string) => request<Goal>("POST", `/api/tasks/${id}/withdraw`, {}),
  // dismissSent puts away a task the team sent that the other team pushed back.
  dismissSent: (id: string) => request<Goal>("POST", `/api/tasks/${id}/dismiss`, {}),
  // dismissOffTask puts away the team's turns on no task up to now; later ones count again.
  dismissOffTask: (teamId: string) => request<unknown>("POST", `/api/teams/${teamId}/off-task/dismiss`, {}),
  approveTask: (id: string) => request<Goal>("POST", `/api/tasks/${id}/approve`, {}),
  changesTask: (id: string, text: string) => request<Goal>("POST", `/api/tasks/${id}/changes`, { text }),
  // A task's history: the decisions on it and its steps' events, oldest first.
  taskEvents: (id: string) => request<ItemEvent[]>("GET", `/api/tasks/${id}/events`),
  needsYou: () => request<NeedsYouItem[]>("GET", "/api/needs-you"),
  // makeTask makes a task of turns on no task; the team takes it at once.
  makeTask: (teamId: string, t: { text: string; brief?: string; turnIds: string[] }) =>
    request<Goal>("POST", `/api/teams/${teamId}/tasks/from-turns`, t),
  // waitForBudget hides a team's budget_reached item until midnight.
  waitForBudget: (teamId: string) => request<Budget>("POST", `/api/teams/${teamId}/budget/wait`, {}),
  updateBot: (
    id: string,
    patch: { name?: string; instructions?: string; model?: string; effort?: string; hue?: string; engine?: Engine },
  ) => request<Bot>("PATCH", `/api/bots/${id}`, patch),
  deleteBot: (id: string) => request<void>("DELETE", `/api/bots/${id}`),
  entries: (id: string, afterRev: number) =>
    request<{ entries: Entry[] }>("GET", `/api/bots/${id}/entries?after=${afterRev}`).then((r) => r.entries),
  // searchEntries returns a chat's messages that contain q, newest first; more says that older
  // ones match too.
  searchEntries: (id: string, q: string) =>
    request<{ entries: Entry[]; more: boolean }>("GET", `/api/bots/${id}/search?q=${encodeURIComponent(q)}`),
  // entry returns one entry of a chat; an entry of another chat, or none, is a 404.
  entry: (id: string, entryId: string) =>
    request<Entry>("GET", `/api/bots/${id}/entries/${encodeURIComponent(entryId)}`),
  // entryWindow returns a chat's newest limit entries, below seq before when given, in chat order.
  entryWindow: (id: string, limit: number, before?: number) =>
    request<{ entries: Entry[] }>(
      "GET",
      `/api/bots/${id}/entries?limit=${limit}${before === undefined ? "" : `&before=${before}`}`,
    ).then((r) => r.entries),
  // Each file is its base64-encoded content and its name. clientNonce names the draft: a send of
  // the same draft again, after an error, stores the message once (send.ts, draftNonce).
  send: (id: string, text: string, clientNonce: string, files: OutgoingFile[] = [], answers: string[] = []) =>
    request<{ turnId: string; duplicate: boolean }>("POST", `/api/bots/${id}/messages`, {
      text,
      media: files.map((f) => f.data),
      names: files.map((f) => f.name),
      clientNonce,
      ...(answers.length > 0 && { answers }),
    }),
  itemEvents: (id: string) => request<ItemEvent[]>("GET", `/api/items/${id}/events`),
  waiting: () => request<Waiting>("GET", "/api/questions"),
  chatQuestions: (id: string) => request<OpenQuestion[]>("GET", `/api/bots/${id}/questions`),
  dismissQuestion: (entryId: string) => request<Entry>("POST", `/api/entries/${entryId}/dismiss`, {}),
  reopenQuestion: (entryId: string) => request<Entry>("POST", `/api/entries/${entryId}/reopen`, {}),
  mediaUrl: (name: string) => `/api/media/${encodeURIComponent(name)}`,
  interrupt: (id: string) => request<{ stopped: boolean }>("POST", `/api/bots/${id}/interrupt`, {}),
  stopTurn: (id: string) => request<{ stopped: boolean }>("POST", `/api/bots/${id}/stop-turn`, {}),
  clearContext: (id: string) => request<void>("POST", `/api/bots/${id}/clear`, {}),
  compactContext: (id: string) => request<{ queued: number }>("POST", `/api/bots/${id}/compact`, {}),
  memory: (id: string) => request<Memory[]>("GET", `/api/bots/${id}/memory`),
  addMemory: (id: string, fact: { scope: Memory["scope"]; tier: Memory["tier"]; fact: string }) =>
    request<void>("POST", `/api/bots/${id}/memory`, fact),
  deleteMemory: (id: string) => request<void>("DELETE", `/api/memory/${id}`),
  routines: (id: string) => request<Routine[]>("GET", `/api/bots/${id}/routines`),
  createRoutine: (botId: string, routine: RoutineText) =>
    request<Routine>("POST", `/api/bots/${botId}/routines`, routine),
  updateRoutine: (id: string, patch: Partial<RoutineText> & { enabled?: boolean; limits?: RoutineLimits }) =>
    request<Routine>("PATCH", `/api/routines/${id}`, patch),
  // runRoutine runs a routine now; text, when not blank, makes the run an event run.
  runRoutine: (id: string, text = "") =>
    request<{ turnId: string }>("POST", `/api/routines/${id}/run`, text.trim() ? { text } : {}),
  deleteRoutine: (id: string) => request<void>("DELETE", `/api/routines/${id}`),
  // newRoutineToken gives a routine a trigger URL with a new token; this answer is the only one
  // that holds the token.
  newRoutineToken: (id: string) => request<{ token: string }>("POST", `/api/routines/${id}/token`, {}),
  deleteRoutineToken: (id: string) => request<void>("DELETE", `/api/routines/${id}/token`),
  addGitHubTrigger: (id: string, spec: GitHubTriggerSpec) =>
    request<GitHubTrigger>("POST", `/api/routines/${id}/github-triggers`, spec),
  deleteGitHubTrigger: (id: string, trigger: string) =>
    request<void>("DELETE", `/api/routines/${id}/github-triggers/${trigger}`),
  routineRuns: (id: string) => request<RoutineRun[]>("GET", `/api/routines/${id}/runs`),
  // run returns an event run with its entries after the seq after, at most RUN_PAGE of them.
  run: (id: string, after = 0) => request<RunTranscript>("GET", `/api/runs/${id}${after ? `?after=${after}` : ""}`),
  stopRun: (id: string) => request<{ stopped: boolean }>("POST", `/api/runs/${id}/stop`, {}),
  skills: () => request<Skill[]>("GET", "/api/skills"),
  skill: (id: string) => request<Skill>("GET", `/api/skills/${id}`),
  deleteSkill: (id: string) => request<void>("DELETE", `/api/skills/${id}`),
  botSkills: (id: string) => request<Skill[]>("GET", `/api/bots/${id}/skills`),
  botSkill: (id: string, skill: string) => request<Skill>("GET", `/api/bots/${id}/skills/${skill}`),
  deleteBotSkill: (id: string, skill: string) => request<void>("DELETE", `/api/bots/${id}/skills/${skill}`),
  artifacts: (filter: ArtifactFilter) => request<Artifact[]>("GET", artifactsPath(filter)),
  artifact: (id: string) => request<Artifact>("GET", `/api/artifacts/${encodeURIComponent(id)}`),
  deleteArtifact: (id: string) => request<void>("DELETE", `/api/artifacts/${encodeURIComponent(id)}`),
  grants: (id: string) => request<string[]>("GET", `/api/bots/${id}/grants`),
  usage: (id: string) => request<Usage>("GET", `/api/bots/${id}/usage`),
  planWindows: () => request<PlanWindow[]>("GET", "/api/plan-windows"),
  spend: (period: Period) => request<BotSpend[]>("GET", `/api/spend?period=${period}`),
  revokeGrant: (id: string, tool: string) =>
    request<void>("DELETE", `/api/bots/${id}/grants/${encodeURIComponent(tool)}`),
  connectors: () => request<Connector[]>("GET", "/api/connectors"),
  connect: (name: string) => request<{ url: string }>("POST", `/api/connectors/${name}/connect`, {}),
  disconnect: (name: string) => request<void>("DELETE", `/api/connectors/${name}/token`),
  resolveApproval: (entryId: string, decision: Decision) =>
    request<void>("POST", `/api/approvals/${entryId}`, { decision }),
  react: (entryId: string, emoji: string, on: boolean) =>
    request<Entry>("POST", `/api/entries/${entryId}/reactions`, { emoji, on }),
}

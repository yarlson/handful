import {
  memo,
  useCallback,
  useEffect,
  useImperativeHandle,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  type KeyboardEvent,
  type ReactNode,
  type Ref,
} from "react"
import Markdown, { type Components } from "react-markdown"
import remarkBreaks from "remark-breaks"
import remarkGfm from "remark-gfm"
import {
  AlertTriangle,
  ArrowDownLeft,
  ArrowDown,
  ArrowUp,
  ArrowUpRight,
  BotIcon,
  Check,
  ChevronRight,
  FilePen,
  FileText,
  Globe,
  Link as LinkIcon,
  Loader2,
  Lock,
  Paperclip,
  Play,
  RotateCw,
  Search,
  SmilePlus,
  ShieldCheck,
  ShieldQuestion,
  ShieldX,
  Sparkles,
  Square,
  Terminal,
  TerminalSquare,
  Wrench,
  X,
} from "lucide-react"
import { api, type BackgroundTask, type Bot, type Decision, type Entry, type Member, type Skill } from "@/lib/api"
import {
  applyCompletion,
  findMentionQuery,
  findSlashQuery,
  matchNames,
  namedSkills,
  type MentionQuery,
  type SlashQuery,
} from "@/lib/completion"
import { Popover } from "radix-ui"
import { useNarrow } from "@/lib/narrow"
import { usePhoneSession, useRights } from "@/lib/session"
import { ALWAYS_ON_COMPUTER, decidedOn, VIEW_ONLY } from "@/lib/phones"
import { REACTIONS, toggled } from "@/lib/reactions"
import { imageHost, isExternalLink, isLocalImage } from "@/lib/links"
import { taskCommand } from "@/lib/task-command"
import { openRun } from "@/lib/runs"
import { answers, draftNonce, sendPlan } from "@/lib/send"
import { ACCEPT, attachable, fileDetails, fileSummary, isMediaFile, skippedText } from "@/lib/attachments"
import {
  endBrowse,
  historyMove,
  loadHistory,
  recordSent,
  stepBrowse,
  withStorage,
  type Browse,
  type Step,
} from "@/lib/history"
import { offeredSkills } from "@/lib/skills"
import { chatTurnRuns, escapeAction, turnStoppable } from "@/lib/escape"
import { randomId } from "@/lib/random-id"
import { sendStop } from "@/lib/stop"
import { CREATE_SETUP, setupProposal, type SetupProposal } from "@/lib/setup"
import { Badge } from "@/components/ui/badge"
import { Button, touchArea } from "@/components/ui/button"
import { Card, CardContent, CardFooter, CardHeader, CardTitle } from "@/components/ui/card"
import { Textarea } from "@/components/ui/textarea"
import { FileIcon, MessageFiles } from "@/components/media"
import { CodeBlock, CopyIcon, onMuted, TableBlock } from "@/components/code-block"
import { DiffCounts, DiffView } from "@/components/diff"
import { codeLanguage, codeText } from "@/lib/code-block"
import { changeLines, diffLines } from "@/lib/diff"
import { decisionLabel, fieldsOf, inputFields, toolTarget } from "@/lib/approval"
import { copyLabel, useCopy } from "@/components/copy"
import { BotDot } from "@/components/bot-dot"
import { useNow } from "@/components/now"
import { TeamDots } from "@/components/team-dots"
import { cn } from "@/lib/utils"
import { colorId } from "@/lib/bot-color"
import { useBotColor } from "@/components/bot-colors"
import { FALLBACK_ALIASES, Hint, openSettings } from "@/components/model"
import { postTooltip, setupLine, teamSetupLine } from "@/lib/model"
import { AnswerChip, goTo, QuestionStrip } from "@/components/questions"
import { ChatSearch } from "@/components/chat-search"
import { answersFor, questionOf, stateLabel, type Asked, type OpenQuestion } from "@/lib/questions"
import { ScrollFollower, ScrollMemory, type Intent, type Item } from "@/lib/scroll"
import { emptyText, expiryText, retryOf, type TranscriptStatus } from "@/lib/transcript"
import { postUrl } from "@/lib/place"
import { clock, daySeparators, fullDate } from "@/lib/dates"
import { offersStarts, STARTS } from "@/lib/starts"
import { Stamp } from "@/components/stamp"
import { ChatRows, fits, rangeOf, rowOffsets, rowsFor, rowWith, spanOf, type RowRange, type RowSpan } from "@/lib/rows"
import { groupKey, groupSummary } from "@/lib/tool-group"
import { KEPT_CHATS } from "@/lib/chat-windows"

const MINUTE = 60_000

// markdownComponents opens links to other sites in a new tab, so the app
// stays open. The desktop app sends such links to the default browser. An
// image from another site doesn't load: it shows as a link to it, which the
// user can open. Code blocks and tables get Copy.
const markdownComponents: Components = {
  pre: ({ node, children }) => (
    <CodeBlock code={node ? codeText(node) : ""} language={node ? codeLanguage(node) : ""}>
      {children}
    </CodeBlock>
  ),
  table: ({ node, children }) => <TableBlock node={node}>{children}</TableBlock>,
  img: ({ node: _node, src, alt, ...props }) => {
    const url = typeof src === "string" ? src : undefined
    if (isLocalImage(url, window.location.origin)) return <img src={url} alt={alt} {...props} />
    if (!url) return alt ? <span>{alt}</span> : null
    return (
      <a href={url} target="_blank" rel="noopener noreferrer" title={url}>
        {alt ? `${alt} ` : "Image "}({imageHost(url, window.location.origin)})
      </a>
    )
  },
  a: ({ node: _node, href, children, ...props }) =>
    isExternalLink(href, window.location.origin) ? (
      <a href={href} target="_blank" rel="noopener noreferrer" {...props}>
        {children}
      </a>
    ) : (
      <a href={href} {...props}>
        {children}
      </a>
    ),
}

const botPlugins = [remarkGfm]
// A user's message keeps the line breaks the user typed.
const userPlugins = [remarkGfm, remarkBreaks]

// MarkdownText renders markdown. Raw HTML in it shows as text. breaks keeps every typed line break.
export function MarkdownText({ text, breaks = false }: { text: string; breaks?: boolean }) {
  return (
    <div className="markdown text-(length:--chat-text) leading-relaxed">
      <Markdown remarkPlugins={breaks ? userPlugins : botPlugins} components={markdownComponents}>
        {text}
      </Markdown>
    </div>
  )
}

// ChatInfo is what a row shows of its chat.
type ChatInfo = Pick<Bot, "id" | "name" | "members" | "engine">

type ActivityEntry = Extract<Entry, { kind: "activity" }>

// toolIcon is the icon of a tool's kind: reads, edits, shell commands, searches, web calls and
// subagents. Any other tool, an MCP tool too, has the wrench.
function toolIcon(tool: string) {
  const className = "size-3.5 shrink-0"
  switch (tool) {
    case "Read":
      return <FileText className={className} aria-hidden />
    case "Edit":
    case "Write":
      return <FilePen className={className} aria-hidden />
    case "Bash":
      return <Terminal className={className} aria-hidden />
    case "Grep":
    case "Glob":
      return <Search className={className} aria-hidden />
    case "WebFetch":
    case "WebSearch":
      return <Globe className={className} aria-hidden />
    case "Task":
    case "Agent":
      return <BotIcon className={className} aria-hidden />
  }
  return <Wrench className={className} aria-hidden />
}

// A tool run's row keeps whether it is expanded in its chat, since a row leaves the page when
// it scrolls far from the view. A row with nothing to expand is not a button.
function ActivityRow({
  entry,
  chat,
  open,
  onToggle,
}: {
  entry: ActivityEntry
  chat: ChatInfo
  open: boolean
  onToggle: (entryId: string) => void
}) {
  const b = entry.body
  const botColor = useBotColor()
  const content = Boolean(b.output || b.diff)
  const line = (
    <>
      {content ? (
        <ChevronRight className={cn("size-3.5 shrink-0 transition-transform", open && "rotate-90")} />
      ) : (
        <span className="size-3.5 shrink-0" />
      )}
      {b.status === "running" ? (
        <Loader2 className="size-3.5 shrink-0 animate-spin" />
      ) : b.status === "error" ? (
        <X className="text-destructive size-3.5 shrink-0" />
      ) : (
        toolIcon(b.tool)
      )}
      {b.bot && <span className={cn("shrink-0 font-medium", botColor(colorId(b, chat)).text)}>{b.bot}</span>}
      <span className="text-foreground/80 shrink-0 font-medium">{b.subagent ? `↳ ${b.tool}` : b.tool}</span>
      <span className="truncate font-mono">{b.summary}</span>
      {b.diff && <DiffCounts diff={b.diff} />}
    </>
  )
  return (
    <div className={cn("text-muted-foreground text-xs", b.subagent && "ml-5")}>
      {content ? (
        <button
          type="button"
          aria-expanded={open}
          className={cn(touchArea, "hover:text-foreground flex w-full items-center gap-1.5 text-left")}
          onClick={() => onToggle(entry.id)}
        >
          {line}
        </button>
      ) : (
        <div className="flex items-center gap-1.5">{line}</div>
      )}
      {open && b.diff ? (
        <div className="mt-1 ml-5">
          {b.diff.hunks ? (
            <DiffView lines={diffLines(b.diff.hunks)} numbers />
          ) : (
            <p className="bg-muted text-foreground/70 rounded-md p-2">Diff too large to show</p>
          )}
        </div>
      ) : (
        open && b.output && <ToolOutput output={b.output} />
      )}
    </div>
  )
}

// ToolGroup is two or more tool calls in a row, folded to one line until the user opens it:
// the count of each tool, or the newest call while the group runs.
// id is the group's row key. Each call's row carries its id as data-call while the group is open.
export function ToolGroup({
  id,
  calls,
  chat,
  expanded,
  onExpand,
}: {
  id: string
  calls: ActivityEntry[]
  chat: ChatInfo
  expanded: ReadonlySet<string>
  onExpand: (key: string) => void
}) {
  const botColor = useBotColor()
  // The group opens by its row key. A chat whose rows were dropped gets new row keys when it is
  // opened again, so the key of any of its calls keeps it open.
  const key = calls.map((c) => groupKey(c.id)).find((k) => expanded.has(k)) ?? groupKey(id)
  const open = expanded.has(key)
  const g = groupSummary(calls.map((c) => c.body))
  const newest = calls[calls.length - 1].body
  return (
    <div className="text-muted-foreground text-xs">
      <button
        type="button"
        aria-expanded={open}
        className={cn(touchArea, "hover:text-foreground flex w-full items-center gap-1.5 text-left")}
        onClick={() => onExpand(key)}
      >
        <ChevronRight className={cn("size-3.5 shrink-0 transition-transform", open && "rotate-90")} />
        {g.running && (
          <>
            <Loader2 className="size-3.5 shrink-0 animate-spin" aria-hidden />
            <span className="sr-only">Running:</span>
          </>
        )}
        {newest.bot && (
          <span className={cn("shrink-0 font-medium", botColor(colorId(newest, chat)).text)}>{newest.bot}</span>
        )}
        <span className="text-foreground/80 shrink-0 font-medium">{calls.length} tool calls</span>
        {g.running ? (
          <>
            {toolIcon(newest.tool)}
            <span className="text-foreground/80 shrink-0 font-medium">{newest.tool}</span>
            <span className="truncate font-mono">{newest.summary}</span>
          </>
        ) : (
          <span className="flex min-w-0 flex-wrap items-center gap-x-2">
            {g.counts.map((c) => (
              <span key={c.tool} className="inline-flex items-center gap-1">
                {toolIcon(c.tool)}
                {c.tool} {c.count}
              </span>
            ))}
          </span>
        )}
        {g.failed > 0 && (
          <span className="text-destructive inline-flex shrink-0 items-center gap-0.5">
            <X className="size-3.5" aria-hidden />
            {g.failed} failed
          </span>
        )}
        {g.diff && <DiffCounts diff={g.diff} />}
      </button>
      {open && (
        <div className="mt-3 ml-5 flex flex-col gap-3">
          {calls.map((c) => (
            <div key={c.id} data-call={c.id}>
              <ActivityRow entry={c} chat={chat} open={expanded.has(c.id)} onToggle={onExpand} />
            </div>
          ))}
        </div>
      )}
    </div>
  )
}

// ToolOutput is a tool run's output, with Copy.
function ToolOutput({ output }: { output: string }) {
  const [state, copy] = useCopy()
  const pre = useRef<HTMLPreElement>(null)
  return (
    <div className="relative mt-1 ml-5">
      <pre
        ref={pre}
        className="bg-muted max-h-60 overflow-auto rounded-md p-2 pr-20 font-mono text-xs whitespace-pre-wrap"
      >
        {output}
      </pre>
      <Button
        size="xs"
        variant="ghost"
        className={cn(onMuted, "bg-muted text-foreground/80 absolute top-1 right-1")}
        onClick={() => copy(output, () => pre.current)}
      >
        <CopyIcon state={state} /> {copyLabel(state, "Copy")}
      </Button>
    </div>
  )
}

// phoneButton sizes an approval button: 44 px and half the row on a paired phone, and 44 px on
// any narrow window.
const phoneButton = (phone: boolean) => (phone ? "h-11 flex-1" : "max-md:h-11 max-md:flex-1")

// ApprovalCard is a tool approval. Once answered, it folds to one line: the tool, its target, the
// decision and the time. Its chat keeps whether it is open, as for a tool run.
function ApprovalCard({
  entry,
  chat,
  open,
  onToggle,
}: {
  entry: Extract<Entry, { kind: "approval" }>
  chat: ChatInfo
  open: boolean
  onToggle: (entryId: string) => void
}) {
  const [busy, setBusy] = useState(false)
  // A paired phone may allow one call or deny it, never widen what a bot may do; one paired for
  // View or Chat only reads the card.
  const phone = usePhoneSession()
  const rights = useRights()
  const [error, setError] = useState<string | null>(null)
  const b = entry.body
  const expiry = b.status === "expired" ? expiryText(b.expiry) : undefined
  const decide = async (d: Decision) => {
    setBusy(true)
    setError(null)
    try {
      await api.resolveApproval(entry.id, d)
    } catch (e) {
      setError((e as Error).message)
    } finally {
      setBusy(false)
    }
  }
  const setup = b.tool === CREATE_SETUP ? setupProposal(b.input) : null
  if (setup) {
    return (
      <Card size="sm" className="max-w-xl">
        <CardHeader>
          <CardTitle className="flex items-center gap-2 text-sm">
            <ShieldQuestion className="size-4" /> Create this setup?
            {b.status !== "pending" && (
              <Badge variant={b.status === "allowed" ? "secondary" : "outline"} className="ml-auto">
                {b.status === "allowed" ? "confirmed" : b.status === "denied" ? "cancelled" : b.status}
              </Badge>
            )}
          </CardTitle>
        </CardHeader>
        <CardContent>
          <SetupSummary setup={setup} />
          {expiry && <p className="text-muted-foreground mt-2 text-xs">{expiry}</p>}
          {error && <p className="text-destructive mt-2 text-xs">{error}</p>}
          {b.decidedOn && <p className="text-muted-foreground mt-2 text-xs">{decidedOn(b.decision, b.decidedOn)}</p>}
        </CardContent>
        {b.status === "pending" && rights.approve && (
          <CardFooter className="gap-2">
            {rights.computer && (
              <Button size="sm" disabled={busy} aria-label="Create this setup" onClick={() => void decide("once")}>
                <Check /> Create
              </Button>
            )}
            <Button
              size="sm"
              variant="ghost"
              disabled={busy}
              aria-label="Cancel this setup"
              onClick={() => void decide("deny")}
            >
              Cancel
            </Button>
          </CardFooter>
        )}
      </Card>
    )
  }
  const answered = b.status === "allowed" || b.status === "denied"
  return (
    <div>
      {answered && <ApprovalLine entry={entry} chat={chat} open={open} onToggle={onToggle} />}
      {(!answered || open) && (
        <Card size="sm" className={cn("max-w-xl", answered && "mt-1")}>
          <CardHeader>
            <CardTitle className="flex items-center gap-2 text-sm">
              <ShieldQuestion className="size-4" /> {b.bot ? `Allow ${b.bot} to use ${b.tool}?` : `Allow ${b.tool}?`}
              {b.status !== "pending" && (
                <Badge variant={b.status === "allowed" ? "secondary" : "outline"} className="ml-auto">
                  {decisionLabel(b)}
                </Badge>
              )}
            </CardTitle>
          </CardHeader>
          <CardContent>
            {b.run && <p className="text-muted-foreground mb-2 text-xs">{b.run}</p>}
            <ApprovalInput tool={b.tool} input={b.input} />
            {expiry && <p className="text-muted-foreground mt-2 text-xs">{expiry}</p>}
            {error && <p className="text-destructive mt-2 text-xs">{error}</p>}
            {b.decidedOn && <p className="text-muted-foreground mt-2 text-xs">{decidedOn(b.decision, b.decidedOn)}</p>}
          </CardContent>
          {b.status === "pending" && rights.approve && (
            <CardFooter className="gap-2 max-md:flex-wrap">
              <Button size="sm" className={phoneButton(phone)} disabled={busy} onClick={() => void decide("once")}>
                <Check /> Allow once
              </Button>
              {!phone && (
                <Button
                  size="sm"
                  variant="secondary"
                  className={phoneButton(phone)}
                  disabled={busy}
                  onClick={() => void decide("always")}
                >
                  Always allow {b.tool}
                </Button>
              )}
              <Button
                size="sm"
                variant={phone ? "outline" : "ghost"}
                className={phoneButton(phone)}
                disabled={busy}
                onClick={() => void decide("deny")}
              >
                Deny
              </Button>
              {phone && (
                <p className="text-muted-foreground flex w-full items-center gap-1.5 text-xs">
                  <Lock className="size-3.5 shrink-0" aria-hidden />
                  {ALWAYS_ON_COMPUTER}
                </p>
              )}
            </CardFooter>
          )}
        </Card>
      )}
    </div>
  )
}

// ApprovalLine is an answered approval folded to one line; a click opens or folds its card.
function ApprovalLine({
  entry,
  chat,
  open,
  onToggle,
}: {
  entry: Extract<Entry, { kind: "approval" }>
  chat: ChatInfo
  open: boolean
  onToggle: (entryId: string) => void
}) {
  const b = entry.body
  const botColor = useBotColor()
  const Mark = b.status === "allowed" ? ShieldCheck : ShieldX
  return (
    <button
      type="button"
      aria-expanded={open}
      className={cn(
        touchArea,
        "text-muted-foreground hover:text-foreground flex w-full items-center gap-1.5 text-left text-xs",
      )}
      onClick={() => onToggle(entry.id)}
    >
      <ChevronRight className={cn("size-3.5 shrink-0 transition-transform", open && "rotate-90")} />
      <Mark className="size-3.5 shrink-0" />
      {b.bot && <span className={cn("shrink-0 font-medium", botColor(colorId(b, chat)).text)}>{b.bot}</span>}
      <span className="text-foreground/80 shrink-0 font-medium">{b.tool}</span>
      <span className="min-w-0 truncate font-mono">{toolTarget(b.input)}</span>
      <span className="ml-auto shrink-0">{decisionLabel(b)}</span>
      <time
        className="shrink-0 whitespace-nowrap"
        dateTime={new Date(entry.createdAt).toISOString()}
        title={fullDate(entry.createdAt)}
      >
        {clock(entry.createdAt)}
      </time>
    </button>
  )
}

// ApprovalInput shows what a tool call will do: an Edit as a diff, a Write as added lines, a
// Bash command as code with Copy, and any other input as names and values.
function ApprovalInput({ tool, input }: { tool: string; input: unknown }) {
  const fields = fieldsOf(input) ?? {}
  const text = (key: string) => (typeof fields[key] === "string" ? fields[key] : undefined)
  const path = text("file_path")
  const command = text("command")
  const before = text("old_string")
  const after = text("new_string")
  const content = text("content")
  if (tool === "Edit" && path !== undefined && before !== undefined && after !== undefined) {
    return (
      <div className="space-y-2">
        <FilePath path={path}>{fields.replace_all === true && <Badge variant="outline">All matches</Badge>}</FilePath>
        <DiffView lines={changeLines(before, after)} />
      </div>
    )
  }
  if (tool === "Write" && path !== undefined && content !== undefined) {
    return (
      <div className="space-y-2">
        <FilePath path={path} />
        <DiffView lines={changeLines("", content)} />
      </div>
    )
  }
  if (tool === "Bash" && command !== undefined) {
    const description = text("description")
    return (
      <div className="space-y-2">
        {description && <p className="text-muted-foreground text-xs">{description}</p>}
        <PlainCode code={command} language="bash" />
      </div>
    )
  }
  return (
    <dl className="space-y-1.5 text-xs">
      {inputFields(input).map((f) => (
        <div key={f.name} className={cn(!f.block && "flex gap-2")}>
          <dt className="text-muted-foreground shrink-0 font-mono">{f.name}</dt>
          <dd className={cn("min-w-0", f.block ? "mt-1" : "font-mono [overflow-wrap:anywhere]")}>
            {f.block ? <PlainCode code={f.value} language="" /> : f.value}
          </dd>
        </div>
      ))}
    </dl>
  )
}

function FilePath({ path, children }: { path: string; children?: ReactNode }) {
  return (
    <p className="flex items-center gap-2 text-xs">
      <span className="min-w-0 font-mono [overflow-wrap:anywhere]">{path}</span>
      {children}
    </p>
  )
}

// PlainCode is text in a code block with Wrap and Copy, styled as in a post.
function PlainCode({ code, language }: { code: string; language: string }) {
  return (
    <div className="markdown text-xs">
      <CodeBlock code={code} language={language}>
        <code>{code}</code>
      </CodeBlock>
    </div>
  )
}

// SetupSummary lists everything that a setup creates, with each new bot's
// whole instructions, so that the user can read what they confirm. It has no
// scroll box of its own: nothing that the setup creates is out of sight.
function SetupSummary({ setup }: { setup: SetupProposal }) {
  const heading = "text-muted-foreground mb-1 text-xs font-medium"
  return (
    <div className="space-y-3 text-sm">
      {setup.bots.length > 0 && (
        <section>
          <h4 className={heading}>New bots</h4>
          <ul className="space-y-2">
            {setup.bots.map((bot, i) => (
              <li key={i}>
                <span className="font-medium">{bot.name}</span>
                <p className="text-muted-foreground text-xs whitespace-pre-wrap">{bot.instructions}</p>
                {setupLine(bot.model, bot.effort, FALLBACK_ALIASES) && (
                  <p className="text-muted-foreground text-xs">{setupLine(bot.model, bot.effort, FALLBACK_ALIASES)}</p>
                )}
              </li>
            ))}
          </ul>
        </section>
      )}
      {setup.teams.length > 0 && (
        <section>
          <h4 className={heading}>Teams</h4>
          <ul className="space-y-2">
            {setup.teams.map((team, i) => (
              <li key={i}>
                <span className="font-medium">{team.name}</span>, led by {team.lead}, with {team.members.join(", ")}
                {team.purpose && <p className="text-muted-foreground text-xs whitespace-pre-wrap">{team.purpose}</p>}
                {team.agreement && (
                  <p className="text-muted-foreground text-xs whitespace-pre-wrap">Agreement: {team.agreement}</p>
                )}
                {teamSetupLine(team.defaultModel, team.defaultEffort, FALLBACK_ALIASES) && (
                  <p className="text-muted-foreground text-xs">
                    {teamSetupLine(team.defaultModel, team.defaultEffort, FALLBACK_ALIASES)}
                  </p>
                )}
              </li>
            ))}
          </ul>
        </section>
      )}
      {setup.rooms.length > 0 && (
        <section>
          <h4 className={heading}>Rooms</h4>
          <ul className="space-y-2">
            {setup.rooms.map((room, i) => (
              <li key={i}>
                <span className="font-medium">{room.name}</span>, with {room.members.join(", ")}
                {room.purpose && <p className="text-muted-foreground text-xs whitespace-pre-wrap">{room.purpose}</p>}
              </li>
            ))}
          </ul>
        </section>
      )}
    </div>
  )
}

function EventLine({
  entry,
  chatId,
  retry,
}: {
  entry: Extract<Entry, { kind: "event" }>
  chatId: string
  retry?: UserEntry
}) {
  const b = entry.body
  if (b.type === "context-cleared") {
    return (
      <div className="text-muted-foreground my-2 flex items-center gap-3 text-xs">
        <span className="bg-border h-px flex-1" />
        <span>{b.text}</span>
        <span className="bg-border h-px flex-1" />
      </div>
    )
  }
  if (b.type === "model-error" || b.type === "model-mismatch") {
    const error = b.type === "model-error"
    return (
      <div
        role="alert"
        className={cn(
          "flex flex-wrap items-center justify-center gap-1.5 text-xs",
          error ? "text-destructive" : "text-attention-foreground",
        )}
      >
        <AlertTriangle className="size-3.5 shrink-0" aria-hidden />
        <span className="max-w-xl">{b.text}</span>
        {b.botId && (
          <Button size="xs" variant="outline" onClick={() => openSettings(b.botId ?? "")}>
            Open settings
          </Button>
        )}
        <span>
          <span className="opacity-60">·</span> <Stamp ms={entry.createdAt} />
        </span>
      </div>
    )
  }
  if (b.type === "event-run" && b.run) return <RunLine entry={entry} run={b.run} />
  const text = b.type === "renamed" ? `Renamed from ${b.from} to ${b.to}` : (b.text ?? b.type)
  if (b.type === "turn-failed") {
    return (
      <div className="text-destructive mx-auto flex max-w-xl flex-col items-center gap-1.5 text-xs">
        <p className="flex min-w-0 items-start gap-1.5">
          <AlertTriangle className="mt-px size-3.5 shrink-0" aria-hidden />
          <span className="min-w-0 [overflow-wrap:anywhere] whitespace-pre-wrap">
            {text} <span className="opacity-60">· </span>
            <Stamp ms={entry.createdAt} />
          </span>
        </p>
        {retry && <RetryButton chatId={chatId} failureId={entry.id} message={retry} />}
      </div>
    )
  }
  return (
    <div className="text-muted-foreground flex items-center justify-center gap-1.5 text-xs">
      <span className="max-w-xl truncate" title={text}>
        {text}
      </span>
      <span>
        <span className="opacity-60">·</span> <Stamp ms={entry.createdAt} />
      </span>
    </div>
  )
}

// RunLine is an event run's one line in its bot's chat. Its status changes in place, with the
// line's entry; Stop shows while the run runs, to a phone that may chat too.
function RunLine({ entry, run }: { entry: Extract<Entry, { kind: "event" }>; run: string }) {
  const rights = useRights()
  const [error, setError] = useState<string | null>(null)
  const text = entry.body.text ?? ""
  const stop = async () => {
    setError(null)
    try {
      await api.stopRun(run)
    } catch (e) {
      setError((e as Error).message)
    }
  }
  return (
    <div className="text-muted-foreground flex flex-col items-center gap-1 text-xs">
      <div className="flex max-w-full flex-wrap items-center justify-center gap-1.5">
        <Play className="size-3.5 shrink-0" aria-hidden />
        <span className="max-w-xl min-w-0 truncate" title={text}>
          {text}
        </span>
        <span>
          <span className="opacity-60">·</span> <Stamp ms={entry.createdAt} />
        </span>
        <Button size="xs" variant="outline" onClick={() => openRun(run)}>
          Open run
        </Button>
        {!entry.body.ended && rights.send && (
          <Button size="xs" variant="outline" onClick={() => void stop()}>
            <Square /> Stop
          </Button>
        )}
      </div>
      {error && (
        <p role="alert" className="text-destructive">
          {error}
        </p>
      )}
    </div>
  )
}

type UserEntry = Extract<Entry, { kind: "user" }>

// RetryButton sends the message that started a failed turn again, with its text and its
// attachments, as a new message. The failure names the send, so a second click after an error
// stores the message once.
function RetryButton({ chatId, failureId, message }: { chatId: string; failureId: string; message: UserEntry }) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const retry = async () => {
    setBusy(true)
    setError(null)
    try {
      const files = await Promise.all(
        (message.body.media ?? []).map(async (stored, i) => {
          const name = message.body.names?.[i] ?? ""
          const res = await fetch(api.mediaUrl(stored))
          if (!res.ok) throw new Error(`Could not load the attachment ${name || stored}: HTTP ${res.status}.`)
          return { data: await readBase64(await res.blob(), stored), name }
        }),
      )
      await api.send(chatId, message.body.text, `retry-${failureId}`, files)
    } catch (e) {
      setError((e as Error).message)
    } finally {
      setBusy(false)
    }
  }
  return (
    <>
      <Button size="sm" variant="outline" className="text-foreground" disabled={busy} onClick={() => void retry()}>
        {busy ? <Loader2 className="animate-spin" /> : <RotateCw />} Retry
      </Button>
      {error && <p role="alert">{error}</p>}
    </>
  )
}

function taskLabel(t: BackgroundTask) {
  return t.bot ? `${t.bot}: ${t.description}` : t.description
}

// CopyButton copies a message's markdown and shows the result for a moment. On a desktop it
// stays hidden until its message is hovered or focused; on a touch screen it shows at rest.
function CopyButton({ text }: { text: string }) {
  const [state, copy] = useCopy()
  const button = useRef<HTMLButtonElement>(null)
  const label = copyLabel(state, "Copy message")
  return (
    <Button
      ref={button}
      size="icon-xs"
      variant="ghost"
      aria-label={label}
      title={label}
      className={cn(
        "text-muted-foreground opacity-0 transition-opacity group-focus-within/message:opacity-100 group-hover/message:opacity-100 focus-visible:opacity-100 pointer-coarse:opacity-100",
        state !== "idle" && "opacity-100",
      )}
      onClick={() => copy(text, () => button.current?.closest(".group\\/message")?.querySelector(".markdown"))}
    >
      <CopyIcon state={state} />
    </Button>
  )
}

// LinkButton copies the link to a message, which opens its chat and shows the message. It shows
// like CopyButton.
function LinkButton({ chat, entryId }: { chat: string; entryId: string }) {
  const [state, copy] = useCopy()
  const label = copyLabel(state, "Copy link")
  return (
    <Button
      size="icon-xs"
      variant="ghost"
      aria-label={label}
      title={label}
      className={cn(
        "text-muted-foreground opacity-0 transition-opacity group-focus-within/message:opacity-100 group-hover/message:opacity-100 focus-visible:opacity-100 pointer-coarse:opacity-100",
        state !== "idle" && "opacity-100",
      )}
      onClick={() => copy(postUrl(location.origin, chat, entryId))}
    >
      {state === "idle" ? <LinkIcon /> : <CopyIcon state={state} />}
    </Button>
  )
}

// Reactions shows the user's reactions on a message as chips, with a picker
// to add one. A click on a chip removes it. The message updates when the
// server sends the changed entry; reactions never wake a bot.
function Reactions({
  entry,
  reactions,
  copyText,
}: {
  entry: Pick<Entry, "id" | "botId">
  reactions?: string[]
  copyText?: string
}) {
  const entryId = entry.id
  const [open, setOpen] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const rights = useRights()
  const set = async (emoji: string) => {
    setOpen(false)
    setError(null)
    try {
      await api.react(entryId, emoji, toggled(reactions, emoji))
    } catch (e) {
      setError((e as Error).message)
    }
  }
  return (
    <div className="flex flex-wrap items-center gap-1">
      {reactions?.map((emoji) =>
        rights.send ? (
          <Button
            key={emoji}
            size="xs"
            variant="outline"
            aria-pressed
            aria-label={`Your ${emoji} reaction. Remove it`}
            title={`Your ${emoji} reaction. Click to remove it`}
            className="rounded-full"
            onClick={() => void set(emoji)}
          >
            {emoji}
          </Button>
        ) : (
          <span key={emoji} className="rounded-full border px-2 text-xs leading-6">
            <span aria-hidden>{emoji}</span>
            <span className="sr-only">Your {emoji} reaction</span>
          </span>
        ),
      )}
      {copyText && <CopyButton text={copyText} />}
      <LinkButton chat={entry.botId} entryId={entryId} />
      {rights.send && (
        <Popover.Root open={open} onOpenChange={setOpen}>
          <Popover.Trigger asChild>
            <Button
              size="icon-xs"
              variant="ghost"
              aria-label="Add reaction"
              title="Add reaction"
              className={cn(
                "text-muted-foreground opacity-0 transition-opacity group-focus-within/message:opacity-100 group-hover/message:opacity-100 focus-visible:opacity-100",
                open && "opacity-100",
              )}
            >
              <SmilePlus />
            </Button>
          </Popover.Trigger>
          <Popover.Portal>
            <Popover.Content
              sideOffset={4}
              aria-label="Reactions"
              className="bg-popover text-popover-foreground z-50 flex gap-0.5 rounded-lg border p-1 shadow-md"
            >
              {REACTIONS.map((emoji) => {
                const on = reactions?.includes(emoji) ?? false
                return (
                  <Button
                    key={emoji}
                    size="icon-sm"
                    variant={on ? "secondary" : "ghost"}
                    aria-pressed={on}
                    aria-label={on ? `Remove ${emoji} reaction` : `React with ${emoji}`}
                    className="text-base"
                    onClick={() => void set(emoji)}
                  >
                    {emoji}
                  </Button>
                )
              })}
            </Popover.Content>
          </Popover.Portal>
        </Popover.Root>
      )}
      {error && <span className="text-destructive text-xs">{error}</span>}
    </div>
  )
}

function AgentMessage({ entry }: { entry: Extract<Entry, { kind: "agent" }> }) {
  const b = entry.body
  const incoming = b.direction === "in"
  const botColor = useBotColor()
  return (
    <div
      id={`entry-${entry.id}`}
      tabIndex={-1}
      className={cn("group/message flex flex-col rounded-md outline-none", incoming ? "items-start" : "items-end")}
    >
      <Card size="sm" className="max-w-[75%] gap-0 px-3.5 py-2">
        <div className="text-muted-foreground mb-1 flex items-center gap-1.5 text-xs">
          {incoming ? <ArrowDownLeft className="size-3.5" /> : <ArrowUpRight className="size-3.5" />}
          {incoming ? "From" : "To"} <span className={cn("font-semibold", botColor(b.peerId).text)}>{b.peerName}</span>{" "}
          · <Stamp ms={entry.createdAt} />
          {b.priority && !b.held && <Badge variant="secondary">priority</Badge>}
          {b.held && <Badge variant="outline">next turn</Badge>}
        </div>
        <MarkdownText text={b.text} />
      </Card>
      {b.text && <Reactions entry={entry} reactions={b.reactions} copyText={b.text} />}
    </div>
  )
}

export function EntryView({
  entry,
  chat,
  skillIds,
  onAnswer,
  expanded = false,
  onExpand = () => {},
  retry,
}: {
  entry: Entry
  chat: ChatInfo
  // skillIds are the skills that the chat offers; a user's message shows those it names.
  skillIds: string[]
  onAnswer?: (q: Asked) => void
  // expanded says a tool run's output is shown; onExpand shows or hides it.
  expanded?: boolean
  onExpand?: (entryId: string) => void
  // retry is the message that started this failed turn, when the failure offers Retry.
  retry?: UserEntry
}) {
  const botColor = useBotColor()
  switch (entry.kind) {
    case "user": {
      const skills = entry.body.text ? namedSkills(entry.body.text, skillIds) : []
      return (
        <div
          id={`entry-${entry.id}`}
          tabIndex={-1}
          className="group/message flex flex-col items-end rounded-md outline-none"
        >
          {skills.length > 0 && (
            <div className="mb-1 flex flex-wrap justify-end gap-1">
              {skills.map((id) => (
                <Badge key={id} variant="outline" className="font-mono" title="This message names a skill">
                  <Sparkles className="size-3.5" />
                  skill: {id}
                </Badge>
              ))}
            </div>
          )}
          {entry.body.media && entry.body.media.length > 0 && (
            <div className="mb-1 flex max-w-[75%] justify-end">
              <MessageFiles body={entry.body} end />
            </div>
          )}
          {entry.body.text && (
            <div className="markdown-on-primary bg-primary text-primary-foreground max-w-[75%] min-w-0 rounded-2xl rounded-br-sm px-3.5 py-2">
              <MarkdownText text={entry.body.text} breaks />
            </div>
          )}
          {(entry.body.text || (entry.body.media && entry.body.media.length > 0)) && (
            <Reactions entry={entry} reactions={entry.body.reactions} copyText={entry.body.text} />
          )}
        </div>
      )
    }
    case "bot": {
      const speaker = entry.body.speakerName ?? chat.name
      const color = botColor(entry.body.speakerId ?? entry.botId)
      const qState = entry.body.questionState
      const open = qState === "open"
      const asked = questionOf(entry.id, entry.body)
      const speakerId = entry.body.speakerId
      const engine = speakerId ? chat.members?.find((m) => m.id === speakerId)?.engine : chat.engine
      const writtenWith = postTooltip(entry.body, FALLBACK_ALIASES, engine)
      return (
        <div
          id={`entry-${entry.id}`}
          tabIndex={-1}
          className={cn(
            "group/message flex max-w-[85%] gap-2.5 rounded-md outline-none",
            open && "border-attention rounded-l-none border-l-2 pl-2",
          )}
        >
          <div className="flex w-7 shrink-0 justify-center">
            <BotDot className={cn("size-5", color.text)} />
          </div>
          <div className="min-w-0 flex-1">
            <div className="mb-0.5 flex items-baseline gap-2">
              {writtenWith ? (
                <Hint text={writtenWith}>
                  <button
                    type="button"
                    className={cn("min-w-0 cursor-default truncate text-sm font-semibold", color.text)}
                  >
                    {speaker}
                  </button>
                </Hint>
              ) : (
                <span className={cn("min-w-0 truncate text-sm font-semibold", color.text)}>{speaker}</span>
              )}
              <Stamp ms={entry.createdAt} className="text-muted-foreground shrink-0 text-xs" />
              {entry.body.routine && (
                <span className="text-muted-foreground min-w-0 truncate text-xs">Routine "{entry.body.routine}"</span>
              )}
              {open ? (
                <Badge variant="attention">{stateLabel(qState)}</Badge>
              ) : (
                stateLabel(qState) && (
                  <span className="text-muted-foreground shrink-0 text-xs whitespace-nowrap">{stateLabel(qState)}</span>
                )
              )}
              {open && onAnswer && (
                <Button
                  size="sm"
                  variant="outline"
                  aria-label={`Answer: ${asked.question}`}
                  onClick={() => onAnswer(asked)}
                >
                  Answer
                </Button>
              )}
            </div>
            {entry.body.text && <MarkdownText text={entry.body.text} />}
            {entry.body.media && entry.body.media.length > 0 && (
              <div className={cn(entry.body.text && "mt-2")}>
                <MessageFiles body={entry.body} />
              </div>
            )}
            {(entry.body.text || (entry.body.media && entry.body.media.length > 0)) && (
              <Reactions entry={entry} reactions={entry.body.reactions} copyText={entry.body.text} />
            )}
          </div>
        </div>
      )
    }
    case "activity":
      return <ActivityRow entry={entry} chat={chat} open={expanded} onToggle={onExpand} />
    case "approval":
      return <ApprovalCard entry={entry} chat={chat} open={expanded} onToggle={onExpand} />
    case "event":
      return <EventLine entry={entry} chatId={chat.id} retry={retry} />
    case "agent":
      return <AgentMessage entry={entry} />
  }
}

// Row is one entry of the transcript and GroupRow a group of tool calls. Each re-renders only
// when its own props change, not on each render of the page.
const Row = memo(EntryView)
const GroupRow = memo(ToolGroup)

function DayLine({ day }: { day: string }) {
  return (
    <div className="text-muted-foreground mb-3 flex items-center gap-3 text-xs">
      <span className="bg-border h-px flex-1" />
      <span>{day}</span>
      <span className="bg-border h-px flex-1" />
    </div>
  )
}

export type Suggestion = {
  token: string
  label: string
  detail?: string
  kind: "bot" | "everyone" | "command" | "skill"
  botId?: string // a bot's row: the bot, for its colour
}

// SuggestionIcon is the icon of a menu row: a bot in its own colour, everyone, a command or a skill.
export function SuggestionIcon({ s }: { s: Suggestion }) {
  const botColor = useBotColor()
  if (s.kind === "bot") return <BotDot className={cn("mt-0.5 size-3.5 shrink-0", s.botId && botColor(s.botId).text)} />
  if (s.kind === "everyone") return <TeamDots className="text-muted-foreground mt-0.5 size-3.5 shrink-0" />
  if (s.kind === "command") return <TerminalSquare className="mt-0.5 size-3.5 shrink-0" />
  return <Sparkles className="mt-0.5 size-3.5 shrink-0" />
}

const commands: Suggestion[] = [
  {
    token: "/clear",
    label: "/clear",
    detail: "Start a fresh context. The chat stays visible.",
    kind: "command",
  },
  {
    token: "/compact",
    label: "/compact",
    detail: "Summarize the context to free space. The chat stays visible.",
    kind: "command",
  },
]

// teamCommands are the commands that only a team's chat offers.
const teamCommands: Suggestion[] = [
  {
    token: taskCommand,
    label: taskCommand,
    detail: "Send the team's lead a task: /task <what the team should do>",
    kind: "command",
  },
]

// suggestionsFor returns what the typed query can complete to: bot names after "@" (and "here"
// for everyone in a room); after "/", commands and skills at the start of the text, and skills
// only elsewhere, since Handful's commands work only at the start. A team's chat also offers
// the team commands, and a bot whose engine lists no /compact doesn't offer that one.
export function suggestionsFor(
  query: (MentionQuery & { mode: "mention" }) | (SlashQuery & { mode: "slash" }),
  mentionables: Member[],
  skills: Skill[],
  inRoom: boolean,
  inTeam: boolean,
  noCompact = false,
): Suggestion[] {
  if (query.mode === "mention") {
    const names = matchNames(
      mentionables.map((m) => m.name),
      query.query,
    ).map((name) => ({
      token: `@${name}`,
      label: name,
      kind: "bot" as const,
      botId: mentionables.find((m) => m.name === name)?.id,
    }))
    const here = inRoom && matchNames(["here"], query.query).length > 0
    return here
      ? [
          {
            token: "@here",
            label: "here",
            detail: "All members of the room",
            kind: "everyone" as const,
          },
          ...names,
        ]
      : names
  }
  const all = [
    ...(query.atStart && inTeam ? teamCommands : []),
    ...(query.atStart ? commands.filter((c) => !noCompact || c.token !== "/compact") : []),
    ...skills.map((sk) => ({
      token: `/${sk.id}`,
      label: `/${sk.id}`,
      detail: sk.description,
      kind: "skill" as const,
    })),
  ]
  const byKey = new Map(all.map((s) => [s.token.slice(1), s]))
  return matchNames([...byKey.keys()], query.query).map((key) => byKey.get(key)!)
}

// A draft is a per-browser convenience. Storage can be unavailable (for
// example in a private window); a draft then lasts only while its chat is open.
function loadDraft(botId: string) {
  try {
    return localStorage.getItem(`handful.draft.${botId}`) ?? ""
  } catch {
    return ""
  }
}

function saveDraft(botId: string, text: string) {
  try {
    if (text) localStorage.setItem(`handful.draft.${botId}`, text)
    else localStorage.removeItem(`handful.draft.${botId}`)
  } catch {
    // Not saved: the draft is lost when its chat closes, which is acceptable.
  }
}

// PendingMedia is a file waiting to be sent. url is an object URL for its
// preview; revoke it when the file leaves the composer.
type PendingMedia = { key: string; file: File; url: string }

// readBase64 reads a file to attach, or a sent attachment that Retry sends again, as base64.
function readBase64(file: Blob, name: string): Promise<string> {
  return new Promise((resolve, reject) => {
    const reader = new FileReader()
    reader.onload = () => {
      const dataUrl = reader.result as string
      resolve(dataUrl.slice(dataUrl.indexOf(",") + 1))
    }
    reader.onerror = () => reject(reader.error ?? new Error(`could not read ${name}`))
    reader.readAsDataURL(file)
  })
}

function Composer({
  bot,
  mentionables,
  media,
  attachError,
  onAttach,
  onMediaChange,
  onSent,
  answering,
  onAnswer,
  fill,
}: {
  bot: Bot
  mentionables: Member[]
  media: PendingMedia[]
  attachError: string | null
  onAttach: (files: File[]) => void
  onMediaChange: (update: (media: PendingMedia[]) => PendingMedia[]) => void
  onSent: (botId: string) => void
  // answering is the question that the next message answers, set by an Answer button.
  answering: Asked | null
  onAnswer: (q: Asked | null) => void
  // fill gets the function that puts a text in the box, as a start does.
  fill?: Ref<(text: string) => void>
}) {
  const narrow = useNarrow()
  const [text, setText] = useState(() => loadDraft(bot.id))
  const [error, setError] = useState<string | null>(null)
  const [sending, setSending] = useState(false)
  // The composer is keyed by chat, so each chat keeps its own draft's nonce.
  const [nonces] = useState(() => draftNonce())
  const [query, setQuery] = useState<((MentionQuery & { mode: "mention" }) | (SlashQuery & { mode: "slash" })) | null>(
    null,
  )
  const [active, setActive] = useState(0)
  const [dismissedAt, setDismissedAt] = useState<number | null>(null)
  const [skills, setSkills] = useState<Skill[]>([])
  // browse is the walk through this chat's sent messages that ↑ and ↓ make (lib/history.ts).
  const [browse, setBrowse] = useState<Browse | null>(null)
  const [historyStatus, setHistoryStatus] = useState("")
  // While browsing, the box shows a sent message; the draft to keep is the one the walk saved.
  const draft = browse ? browse.draft : text
  useEffect(() => saveDraft(bot.id, draft), [bot.id, draft])
  const input = useRef<HTMLTextAreaElement>(null)
  const filePicker = useRef<HTMLInputElement>(null)
  const isRoom = bot.kind === "room"
  useImperativeHandle(
    fill,
    () => (next: string) => {
      setText(next)
      setBrowse(null)
      requestAnimationFrame(() => {
        const el = input.current
        el?.focus()
        el?.setSelectionRange(next.length, next.length)
      })
    },
    [],
  )

  // Skills are invoked in a bot's own chat and in a team's chat; a plain room
  // offers only the commands.
  const loadSkills = () => {
    if (isRoom && !bot.team) return
    api.botSkills(bot.id).then(setSkills, (e: Error) => setError(`Could not load skills: ${e.message}`))
  }
  useEffect(loadSkills, [bot.id])

  const suggestions = query
    ? suggestionsFor(query, mentionables, offeredSkills(skills, bot), isRoom, Boolean(bot.team), bot.noCompact)
    : []
  const open = suggestions.length > 0 && query !== null && query.start !== dismissedAt

  const trackCaret = (el: HTMLTextAreaElement) => {
    const slash = findSlashQuery(el.value, el.selectionStart)
    const mention = slash ? null : findMentionQuery(el.value, el.selectionStart)
    const next = slash
      ? { ...slash, mode: "slash" as const }
      : mention
        ? { ...mention, mode: "mention" as const }
        : null
    if (next?.mode === "slash" && query?.mode !== "slash") loadSkills()
    if (next?.start !== query?.start || next?.query !== query?.query) setActive(0)
    if (next === null) setDismissedAt(null)
    setQuery(next)
  }
  const accept = (s: Suggestion) => {
    const el = input.current
    if (!el || !query) return
    const result = applyCompletion(text, query, el.selectionStart, s.token)
    setText(result.text)
    setQuery(null)
    requestAnimationFrame(() => {
      el.focus()
      el.setSelectionRange(result.caret, result.caret)
    })
  }
  // showStep puts a step of the history walk in the box, with the caret at its end. A recalled
  // "/…" or "@…" doesn't open the menu; typing on in it works as after Escape.
  const showStep = (step: Step) => {
    const at = findSlashQuery(step.text, step.text.length) ?? findMentionQuery(step.text, step.text.length)
    setText(step.text)
    setBrowse(step.browse)
    setHistoryStatus(step.status)
    setDismissedAt(at?.start ?? null)
    requestAnimationFrame(() => {
      const el = input.current
      el?.focus()
      el?.setSelectionRange(step.text.length, step.text.length)
    })
  }
  const send = async () => {
    if (sending) return
    // sendPlan (lib/send.ts) decides what the draft does: a message, a command or nothing.
    const plan = sendPlan(text, media.length, Boolean(bot.team))
    if (plan.kind === "skip") return
    if (plan.kind === "invalid") {
      setError(plan.error)
      return
    }
    // Recorded on Send, whatever the server answers, as Claude Code records an interrupted prompt.
    withStorage((store) => recordSent(store, bot.id, text, Date.now()), undefined)
    setBrowse(null)
    setSending(true)
    setError(null)
    try {
      if (plan.kind === "task") await api.userTask(bot.id, { text: plan.task })
      else if (plan.kind === "clear") await api.clearContext(bot.id)
      else if (plan.kind === "compact") await api.compactContext(bot.id)
      else {
        const answered = answersFor(answering, false)
        const key = JSON.stringify([plan.text, media.map((m) => m.key), answered])
        await api.send(
          bot.id,
          plan.text,
          nonces.of(key),
          await Promise.all(
            media.map(async (m) => ({ data: await readBase64(m.file, m.file.name), name: m.file.name })),
          ),
          answered,
        )
        nonces.sent()
      }
      if (answers(plan)) onAnswer(null)
      setText("")
      onSent(bot.id)
      for (const m of media) URL.revokeObjectURL(m.url)
      onMediaChange(() => [])
      setQuery(null)
    } catch (e) {
      setError((e as Error).message)
    } finally {
      setSending(false)
    }
  }
  // stopping is true while the request to stop the turn is on its way, so that a second Escape
  // or click sends none. The draft stays as it is.
  const [stopping, setStopping] = useState(false)
  const stopTurn = () => {
    setStopping(true)
    void sendStop(() => api.stopTurn(bot.id), "the turn", setError).then(() => setStopping(false))
  }
  const onKeyDown = (e: KeyboardEvent<HTMLTextAreaElement>) => {
    // keyCode 229 is a key an IME takes, in browsers that don't set isComposing on it.
    const composing = e.nativeEvent.isComposing || e.nativeEvent.keyCode === 229
    if (composing) return
    if (e.key === "Escape") {
      const action = escapeAction({
        handled: e.nativeEvent.defaultPrevented,
        menuOpen: open,
        browsing: browse !== null,
        answering: answering !== null,
        running: chatTurnRuns(bot),
        stopping,
      })
      if (action) e.preventDefault()
      if (action === "menu") setDismissedAt(query?.start ?? null)
      else if (action === "browse" && browse) showStep(endBrowse(browse))
      else if (action === "answer") onAnswer(null)
      else if (action === "stop") stopTurn()
      return
    }
    if (open) {
      if (e.key === "ArrowDown" || e.key === "ArrowUp") {
        e.preventDefault()
        const step = e.key === "ArrowDown" ? 1 : -1
        setActive((i) => (i + step + suggestions.length) % suggestions.length)
        return
      }
      if (e.key === "Enter" || e.key === "Tab") {
        e.preventDefault()
        accept(suggestions[Math.min(active, suggestions.length - 1)])
        return
      }
    }
    const el = e.currentTarget
    const move = historyMove({
      key: e.key,
      modified: e.shiftKey || e.altKey || e.ctrlKey || e.metaKey,
      composing,
      menuOpen: open,
      browsing: browse !== null,
      value: el.value,
      start: el.selectionStart,
      end: el.selectionEnd,
    })
    if (move) {
      e.preventDefault()
      const entries = browse?.entries ?? withStorage((store) => loadHistory(store, bot.id), [])
      const step = stepBrowse(browse, entries, text, move)
      if (step) showStep(step)
      return
    }
    if (e.key === "Enter" && !e.shiftKey) {
      e.preventDefault()
      void send()
    }
  }
  return (
    <div className="border-t p-3 max-md:pb-[max(0.75rem,env(safe-area-inset-bottom))]">
      {(error ?? attachError) && <p className="text-destructive mb-2 text-xs">{error ?? attachError}</p>}
      <output className="sr-only">{historyStatus}</output>
      <div className="relative">
        {open && (
          <ul
            id="completion-list"
            role="listbox"
            aria-label={query?.mode !== "slash" ? "Mention a bot" : query.atStart ? "Commands and skills" : "Skills"}
            className="bg-popover text-popover-foreground absolute bottom-full left-0 z-10 mb-2 max-h-72 w-96 max-w-full overflow-y-auto rounded-lg border p-1 shadow-md"
          >
            {suggestions.map((s, i) => (
              <li
                key={s.token}
                id={`completion-${i}`}
                role="option"
                aria-selected={i === active}
                className={cn(
                  "flex cursor-pointer items-start gap-2 rounded-md px-2 py-1.5 text-sm",
                  i === active && "bg-accent text-accent-foreground",
                )}
                onMouseEnter={() => setActive(i)}
                onMouseDown={(e) => {
                  // Keep the focus in the textarea, then insert.
                  e.preventDefault()
                  accept(s)
                }}
              >
                <SuggestionIcon s={s} />
                <span className="min-w-0">
                  <span className={cn((s.kind === "command" || s.kind === "skill") && "font-mono")}>{s.label}</span>
                  {s.detail && <span className="text-muted-foreground block truncate text-xs">{s.detail}</span>}
                </span>
              </li>
            ))}
          </ul>
        )}
        {(bot.tasks.length > 0 || turnStoppable(bot)) && (
          <div className="text-muted-foreground flex items-center gap-1.5 px-2 pb-1.5 text-xs">
            {bot.tasks.length > 0 && (
              <>
                <TerminalSquare className="size-3.5 shrink-0" />
                <Loader2 className="size-3.5 shrink-0 animate-spin" />
                <span className="truncate" title={bot.tasks.map(taskLabel).join("\n")}>
                  In the background: {bot.tasks.map(taskLabel).join(" · ")}
                </span>
              </>
            )}
            {turnStoppable(bot) && (
              <Button
                size="xs"
                variant="outline"
                className="text-foreground ml-auto"
                title={
                  bot.team
                    ? "Stop only this turn; background tasks and the board go on (Esc)"
                    : "Stop only this turn; background tasks go on (Esc)"
                }
                disabled={stopping}
                onClick={stopTurn}
              >
                Stop turn
              </Button>
            )}
          </div>
        )}
        <div className="bg-background focus-within:border-ring focus-within:ring-ring/50 rounded-lg border p-2 focus-within:ring-3">
          {answering && <AnswerChip answering={answering} onClear={() => onAnswer(null)} />}
          {media.length > 0 && (
            <div className="flex flex-wrap gap-2 px-1 pt-1 pb-2">
              {media.map((m) => (
                <div key={m.key} className="relative">
                  {!isMediaFile(m.file) ? (
                    <figure
                      aria-label={`${fileSummary(m.file.name, m.file.name, m.file.size)}, to send`}
                      title={m.file.name}
                      className="bg-card flex h-16 w-56 max-w-full items-center gap-2.5 rounded-lg border px-3"
                    >
                      <FileIcon name={m.file.name} className="text-muted-foreground size-5 shrink-0" />
                      <span className="min-w-0 flex-1">
                        <span className="block truncate text-sm font-medium">{m.file.name}</span>
                        <span className="text-muted-foreground block text-xs">
                          {fileDetails(m.file.name, m.file.size)}
                        </span>
                      </span>
                    </figure>
                  ) : m.file.type.startsWith("video/") ? (
                    <>
                      <video
                        src={m.url}
                        preload="metadata"
                        muted
                        playsInline
                        aria-label="Video to send"
                        className="size-16 rounded-lg border bg-black object-cover"
                      />
                      <Play className="pointer-events-none absolute inset-0 m-auto size-5 fill-white text-white drop-shadow" />
                    </>
                  ) : (
                    <img src={m.url} alt="Image to send" className="size-16 rounded-lg border object-cover" />
                  )}
                  <Button
                    size="icon-xs"
                    aria-label="Remove file"
                    className="absolute -top-1.5 -right-1.5 rounded-full"
                    onClick={() => {
                      URL.revokeObjectURL(m.url)
                      onMediaChange((list) => list.filter((i) => i.key !== m.key))
                    }}
                  >
                    <X />
                  </Button>
                </div>
              ))}
            </div>
          )}
          <div className="flex items-end gap-2">
            <input
              ref={filePicker}
              type="file"
              accept={ACCEPT}
              multiple
              hidden
              onChange={(e) => {
                onAttach([...(e.target.files ?? [])])
                // Clear the choice, so that choosing the same file again fires change.
                e.target.value = ""
              }}
            />
            <Button
              size="icon-lg"
              variant="ghost"
              className="max-md:size-11"
              aria-label="Attach files"
              title="Attach files"
              onClick={() => filePicker.current?.click()}
            >
              <Paperclip />
            </Button>
            <Textarea
              ref={input}
              id="composer-input"
              aria-label="Message"
              aria-autocomplete="list"
              aria-expanded={open}
              aria-controls={open ? "completion-list" : undefined}
              aria-activedescendant={open ? `completion-${active}` : undefined}
              className="max-h-48 min-h-9 resize-none border-0 shadow-none focus-visible:ring-0 dark:bg-transparent md:text-(length:--chat-text) max-md:max-h-32 max-md:min-h-11 max-md:text-base"
              placeholder={
                narrow
                  ? `Message ${bot.name}…`
                  : bot.team
                    ? `Message ${bot.name}… (the lead answers; @Name, @here, / for commands)`
                    : isRoom
                      ? `Message ${bot.name}… (@Name asks one member, @here all, / for commands)`
                      : `Message ${bot.name}… (/ for commands and skills, @ for bots)`
              }
              value={text}
              onChange={(e) => {
                setText(e.target.value)
                // Editing a recalled message ends the walk; the edited text is the draft now.
                setBrowse(null)
                setError(null)
                trackCaret(e.target)
              }}
              onPaste={(e) => {
                const files = [...e.clipboardData.files]
                if (files.length === 0) return
                e.preventDefault()
                onAttach(files)
              }}
              onSelect={(e) => trackCaret(e.currentTarget)}
              onBlur={() => setQuery(null)}
              onKeyDown={onKeyDown}
            />
            {(bot.running || bot.tasks.length > 0) && (
              <Button
                size="icon-lg"
                variant="outline"
                className="max-md:size-11"
                aria-label={bot.running ? "Stop" : "Stop background tasks"}
                title={bot.running ? "Stop" : "Stop background tasks"}
                onClick={() => void sendStop(() => api.interrupt(bot.id), "the work", setError)}
              >
                <Square />
              </Button>
            )}
            <Button
              size="icon-lg"
              className="max-md:size-11"
              aria-label="Send"
              disabled={(!text.trim() && media.length === 0) || sending}
              onClick={() => void send()}
            >
              <ArrowUp />
            </Button>
          </div>
        </div>
      </div>
    </div>
  )
}

// LOAD_OLDER_PX is how close to the top of the transcript a scroll loads the next older page.
const LOAD_OLDER_PX = 800

// itemsOf returns the transcript's rendered entries, keyed by their row keys, with the calls of
// an open group in place of its row, so that the call the user reads is the one kept in place. An
// entry's box leaves out its row's day separator, which an older page of the same day removes.
function itemsOf(rows: HTMLElement | null): Item[] {
  if (!rows) return []
  return [...rows.children].flatMap((row) => {
    const calls = [...row.querySelectorAll<HTMLElement>("[data-call]")]
    if (calls.length === 0) return [{ key: (row as HTMLElement).dataset.entry ?? "", box: row.lastElementChild ?? row }]
    return calls.map((call) => ({ key: call.dataset.call ?? "", box: call }))
  })
}

// mentionables are the bots that @ can complete: room members, or the other bots.
export function Chat({
  bot,
  entries,
  rev,
  older = false,
  onLoadOlder = () => {},
  onReveal = async () => false,
  status = "ready",
  mentionables,
  answering = null,
  onAnswer = () => {},
  pill = null,
  draining = false,
  pause = "Paused for update",
  search = 0,
  onCloseSearch = () => {},
  post = null,
}: {
  bot: Bot
  // entries are the loaded window of the chat: its newest entries and the older pages loaded.
  entries: Entry[]
  // rev is the chat's highest rev, also of updates to entries older than the window.
  rev?: number
  // older says the chat has entries older than the window; onLoadOlder loads the next page.
  older?: boolean
  onLoadOlder?: () => void
  // onReveal loads older pages until an entry is loaded, and says whether it is.
  onReveal?: (entryId: string) => Promise<boolean>
  // status is the transcript's load state, so an empty chat can say it is still loading.
  status?: TranscriptStatus
  mentionables: Member[]
  // pill is the update pill, shown above the message box; draining says the server waits
  // to restart for an update.
  pill?: ReactNode
  draining?: boolean
  pause?: string
  // answering is the question the next message in this chat answers.
  answering?: Asked | null
  onAnswer?: (q: Asked | null) => void
  // search opens the chat search when above 0, and each new value moves the keyboard into it.
  search?: number
  onCloseSearch?: () => void
  // post is a post of this chat that a link opened: the chat shows and marks it once.
  post?: string | null
}) {
  // The chat's open questions, for the strip; reloaded as the transcript changes.
  const [questions, setQuestions] = useState<OpenQuestion[]>([])
  const [questionsAt, setQuestionsAt] = useState(0)
  const rights = useRights()
  const transcriptRev = rev ?? entries.reduce((max, e) => Math.max(max, e.rev), 0)
  useEffect(() => {
    let live = true
    api.chatQuestions(bot.id).then(
      (qs) => live && setQuestions(qs),
      () => live && setQuestions([]),
    )
    return () => {
      live = false
    }
  }, [bot.id, transcriptRev, questionsAt])
  // The transcript follows new messages only while the user keeps it at the bottom, and each
  // chat keeps its own position across a switch to another chat.
  const scroller = useRef<HTMLDivElement>(null)
  const column = useRef<HTMLDivElement>(null)
  const rowsBox = useRef<HTMLDivElement>(null)
  const [follower] = useState(() => new ScrollFollower(new ScrollMemory()))
  const memory = follower.memory
  // following re-renders the "Jump to latest" button when the view pins or unpins.
  const [, setFollowing] = useState(true)
  // shown is the chat on screen, as of the last layout.
  const shown = useRef<string | null>(null)
  const toBottom = () => {
    const el = scroller.current
    if (el) follower.scrollTo(el, el.scrollHeight)
  }
  const items = () => itemsOf(rowsBox.current)
  // The transcript renders only the rows near its view, whatever the number of entries loaded.
  // heights holds, by row key, each row's height as measured when the rows rendered last
  // changed while it was on the page, for the chats that keep their loaded entries.
  const [chatRows] = useState(() => new ChatRows(KEPT_CHATS))
  const heights = chatRows.heights(bot.id)
  // span is the rows rendered in chat botId; another chat opens with its own.
  const [span, setSpan] = useState<{ botId: string; span: RowSpan } | null>(null)
  // A transcript's day separators. The clock ticks each minute, so Today becomes Yesterday after
  // midnight.
  const now = useNow(MINUTE)
  const days = useMemo(
    () =>
      daySeparators(
        entries.map((e) => e.createdAt),
        now,
      ),
    [entries, now],
  )
  // rows are the transcript's rows: a group of tool calls is one row, and is measured as one.
  // A row keeps its key, so that an older page or a new call that joins a group does not mount it
  // again: the entry the user reads stays in place.
  const rows = useMemo(() => chatRows.rows(bot.id, entries, days), [chatRows, bot.id, entries, days])
  const offsets = rowOffsets(rows, heights)
  // openingRows are the rows of a chat just opened: around the entry it was left at, or else
  // at its bottom.
  const openingRows = (): RowRange => {
    const left = memory.pinned(bot.id) ? -1 : rowWith(rows, follower.leftAt(bot.id) ?? "")
    const height = window.innerHeight
    const top = left >= 0 ? offsets[left] : offsets[rows.length] - height
    return rowsFor(offsets, top, top + height)
  }
  const kept = span?.botId === bot.id ? rangeOf(rows, span.span) : null
  const range = kept && kept.end > kept.start ? kept : openingRows()
  const before = offsets[range.start]
  const after = offsets[rows.length] - offsets[range.end]
  // showRows renders the rows near the view once the rendered ones no longer cover it. It
  // first notes the height of each rendered row, so a row that leaves the page keeps its space.
  const showRows = (next?: RowRange) => {
    const el = scroller.current
    const list = rowsBox.current
    if (!el || !list || shown.current !== bot.id) return
    if (!next) {
      const box = list.getBoundingClientRect()
      const top = el.getBoundingClientRect().top - box.top
      const view = { top, bottom: top + el.clientHeight }
      if (fits(range, rows.length, { top: before, bottom: box.height - after }, view)) return
      for (const row of list.children)
        heights.set((row as HTMLElement).dataset.entry ?? "", row.getBoundingClientRect().height)
      next = rowsFor(rowOffsets(rows, heights), view.top, view.bottom)
    }
    if (next.start === range.start && next.end === range.end) return
    // A focused row that leaves the page would take the keyboard focus with it: the
    // transcript keeps it, so the keys go on scrolling it.
    const focused = list.contains(document.activeElement)
      ? document.activeElement?.closest<HTMLElement>("[data-entry]")?.dataset.entry
      : undefined
    const at = rows.findIndex((r) => r.key === focused)
    if (at >= 0 && (at < next.start || at >= next.end)) el.focus({ preventScroll: true })
    setSpan({ botId: bot.id, span: spanOf(rows, next) })
  }
  // jumping is the entry that Go to waits to show while older pages load or its rows render.
  const jumping = useRef<string | null>(null)
  // place puts the view where it belongs after a render: see the effect below. Effects and
  // observers call the latest one.
  const place = () => {
    const el = scroller.current
    if (!el) return
    // A chat whose newest page is still loading, or that has no entries, has nothing to place:
    // it opens, and is restored to where the user left it, when its entries arrive. Until then
    // no chat is shown, so the chat shown before it also counts as opened when it comes back.
    if (entries.length === 0) {
      shown.current = null
      return
    }
    const opened = shown.current !== bot.id
    const top = memory.target(bot.id, opened, el.scrollHeight)
    shown.current = bot.id
    // The rows a chat opened with stay rendered until the view leaves them, also when the chat
    // unpins and would now open elsewhere.
    if (range !== kept) setSpan({ botId: bot.id, span: spanOf(rows, range) })
    // An unpinned chat keeps the entry the user reads in place, also when an older page
    // arrives above it or rows render above it. That entry may have left the page, when the
    // view had scrolled past the rows rendered: the entry now at the top takes its place.
    if (top === null) {
      follower.settle(bot.id, el)
      follower.capture(bot.id, el, items())
    }
    // A chat the user left scrolled up reopens on the entry they left it at; its saved
    // scrollTop is only the fallback, since images above may not have loaded again yet.
    else if (!opened || memory.pinned(bot.id) || !follower.restore(bot.id, el, items())) {
      follower.scrollTo(el, top)
      if (opened && !memory.pinned(bot.id)) follower.capture(bot.id, el, items())
    }
    // Groups can fold a whole page into a few rows. A transcript that does not fill its view has
    // no scroll to load the older page, so it loads it now.
    if (older && el.scrollHeight <= el.clientHeight) onLoadOlder()
    const id = jumping.current
    if (id && document.getElementById(`entry-${id}`)) {
      jumping.current = null
      goTo(id)
      return
    }
    // An entry loaded for Go to may be far from the rows rendered.
    const at = id ? rowWith(rows, id) : -1
    if (at >= range.start && at < range.end) jumping.current = null
    else if (at >= 0) return showRows(rowsFor(offsets, offsets[at], offsets[at + 1]))
    showRows()
  }
  const placeNow = useRef(place)
  useLayoutEffect(() => {
    placeNow.current = place
  })
  useLayoutEffect(() => placeNow.current(), [entries, bot.id, range.start, range.end])
  // An entry that grows (an update, a loaded image, a reflow to another width) or a view that
  // shrinks (the goal bar, a taller draft, a shorter window) would move what the user reads,
  // and a taller view may need more rows.
  useLayoutEffect(() => {
    const el = scroller.current
    if (!el || !column.current) return
    const observer = new ResizeObserver(() => {
      if (shown.current) follower.settle(shown.current, el)
      placeNow.current()
    })
    observer.observe(el)
    observer.observe(column.current)
    return () => observer.disconnect()
  }, [follower])
  const onScroll = (el: HTMLDivElement) => {
    // A scroll before the chat is placed, such as the browser clamping the previous chat's
    // position, isn't the user's.
    if (shown.current !== bot.id) return
    setFollowing(follower.scrolled(bot.id, el, items()))
    showRows()
    if (older && el.scrollTop < LOAD_OLDER_PX) onLoadOlder()
  }
  const jumpTo = (entryId: string) => {
    if (document.getElementById(`entry-${entryId}`)) return goTo(entryId)
    jumping.current = entryId
    const at = rowWith(rows, entryId)
    if (at >= 0) return showRows(rowsFor(offsets, offsets[at], offsets[at + 1]))
    void onReveal(entryId).then((found) => {
      if (!found && jumping.current === entryId) jumping.current = null
    })
  }
  const postShown = useRef<string | null>(null)
  const loaded = entries.length > 0
  useEffect(() => {
    // A post that leaves the address shows again when it comes back, as by Back.
    if (!post) postShown.current = null
    const key = `${bot.id}:${post}`
    if (!post || !loaded || postShown.current === key) return
    postShown.current = key
    jumpTo(post)
    // jumpTo reads the rows of this render; the post and the chat are the trigger.
    // oxlint-disable-next-line react-hooks/exhaustive-deps
  }, [bot.id, post, loaded])
  // A wheel, key or touch input that scrolls up unpins the chat before its scroll arrives,
  // even a trackpad step too small to leave the bottom.
  useEffect(() => {
    const el = scroller.current
    if (!el) return
    const intent = (input: Intent) => setFollowing(follower.intent(bot.id, el, itemsOf(rowsBox.current), input))
    let touchY: number | null = null
    const onWheel = (e: WheelEvent) => intent({ kind: "wheel", deltaY: e.deltaY })
    const onKey = (e: globalThis.KeyboardEvent) => intent({ kind: "key", key: e.key })
    const onTouchStart = (e: TouchEvent) => (touchY = e.touches[0]?.clientY ?? null)
    const onTouchMove = (e: TouchEvent) => {
      const y = e.touches[0]?.clientY
      if (y === undefined) return
      if (touchY !== null) intent({ kind: "touch", dy: y - touchY })
      touchY = y
    }
    const opts = { passive: true }
    el.addEventListener("wheel", onWheel, opts)
    el.addEventListener("keydown", onKey)
    el.addEventListener("touchstart", onTouchStart, opts)
    el.addEventListener("touchmove", onTouchMove, opts)
    return () => {
      el.removeEventListener("wheel", onWheel)
      el.removeEventListener("keydown", onKey)
      el.removeEventListener("touchstart", onTouchStart)
      el.removeEventListener("touchmove", onTouchMove)
    }
  }, [follower, bot.id])
  // pin makes a chat follow the bottom again: on "Jump to latest" or the user's own send.
  // A send that finishes after a switch to another chat holds the old render's bot id, so
  // compare with the chat on screen now, which shown holds.
  const pin = (id: string) => {
    memory.pin(id)
    if (id !== shown.current) return
    setSpan(null)
    setFollowing(true)
    toBottom()
  }

  // answer sets the Answer chip and moves the keyboard to the message box. It stays the same
  // function across renders, so the rows don't re-render for it.
  const answerTo = useRef(onAnswer)
  useLayoutEffect(() => {
    answerTo.current = onAnswer
  })
  const answer = useCallback((q: Asked) => {
    answerTo.current(q)
    requestAnimationFrame(() => document.getElementById("composer-input")?.focus())
  }, [])
  const [expanded, setExpanded] = useState<ReadonlySet<string>>(() => new Set())
  // toggle opens or folds the rows of keys together, by the first one's state.
  const toggle = useCallback(
    (keys: string[]) => {
      // A row opens below its top, so the view stops following the bottom: a long group the user
      // opens at the bottom of the chat stays where the user reads it.
      const el = scroller.current
      if (el) setFollowing(follower.hold(bot.id, el, itemsOf(rowsBox.current)))
      setExpanded((open) => {
        const next = new Set(open)
        const fold = open.has(keys[0])
        for (const k of keys) {
          if (fold) next.delete(k)
          else next.add(k)
        }
        return next
      })
    },
    [follower, bot.id],
  )
  const expand = useCallback((key: string) => toggle([key]), [toggle])
  // A tool call the user opens alone also opens the group it starts when the turn's next call
  // joins it, since the group keeps the call's id as its key.
  const expandCall = useCallback((entryId: string) => toggle([entryId, groupKey(entryId)]), [toggle])
  // chat changes only when what the rows show of it changes, not with each bots event.
  const membersKey = JSON.stringify(bot.members ?? null)
  const chat = useMemo<ChatInfo>(
    () => ({
      id: bot.id,
      name: bot.name,
      members: JSON.parse(membersKey) ?? undefined,
      engine: bot.engine,
    }),
    [bot.id, bot.name, membersKey, bot.engine],
  )

  // Files waiting to be sent, per chat, so they survive a switch to another chat.
  const [pending, setPending] = useState(() => new Map<string, PendingMedia[]>())
  const [attachError, setAttachError] = useState<string | null>(null)
  const [dropping, setDropping] = useState(false)
  useEffect(() => setAttachError(null), [bot.id])
  // A user's message shows the skills it names, among those its chat offers. The list is
  // loaded per chat; a failed load shows no labels.
  const [skillList, setSkillList] = useState<{
    chat: string
    skills: { id: string; replaced?: boolean }[]
  }>({ chat: "", skills: [] })
  useEffect(() => {
    const chat = bot.id
    api.botSkills(chat).then(
      (list) => setSkillList({ chat, skills: list }),
      () => setSkillList({ chat, skills: [] }),
    )
  }, [bot.id])
  // skillIds keeps its value between renders, so the rows' props stay the same.
  const chatKind = bot.kind
  const inTeam = Boolean(bot.team)
  const skillIds = useMemo(() => {
    const listed = skillList.chat === bot.id ? skillList.skills : []
    return offeredSkills(listed, {
      kind: chatKind,
      team: inTeam ? {} : undefined,
    }).map((sk) => sk.id)
  }, [skillList, bot.id, chatKind, inTeam])
  // A device that may not send gets neither Retry nor the starts, as it gets no message box.
  const retry = useMemo(() => (rights.send ? retryOf(entries) : null), [entries, rights.send])
  const starts = status === "ready" && rights.send && offersStarts(bot, entries) && !older
  const fill = useRef<(text: string) => void>(null)
  const updateMedia = (botId: string, update: (media: PendingMedia[]) => PendingMedia[]) =>
    setPending((m) => new Map(m).set(botId, update(m.get(botId) ?? [])))
  const attach = (files: File[]) => {
    const media = files.filter(attachable)
    const skipped = files.filter((f) => !attachable(f)).map((f) => f.name)
    setAttachError(skipped.length > 0 ? skippedText(skipped) : null)
    if (media.length === 0) return
    updateMedia(bot.id, (list) => [
      ...list,
      ...media.map((file) => ({
        key: randomId(),
        file,
        url: URL.createObjectURL(file),
      })),
    ])
  }

  return (
    <div
      className="relative flex min-h-0 min-w-0 flex-1 flex-col"
      onDragOver={(e) => {
        if (!e.dataTransfer.types.includes("Files")) return
        e.preventDefault()
        setDropping(true)
      }}
      onDragLeave={(e) => {
        if (!e.currentTarget.contains(e.relatedTarget as Node | null)) setDropping(false)
      }}
      onDrop={(e) => {
        if (!e.dataTransfer.types.includes("Files")) return
        e.preventDefault()
        setDropping(false)
        attach([...e.dataTransfer.files])
      }}
    >
      {dropping && (
        <div className="border-primary/50 bg-background/80 text-muted-foreground pointer-events-none absolute inset-2 z-20 flex items-center justify-center rounded-lg border-2 border-dashed text-sm">
          Drop files to attach
        </div>
      )}
      {search > 0 && (
        <ChatSearch
          key={bot.id}
          chatId={bot.id}
          chatName={bot.name}
          focus={search}
          onPick={jumpTo}
          onClose={() => {
            onCloseSearch()
            requestAnimationFrame(() => document.getElementById("composer-input")?.focus())
          }}
        />
      )}
      <div
        ref={scroller}
        data-transcript={status}
        // The transcript takes the keyboard focus when a focused row leaves the page.
        tabIndex={-1}
        className={cn("min-h-0 flex-1 overflow-y-auto outline-none [overflow-anchor:none]", pill && "pb-11")}
        onScroll={(e) => onScroll(e.currentTarget)}
      >
        <div ref={column} className="mx-auto flex max-w-(--chat-width) flex-col gap-3 px-4 py-6">
          {entries.length === 0 && !starts && (
            <div className="text-muted-foreground text-center text-sm">
              {status === "ready" && <p className="text-foreground font-medium">{bot.name}</p>}
              <p>{emptyText(status)}</p>
            </div>
          )}
          {entries.length > 0 && (
            // The padding holds the space of the rows above and below the ones rendered.
            <div ref={rowsBox} className="flex flex-col gap-3" style={{ paddingTop: before, paddingBottom: after }}>
              {rows.slice(range.start, range.end).map((r) => {
                const e = r.entries[0]
                // A tool call that a new call joins stays the same element: only its row's content
                // turns into the group. The day separator is inside the row, so the row's measured
                // height holds it.
                return (
                  <div key={r.key} data-entry={r.key}>
                    {days[r.at] && <DayLine day={days[r.at]!} />}
                    {r.entries.length > 1 ? (
                      <GroupRow
                        id={r.key}
                        // rowsOf groups only tool calls.
                        calls={r.entries as ActivityEntry[]}
                        chat={chat}
                        expanded={expanded}
                        onExpand={expand}
                      />
                    ) : (
                      <Row
                        retry={retry?.failureId === e.id ? retry.message : undefined}
                        entry={e}
                        chat={chat}
                        skillIds={skillIds}
                        onAnswer={answer}
                        expanded={expanded.has(e.id)}
                        onExpand={e.kind === "activity" ? expandCall : expand}
                      />
                    )}
                  </div>
                )
              })}
            </div>
          )}
          {starts && (
            <div className="flex flex-col gap-2 pl-9.5">
              {entries.length === 0 && (
                <p className="text-sm">
                  {bot.name} sets up bots, teams and rooms for you. Pick a start, or describe your own idea.
                </p>
              )}
              <div className="flex flex-wrap gap-2">
                {STARTS.map((s) => (
                  <Button key={s.label} size="sm" variant="outline" onClick={() => fill.current?.(s.text)}>
                    {s.label}
                  </Button>
                ))}
              </div>
            </div>
          )}
          {bot.running && (
            <div className="text-muted-foreground flex items-center gap-2 text-xs">
              <Loader2 className="size-3.5 animate-spin" />{" "}
              {draining
                ? `${bot.kind === "room" ? "Members are" : `${bot.name} is`} finishing. ${pause}: new turns wait.`
                : bot.kind === "room"
                  ? "Members are working…"
                  : `${bot.name} is working…`}
            </div>
          )}
        </div>
      </div>
      {!memory.pinned(bot.id) && (
        <div className="pointer-events-none relative mx-auto w-full max-w-(--chat-width)">
          <Button
            size="icon"
            variant="outline"
            className={cn(
              "pointer-events-auto absolute right-4 z-10 rounded-full shadow-md",
              pill ? "bottom-12" : "bottom-3",
            )}
            aria-label="Jump to latest"
            title="Jump to latest"
            onClick={() => pin(bot.id)}
          >
            <ArrowDown />
          </Button>
        </div>
      )}
      <div className="@container relative mx-auto w-full max-w-(--chat-width)">
        {pill}
        <QuestionStrip
          onGoTo={jumpTo}
          questions={questions}
          room={bot.kind === "room"}
          onAnswer={answer}
          onChange={() => setQuestionsAt((n) => n + 1)}
        />
        {!rights.send ? (
          <p className="text-muted-foreground border-t px-4 py-3 text-center text-sm">{VIEW_ONLY}</p>
        ) : (
          <Composer
            key={bot.id}
            answering={answering}
            onAnswer={onAnswer}
            bot={bot}
            mentionables={mentionables}
            media={pending.get(bot.id) ?? []}
            attachError={attachError}
            onAttach={attach}
            onMediaChange={(update) => updateMedia(bot.id, update)}
            onSent={pin}
            fill={fill}
          />
        )}
      </div>
    </div>
  )
}

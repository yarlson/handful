import { useCallback, useEffect, useEffectEvent, useRef, useState, type ReactNode, type Ref } from "react"
import { ArrowLeft, Square } from "lucide-react"
import { api, isNotFound, type Bot, type Entry, type RoutineRun } from "@/lib/api"
import { dateTime } from "@/lib/dates"
import { RUN_ENTRY, RUN_PAGE, runEntriesWith, runWithLine } from "@/lib/runs"
import { useRights } from "@/lib/session"
import { EntryView, MarkdownText } from "@/components/chat"
import { useNow } from "@/components/now"
import { Button } from "@/components/ui/button"

export type Loaded = { run: RoutineRun; prompt: string; entries: Entry[] }

// loadRun reads every page of event run id.
async function loadRun(id: string): Promise<Loaded> {
  const first = await api.run(id)
  let entries = first.entries
  let page = first.entries
  while (page.length === RUN_PAGE) {
    page = (await api.run(id, page[page.length - 1].seq)).entries
    entries = [...entries, ...page]
  }
  return { run: first.run, prompt: first.prompt ?? "", entries }
}

// RunView shows an event run's transcript over its bot's chat, read-only: the message it started
// with, its tool calls, cards and posts, and its final text. New entries of the run show as they
// come. Escape and Back to chat close it; onGone says that the run is not there (a 404). Key it by
// the run.
export function RunView({
  id,
  chat,
  menu,
  onClose,
  onGone,
}: {
  id: string
  chat: Pick<Bot, "id" | "name" | "members">
  menu: ReactNode
  onClose: () => void
  onGone: () => void
}) {
  const [loaded, setLoaded] = useState<Loaded | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [expanded, setExpanded] = useState<Set<string>>(new Set())
  const [reloads, setReloads] = useState(0)
  const rights = useRights()
  const now = useNow(60_000)
  const title = useRef<HTMLHeadingElement>(null)
  const gone = useEffectEvent(onGone)
  useEffect(() => {
    let live = true
    loadRun(id).then(
      (l) => {
        if (!live) return
        setLoaded((prev) => (prev ? { ...l, entries: runEntriesWith(l.entries, prev.entries, id) } : l))
      },
      (e: Error) => {
        if (!live) return
        if (isNotFound(e)) gone()
        else setError(e.message)
      },
    )
    return () => {
      live = false
    }
  }, [id, reloads])
  useEffect(() => {
    const onEntry = (e: Event) => {
      const entry = (e as CustomEvent<Entry | null>).detail
      if (!entry) return setReloads((n) => n + 1)
      setLoaded(
        (prev) =>
          prev && {
            ...prev,
            run: runWithLine(prev.run, entry),
            entries: runEntriesWith(prev.entries, [entry], id),
          },
      )
    }
    window.addEventListener(RUN_ENTRY, onEntry)
    return () => window.removeEventListener(RUN_ENTRY, onEntry)
  }, [id])
  const shown = loaded !== null
  useEffect(() => {
    if (shown) title.current?.focus({ preventScroll: true })
  }, [shown])
  const closesOnEscape = useCallback(
    (el: HTMLElement | null) => {
      if (!el) return
      const onKey = (e: KeyboardEvent) => {
        if (e.key !== "Escape" || e.defaultPrevented) return
        e.preventDefault()
        onClose()
      }
      el.addEventListener("keydown", onKey)
      return () => el.removeEventListener("keydown", onKey)
    },
    [onClose],
  )
  const stop = async () => {
    setError(null)
    try {
      await api.stopRun(id)
    } catch (e) {
      setError((e as Error).message)
    }
  }
  const toggle = (entryId: string) =>
    setExpanded((prev) => {
      const next = new Set(prev)
      if (!next.delete(entryId)) next.add(entryId)
      return next
    })
  return (
    <section
      ref={closesOnEscape}
      aria-label={loaded ? `Routine "${loaded.run.routine}" run` : "Loading run"}
      className="bg-background absolute inset-0 z-20 flex flex-col"
    >
      <header className="flex h-12 shrink-0 items-center gap-2 border-b px-4 max-md:h-14 max-md:px-3">
        {menu}
        <Button variant="ghost" size="sm" className="-ml-2 max-md:h-11" onClick={onClose}>
          <ArrowLeft /> Back to chat
        </Button>
        <span className="flex-1" />
        {loaded && !loaded.run.ended && rights.send && (
          <Button variant="ghost" size="sm" className="max-md:h-11" onClick={() => void stop()}>
            <Square /> Stop
          </Button>
        )}
      </header>
      <div className="min-h-0 flex-1 overflow-y-auto">
        <article className="mx-auto max-w-3xl px-6 py-6 max-md:px-4">
          {error && (
            <p role="alert" className="text-destructive mb-4 text-sm">
              {error}
            </p>
          )}
          {!loaded && !error && <p className="text-muted-foreground text-sm">Loading…</p>}
          {loaded && (
            <RunTranscriptView
              loaded={loaded}
              chat={chat}
              now={now}
              title={title}
              expanded={expanded}
              onExpand={toggle}
            />
          )}
        </article>
      </div>
    </section>
  )
}

// RunTranscriptView is the body of an open run: its header, the message it started with and its
// entries. A run's final text is an event entry, which shows here as the bot's reply.
export function RunTranscriptView({
  loaded,
  chat,
  now,
  title,
  expanded,
  onExpand,
}: {
  loaded: Loaded
  chat: Pick<Bot, "id" | "name" | "members">
  now: number
  title?: Ref<HTMLHeadingElement>
  expanded: Set<string>
  onExpand: (entryId: string) => void
}) {
  const { run, prompt, entries } = loaded
  return (
    <>
      <h1 ref={title} tabIndex={-1} className="text-xl font-semibold outline-none">
        Routine "{run.routine}"
      </h1>
      <p className="text-foreground/70 mt-2 flex flex-wrap items-center gap-x-2 gap-y-1 text-sm">
        <span>{run.trigger}</span>
        <span aria-hidden>·</span>
        <span>{run.status}</span>
        <span aria-hidden>·</span>
        <span>
          {run.startedAt ? `Started ${dateTime(run.startedAt, now)}` : `Queued ${dateTime(run.createdAt, now)}`}
        </span>
      </p>
      {prompt && (
        <section aria-label="Message the run started with" className="bg-muted mt-6 rounded-md px-3.5 py-2 text-sm">
          <p className="text-muted-foreground mb-1 text-xs">Message the run started with</p>
          <p className="[overflow-wrap:anywhere] whitespace-pre-wrap">{prompt}</p>
        </section>
      )}
      <div className="mt-6 flex flex-col gap-4">
        {entries.map((e) =>
          e.kind === "event" && e.body.type === "run-result" ? (
            <section key={e.id} aria-label="Final reply" className="border-t pt-4">
              <p className="text-muted-foreground mb-1 text-xs">Final reply of {chat.name}</p>
              <MarkdownText text={e.body.text ?? ""} />
            </section>
          ) : (
            <EntryView
              key={e.id}
              entry={e}
              chat={chat}
              skillIds={[]}
              expanded={expanded.has(e.id)}
              onExpand={onExpand}
            />
          ),
        )}
        {entries.length === 0 && <p className="text-muted-foreground text-sm">Nothing yet.</p>}
      </div>
    </>
  )
}

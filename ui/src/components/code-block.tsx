import { useEffect, useMemo, useRef, useState, type ReactNode, type RefObject } from "react"
import type { Element, RootContent } from "hast"
import { Check, Copy, WrapText, X } from "lucide-react"
import { Button } from "@/components/ui/button"
import { copyLabel, useCopy, type CopyState } from "@/components/copy"
import { fadeEdges, tableMarkdown } from "@/lib/code-block"
import { cn } from "@/lib/utils"

// CopyIcon shows the state of a Copy control.
export function CopyIcon({ state }: { state: CopyState }) {
  return state === "copied" ? <Check /> : state === "failed" ? <X /> : <Copy />
}

type Highlighter = typeof import("@/lib/highlight")

let highlighter: Highlighter | undefined
let loading: Promise<Highlighter> | undefined

// loadHighlighter loads the highlighter once, on the first code block with a language or the
// first diff. A failed load leaves them plain, and the next one tries again.
export function loadHighlighter(): Promise<Highlighter> {
  loading ??= import("@/lib/highlight").then(
    (m) => (highlighter = m),
    (e: unknown) => {
      loading = undefined
      throw e
    },
  )
  return loading
}

// useHighlighter is the highlighter, or undefined until it has loaded and while it is not wanted.
export function useHighlighter(wanted: boolean): Highlighter | undefined {
  const [loaded, setLoaded] = useState(highlighter)
  useEffect(() => {
    if (!wanted || loaded) return
    let live = true
    loadHighlighter().then(
      (m) => {
        if (live) setLoaded(m)
      },
      (e: unknown) => console.error("The code highlighter did not load:", e),
    )
    return () => {
      live = false
    }
  }, [wanted, loaded])
  return wanted ? loaded : undefined
}

// renderMarked shows highlighted nodes as spans with the highlighter's classes.
export function renderMarked(nodes: RootContent[]): ReactNode[] {
  return nodes.map((n, i) =>
    n.type === "text" ? (
      n.value
    ) : n.type === "element" ? (
      <span key={i} className={[n.properties.className ?? []].flat().join(" ")}>
        {renderMarked(n.children)}
      </span>
    ) : null,
  )
}

// useFade says at which edges a scrolled code block has more code, for the fade there.
function useFade(ref: RefObject<HTMLElement | null>, code: string, wrap: boolean) {
  const [edges, setEdges] = useState({ left: false, right: false })
  useEffect(() => {
    const el = ref.current
    if (!el) return
    const update = () => {
      const next = fadeEdges(el.scrollLeft, el.scrollWidth, el.clientWidth)
      setEdges((prev) => (prev.left === next.left && prev.right === next.right ? prev : next))
    }
    update()
    el.addEventListener("scroll", update, { passive: true })
    const resize = new ResizeObserver(update)
    resize.observe(el)
    return () => {
      el.removeEventListener("scroll", update)
      resize.disconnect()
    }
  }, [ref, code, wrap])
  return edges
}

// onMuted is a ghost button on the muted code background, where the ghost hover would not show.
export const onMuted =
  "hover:bg-foreground/10 aria-pressed:bg-foreground/10 aria-pressed:text-foreground dark:hover:bg-foreground/10"

const copyStates: CopyState[] = ["idle", "copied", "failed"]

const fade = "pointer-events-none absolute inset-y-0 w-8 from-muted to-transparent"

// CodeBlock is a code block with a header: its language, Wrap and Copy. Copy gives the plain
// code, never the highlighted markup. children is the code as shown until it is highlighted.
export function CodeBlock({ code, language, children }: { code: string; language: string; children?: ReactNode }) {
  const [wrap, setWrap] = useState(false)
  const [state, copy] = useCopy()
  const pre = useRef<HTMLPreElement>(null)
  const edges = useFade(pre, code, wrap)
  const highlighter = useHighlighter(language !== "")
  const marked = useMemo(() => highlighter?.highlight(code, language), [highlighter, code, language])
  return (
    <div className="code-block bg-muted text-foreground rounded-lg border">
      <div className="text-foreground/80 flex items-center gap-1 border-b py-0.5 pr-1 pl-3 text-xs">
        <span className="flex-1 truncate font-mono">{language || "text"}</span>
        <Button
          size="xs"
          variant="ghost"
          className={onMuted}
          aria-pressed={wrap}
          title="Wrap long lines"
          onClick={() => setWrap((w) => !w)}
        >
          <WrapText /> Wrap
        </Button>
        <Button size="xs" variant="ghost" className={onMuted} onClick={() => copy(code, () => pre.current)}>
          <CopyIcon state={state} />
          {/* Every label takes the same cell, so the button keeps the widest label's width and Wrap stays put. */}
          <span className="grid text-left">
            {copyStates.map((s) => (
              <span key={s} className={cn("col-start-1 row-start-1", s !== state && "invisible")}>
                {copyLabel(s, "Copy")}
              </span>
            ))}
          </span>
        </Button>
      </div>
      <div className="relative overflow-hidden rounded-b-lg">
        <pre ref={pre} className={cn(wrap && "whitespace-pre-wrap [overflow-wrap:anywhere]")}>
          {marked ? <code className={`language-${language}`}>{renderMarked(marked)}</code> : children}
        </pre>
        {!wrap && edges.left && <span aria-hidden className={cn(fade, "left-0 bg-linear-to-r")} />}
        {!wrap && edges.right && <span aria-hidden className={cn(fade, "right-0 bg-linear-to-l")} />}
      </div>
    </div>
  )
}

// TableBlock is a markdown table with Copy, which gives the table as GFM markdown.
export function TableBlock({ node, children }: { node?: Element; children?: ReactNode }) {
  const [state, copy] = useCopy()
  const table = useRef<HTMLTableElement>(null)
  return (
    <div className="table-block">
      <div className="overflow-x-auto">
        <table ref={table}>{children}</table>
      </div>
      <Button
        size="xs"
        variant="ghost"
        className="text-muted-foreground mt-0.5"
        onClick={() => copy(node ? tableMarkdown(node) : "", () => table.current)}
      >
        <CopyIcon state={state} /> {copyLabel(state, "Copy table")}
      </Button>
    </div>
  )
}

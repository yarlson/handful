import { useMemo } from "react"
import { renderMarked, useHighlighter } from "@/components/code-block"
import type { ActivityDiff, DiffHunk } from "@/lib/api"
import { changeLines, diffLines, type DiffLine } from "@/lib/diff"
import { cn } from "@/lib/utils"

const surface = { context: "", add: "bg-success/10", remove: "bg-destructive/10" }
const tone = { context: "", add: "text-success-foreground", remove: "text-destructive" }
const sign = { context: " ", add: "+", remove: "-" }

// muted-foreground on the muted surface is under 4.5:1 in the light theme.
const muted = "text-foreground/70"
const number = cn(muted, "w-0 px-1.5 text-right align-top select-none")

// StoredDiff is the change that an Edit or Write made to the file at path, with line numbers.
export function StoredDiff({ path, hunks }: { path: string; hunks: DiffHunk[] }) {
  const lines = useMemo(() => diffLines(hunks), [hunks])
  return <DiffView path={path} lines={lines} numbers />
}

// ChangeDiff is the change that replacing before with after makes in the file at path.
export function ChangeDiff({ path, before, after }: { path: string; before: string; after: string }) {
  const lines = useMemo(() => changeLines(before, after), [before, after])
  return <DiffView path={path} lines={lines} />
}

// DiffView shows a unified diff: hunk headers, removed and added lines in their colours, and the
// "No newline at end of file" note. numbers adds each line's old and new numbers. The code is
// highlighted for the file's language; then only the sign and the background have the line's
// colour. The caller keeps lines the same array while the diff is the same.
function DiffView({ path, lines, numbers = false }: { path: string; lines: DiffLine[]; numbers?: boolean }) {
  const highlighter = useHighlighter(true)
  const marked = useMemo(() => highlighter?.highlightDiff(lines, path), [highlighter, lines, path])
  return (
    <div className="bg-muted max-h-80 overflow-auto rounded-md py-1 font-mono text-xs">
      <table className="w-full border-collapse">
        <tbody>
          {lines.map((l, i) =>
            l.kind === "hunk" || l.kind === "note" ? (
              <tr key={i}>
                <td
                  colSpan={numbers ? 4 : 2}
                  className={cn(muted, "px-2", l.kind === "hunk" ? "bg-foreground/5" : "font-sans italic")}
                >
                  {l.text}
                </td>
              </tr>
            ) : (
              <tr key={i} className={cn(surface[l.kind], !marked && tone[l.kind])}>
                {numbers && <td className={number}>{l.old}</td>}
                {numbers && <td className={number}>{l.new}</td>}
                <td className={cn("w-0 pl-2 align-top select-none", tone[l.kind])}>{sign[l.kind]}</td>
                <td
                  className={cn("pr-2 pl-1 whitespace-pre-wrap [overflow-wrap:anywhere]", marked && "text-foreground")}
                >
                  {marked?.[i] ? renderMarked(marked[i]) : l.text}
                </td>
              </tr>
            ),
          )}
        </tbody>
      </table>
    </div>
  )
}

// DiffCounts is a diff's added and removed line counts, as +N −M.
export function DiffCounts({ diff }: { diff: ActivityDiff }) {
  return (
    <span className="shrink-0 font-mono">
      <span className="text-success-foreground">+{diff.added}</span>{" "}
      <span className="text-destructive">−{diff.removed}</span>
    </span>
  )
}

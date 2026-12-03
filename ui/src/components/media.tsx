import { useRef, useState } from "react"
import {
  ChevronLeft,
  ChevronRight,
  Download,
  ExternalLink,
  FileCode,
  FileSpreadsheet,
  FileText,
  Play,
  Presentation,
  X,
  type LucideIcon,
} from "lucide-react"
import { Dialog } from "radix-ui"
import { api } from "@/lib/api"
import { extension, fileDetails, fileSummary, messageFiles, type MessageFile } from "@/lib/attachments"
import { cn } from "@/lib/utils"
import { viewerButton, ZoomImage, type ZoomHandle } from "./zoom-image"

type MediaKind = "image" | "gif" | "video"

// mediaKind tells how to show a stored media file. The server names each
// file by its sniffed type, so the extension is reliable.
function mediaKind(name: string): MediaKind {
  const ext = name.slice(name.lastIndexOf(".") + 1)
  if (ext === "gif") return "gif"
  if (ext === "mp4" || ext === "webm" || ext === "mov") return "video"
  return "image"
}

const kindLabel: Record<MediaKind, string> = { image: "Image", gif: "GIF", video: "Video" }

// MessageFiles shows the files of a message: its images and videos as a gallery, then each other
// file as a chip. end aligns them to the right, as a user's message is.
export function MessageFiles({
  body,
  end = false,
}: {
  body: { media?: string[]; names?: string[]; sizes?: number[] }
  end?: boolean
}) {
  const { gallery, chips } = messageFiles(body)
  return (
    <div className={cn("flex max-w-full min-w-0 flex-col gap-1", end && "items-end")}>
      {gallery.length > 0 && <MediaGallery names={gallery} />}
      {chips.map((file) => (
        <FileChip key={file.stored} file={file} />
      ))}
    </div>
  )
}

const kindIcons: Record<string, LucideIcon> = {
  pdf: FileText,
  docx: FileText,
  xlsx: FileSpreadsheet,
  pptx: Presentation,
}

// FileIcon is the icon of a file's kind; a text or code file has the code icon.
export function FileIcon({ name, className }: { name: string; className?: string }) {
  const Icon = kindIcons[extension(name)] ?? FileCode
  return <Icon aria-hidden className={className} />
}

// FileChip is a file the chat does not preview. The whole chip downloads it with its name.
function FileChip({ file }: { file: MessageFile }) {
  return (
    <a
      href={api.mediaUrl(file.stored)}
      download={file.name}
      title={file.name}
      aria-label={`Download ${fileSummary(file.name, file.stored, file.size)}`}
      className="bg-card hover:bg-muted focus-visible:ring-ring/50 flex w-72 max-w-full items-center gap-2.5 rounded-lg border px-3 py-2 outline-none focus-visible:ring-3"
    >
      <FileIcon name={file.stored} className="text-muted-foreground size-5 shrink-0" />
      <span className="min-w-0 flex-1">
        <span className="block truncate text-sm font-medium">{file.name}</span>
        <span className="text-muted-foreground block text-xs">{fileDetails(file.stored, file.size)}</span>
      </span>
      <Download aria-hidden className="text-muted-foreground size-4 shrink-0" />
    </a>
  )
}

// MediaGallery shows the images, GIFs and videos of a message: one file at
// its own shape, several as a grid of tiles. A click opens the viewer.
function MediaGallery({ names }: { names: string[] }) {
  const [open, setOpen] = useState<number | null>(null)
  const single = names.length === 1
  return (
    <>
      <div className={cn(single ? "max-w-full" : "grid w-80 max-w-full grid-cols-2 gap-1")}>
        {names.map((name, i) => {
          const kind = mediaKind(name)
          return (
            <button
              key={name}
              type="button"
              aria-label={`Open ${kindLabel[kind].toLowerCase()} ${i + 1} of ${names.length}`}
              onClick={() => setOpen(i)}
              className={cn(
                "bg-muted relative block overflow-hidden rounded-lg border",
                single && kind === "video" && "aspect-video w-80 max-w-full",
                !single && "aspect-square",
                names.length === 3 && i === 0 && "col-span-2 aspect-[2/1]",
              )}
            >
              <Tile name={name} kind={kind} fill={!single || kind === "video"} />
            </button>
          )
        })}
      </div>
      {open !== null && <MediaViewer names={names} index={open} onIndex={setOpen} onClose={() => setOpen(null)} />}
    </>
  )
}

// Tile is a file's preview. A video shows its first frame and a play mark.
function Tile({ name, kind, fill }: { name: string; kind: MediaKind; fill: boolean }) {
  const url = api.mediaUrl(name)
  if (kind === "video") {
    return (
      <>
        {/* "#t=0.1" makes Safari show the first frame instead of an empty box. */}
        <video src={`${url}#t=0.1`} preload="metadata" muted playsInline className="size-full bg-black object-cover" />
        <span className="absolute inset-0 grid place-items-center">
          <span className="grid size-11 place-items-center rounded-full bg-black/60 text-white">
            <Play className="ml-0.5 size-5 fill-current" />
          </span>
        </span>
      </>
    )
  }
  return (
    <>
      <img
        src={url}
        alt={kindLabel[kind]}
        className={cn("block", fill ? "size-full object-cover" : "max-h-80 max-w-full object-contain")}
      />
      {kind === "gif" && (
        <span className="absolute bottom-1.5 left-1.5 rounded-sm bg-black/60 px-1 text-xs font-semibold text-white">
          GIF
        </span>
      )}
    </>
  )
}

// MediaViewer shows one file of a message at full size. Arrows and the arrow
// keys page through the message's files; Escape or a click beside the file
// closes it. An image zooms and pans; a video keeps its own controls.
function MediaViewer({
  names,
  index,
  onIndex,
  onClose,
}: {
  names: string[]
  index: number
  onIndex: (i: number) => void
  onClose: () => void
}) {
  const name = names[index]
  const kind = mediaKind(name)
  const url = api.mediaUrl(name)
  const count = names.length
  const go = (step: number) => onIndex((index + step + count) % count)
  const zoom = useRef<ZoomHandle>(null)
  const chrome = (
    <>
      <div className="absolute top-3 right-3 flex items-center gap-2">
        {count > 1 && (
          <span className="mr-1 rounded-full bg-black/55 px-2 py-0.5 text-sm text-white/80 tabular-nums">{`${index + 1} / ${count}`}</span>
        )}
        <a
          href={url}
          target="_blank"
          rel="noreferrer"
          aria-label="Open the original"
          title="Open the original"
          className={viewerButton}
        >
          <ExternalLink />
        </a>
        <Dialog.Close aria-label="Close" title="Close" className={viewerButton}>
          <X />
        </Dialog.Close>
      </div>
      {count > 1 && (
        <>
          {/* On a narrow touch screen a swipe pages an image, so its side arrows hide. */}
          <button
            type="button"
            aria-label="Previous"
            title="Previous"
            className={cn(
              viewerButton,
              "absolute top-1/2 left-3 -translate-y-1/2",
              kind !== "video" && "max-md:pointer-coarse:hidden",
            )}
            onClick={() => go(-1)}
          >
            <ChevronLeft />
          </button>
          <button
            type="button"
            aria-label="Next"
            title="Next"
            className={cn(
              viewerButton,
              "absolute top-1/2 right-3 -translate-y-1/2",
              kind !== "video" && "max-md:pointer-coarse:hidden",
            )}
            onClick={() => go(1)}
          >
            <ChevronRight />
          </button>
        </>
      )}
    </>
  )
  return (
    <Dialog.Root open onOpenChange={(open) => !open && onClose()}>
      <Dialog.Portal>
        <Dialog.Overlay className="fixed inset-0 z-50 bg-black/90" />
        <Dialog.Content
          aria-describedby={undefined}
          className="fixed inset-0 z-50 flex items-center justify-center p-4 outline-none sm:p-16"
          onClick={(e) => e.target === e.currentTarget && onClose()}
          onKeyDown={(e) => {
            // A focused video uses the arrow keys to seek.
            if (e.target instanceof HTMLVideoElement) return
            if (zoom.current?.key(e)) return
            if (count < 2) return
            if (e.key === "ArrowLeft") go(-1)
            if (e.key === "ArrowRight") go(1)
          }}
        >
          <Dialog.Title className="sr-only">{`${kindLabel[kind]} ${index + 1} of ${count}`}</Dialog.Title>
          {kind === "video" ? (
            <>
              <video key={name} src={url} controls autoPlay playsInline className="max-h-full max-w-full rounded-md" />
              {chrome}
            </>
          ) : (
            <ZoomImage url={url} alt={kindLabel[kind]} ref={zoom} onPage={go} onClose={onClose}>
              {chrome}
            </ZoomImage>
          )}
        </Dialog.Content>
      </Dialog.Portal>
    </Dialog.Root>
  )
}

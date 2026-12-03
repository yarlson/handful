// The files a message can carry, as the server accepts them (internal/core/media.go). The server
// stays the authority: the composer only skips files it would refuse for their type.

// MEDIA_TYPES are the image and video types the chat previews.
const MEDIA_TYPES = ["image/png", "image/jpeg", "image/gif", "image/webp", "video/mp4", "video/webm", "video/quicktime"]

// MEDIA_EXTENSIONS are the extensions the server stores images and videos under.
const MEDIA_EXTENSIONS = ["png", "jpg", "gif", "webp", "mp4", "webm", "mov"]

const TEXT_EXTENSIONS =
  "txt md log csv tsv json jsonl yaml yml toml ipynb go py js mjs cjs ts tsx jsx java kt swift c h cc cpp hpp cs rb rs php sh bash zsh sql css scss lua r scala dart".split(
    " ",
  )

// FILE_EXTENSIONS are the PDF, Office and text extensions. Browsers give no type for many code
// files, so the composer goes by the extension.
const FILE_EXTENSIONS = ["pdf", "docx", "xlsx", "pptx", ...TEXT_EXTENSIONS]

// ACCEPT is the file picker's accept list.
export const ACCEPT = [...MEDIA_TYPES, "application/pdf", ...FILE_EXTENSIONS.map((e) => `.${e}`)].join(",")

// extension is a file name's extension in lower case, or "" when it has none.
export function extension(name: string): string {
  const dot = name.lastIndexOf(".")
  return dot < 0 ? "" : name.slice(dot + 1).toLowerCase()
}

// isMediaFile tells whether a file on the user's device is an image or a video the chat previews.
export function isMediaFile(file: { type: string }): boolean {
  return MEDIA_TYPES.includes(file.type)
}

// attachable tells whether the composer takes a file from the picker, a drop or a paste.
export function attachable(file: { name: string; type: string }): boolean {
  return isMediaFile(file) || FILE_EXTENSIONS.includes(extension(file.name))
}

// skippedText tells the user which files the composer left out, and what it takes.
export function skippedText(names: string[]): string {
  return `Skipped ${names.join(", ")}: Handful attaches images, videos, PDFs, text and code files, and docx, xlsx and pptx files.`
}

// formatSize is a file size as a chip shows it: bytes below 1 KB, whole KB rounded up below 1 MB,
// else MB with one decimal.
export function formatSize(bytes: number): string {
  if (bytes < 1024) return `${bytes} B`
  if (bytes < 1024 * 1024) return `${Math.ceil(bytes / 1024)} KB`
  return `${(bytes / (1024 * 1024)).toFixed(1)} MB`
}

// typeLabel is a file's type as a chip shows it: its extension in upper case.
export function typeLabel(name: string): string {
  return extension(name).toUpperCase()
}

// fileDetails is a chip's second line: the type, and the size when it is known.
export function fileDetails(name: string, size: number | undefined): string {
  return size === undefined ? typeLabel(name) : `${typeLabel(name)} · ${formatSize(size)}`
}

// fileSummary names a file for a screen reader: its name, its type and its size when it is known.
// typeName is the name its type comes from: the stored name of a sent file, the name of a file to
// send.
export function fileSummary(name: string, typeName: string, size: number | undefined): string {
  return size === undefined ? `${name}, ${typeLabel(typeName)}` : `${name}, ${typeLabel(typeName)}, ${formatSize(size)}`
}

// MessageFile is a stored file of a message that shows as a chip: its stored name, its display
// name and its size, which messages sent before files had sizes lack.
export type MessageFile = { stored: string; name: string; size?: number }

// messageFiles splits a message's files into the images and videos of its gallery and the other
// files, each in attach order. The server names each stored file by its type, so the extension
// is reliable.
export function messageFiles(body: { media?: string[]; names?: string[]; sizes?: number[] }): {
  gallery: string[]
  chips: MessageFile[]
} {
  const gallery: string[] = []
  const chips: MessageFile[] = []
  for (const [i, stored] of (body.media ?? []).entries()) {
    if (MEDIA_EXTENSIONS.includes(extension(stored))) gallery.push(stored)
    else
      chips.push({
        stored,
        name: body.names?.[i] ?? `file ${i + 1}`,
        size: body.sizes?.[i],
      })
  }
  return { gallery, chips }
}

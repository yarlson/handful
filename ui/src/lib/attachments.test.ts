import { assert, test } from "vitest"
import {
  ACCEPT,
  attachable,
  extension,
  fileDetails,
  fileSummary,
  formatSize,
  isMediaFile,
  messageFiles,
  skippedText,
  typeLabel,
} from "./attachments"

test("the picker accepts the image and video types, PDFs and every PDF, Office and text extension", () => {
  assert.equal(
    ACCEPT,
    "image/png,image/jpeg,image/gif,image/webp,video/mp4,video/webm,video/quicktime,application/pdf," +
      ".pdf,.docx,.xlsx,.pptx,.txt,.md,.log,.csv,.tsv,.json,.jsonl,.yaml,.yml,.toml,.ipynb,.go,.py,.js,.mjs,.cjs," +
      ".ts,.tsx,.jsx,.java,.kt,.swift,.c,.h,.cc,.cpp,.hpp,.cs,.rb,.rs,.php,.sh,.bash,.zsh,.sql,.css,.scss,.lua,.r,.scala,.dart",
  )
})

test("the composer takes images, videos and files of the accepted extensions, whatever their case", () => {
  for (const file of [
    { name: "photo.heic.png", type: "image/png" },
    { name: "clip", type: "video/quicktime" },
    { name: "invoice.pdf", type: "application/pdf" },
    { name: "Report.PDF", type: "" },
    { name: "notes.md", type: "" },
    { name: "app.log", type: "text/plain" },
    { name: "orders.csv", type: "text/csv" },
    { name: "config.yaml", type: "" },
    { name: "main.py", type: "text/x-python" },
    { name: "analysis.ipynb", type: "" },
    {
      name: "plan.docx",
      type: "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
    },
    { name: "budget.xlsx", type: "" },
    { name: "deck.pptx", type: "" },
  ]) {
    assert.isTrue(attachable(file), `${file.name} (${file.type || "no type"})`)
  }
})

test("the composer skips other types and files with no extension", () => {
  for (const file of [
    { name: "setup.exe", type: "application/x-msdownload" },
    { name: "src.zip", type: "application/zip" },
    { name: "memo.doc", type: "application/msword" },
    { name: "page.html", type: "text/html" },
    { name: "logo.svg", type: "image/svg+xml" },
    { name: "feed.xml", type: "text/xml" },
    { name: "Makefile", type: "" },
    { name: "photo.heic", type: "image/heic" },
  ]) {
    assert.isFalse(attachable(file), `${file.name} (${file.type || "no type"})`)
  }
})

test("only the image and video types preview as media", () => {
  assert.isTrue(isMediaFile({ type: "image/webp" }))
  assert.isTrue(isMediaFile({ type: "video/webm" }))
  assert.isFalse(isMediaFile({ type: "application/pdf" }))
  assert.isFalse(isMediaFile({ type: "image/svg+xml" }))
})

test("the skip text names each skipped file", () => {
  assert.equal(
    skippedText(["setup.exe", "logo.svg"]),
    "Skipped setup.exe, logo.svg: Handful attaches images, videos, PDFs, text and code files, and docx, xlsx and pptx files.",
  )
})

test("an extension is the part after the last dot, in lower case", () => {
  assert.equal(extension("archive.tar.GZ"), "gz")
  assert.equal(extension("Makefile"), "")
  assert.equal(extension(".env"), "env")
})

test("a size shows bytes below 1 KB, whole KB rounded up below 1 MB, else MB with one decimal", () => {
  const cases: [number, string][] = [
    [0, "0 B"],
    [1023, "1023 B"],
    [1024, "1 KB"],
    [1025, "2 KB"],
    [2048, "2 KB"],
    [1024 * 1024 - 1, "1024 KB"],
    [1024 * 1024, "1.0 MB"],
    [1_258_291, "1.2 MB"],
    [25 * 1024 * 1024, "25.0 MB"],
  ]
  for (const [bytes, want] of cases) assert.equal(formatSize(bytes), want, `${bytes} bytes`)
})

test("a chip shows the stored type in upper case and the size when it is known", () => {
  assert.equal(typeLabel("0f8f.csv"), "CSV")
  assert.equal(fileDetails("0f8f.pdf", 1_258_291), "PDF · 1.2 MB")
  assert.equal(fileDetails("0f8f.md", 0), "MD · 0 B")
  assert.equal(fileDetails("0f8f.log", undefined), "LOG")
})

test("a screen reader hears a file's name, type and size", () => {
  assert.equal(fileSummary("invoice.pdf", "0f8f.pdf", 1_258_291), "invoice.pdf, PDF, 1.2 MB")
  assert.equal(fileSummary("notes.txt", "notes.txt", 12), "notes.txt, TXT, 12 B")
  assert.equal(fileSummary("file 2", "0f8f.csv", undefined), "file 2, CSV")
})

test("a message's images and videos go to the gallery and its other files to chips, each in attach order", () => {
  const files = messageFiles({
    media: ["a.pdf", "b.png", "c.csv", "d.mov", "e.jpg", "f.gif", "g.webp", "h.mp4", "i.webm"],
    names: ["invoice.pdf", "shot.png", "orders.csv", "clip.mov", "x.jpg", "y.gif", "z.webp", "v.mp4", "w.webm"],
    sizes: [1000, 2, 3000, 4, 5, 6, 7, 8, 9],
  })
  assert.deepEqual(files.gallery, ["b.png", "d.mov", "e.jpg", "f.gif", "g.webp", "h.mp4", "i.webm"])
  assert.deepEqual(files.chips, [
    { stored: "a.pdf", name: "invoice.pdf", size: 1000 },
    { stored: "c.csv", name: "orders.csv", size: 3000 },
  ])
})

test("a message from before files had names shows its files by their place, with no size", () => {
  assert.deepEqual(messageFiles({ media: ["a.png", "b.pdf"] }), {
    gallery: ["a.png"],
    chips: [{ stored: "b.pdf", name: "file 2", size: undefined }],
  })
  assert.deepEqual(messageFiles({}), { gallery: [], chips: [] })
})

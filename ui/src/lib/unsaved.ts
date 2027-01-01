// The desktop app's preload exposes these objects; a browser has neither. handfulUnsaved is
// absent in a desktop app older than this page.
type UnsavedWindow = Pick<Window, "addEventListener" | "removeEventListener"> & {
  handfulSettings?: unknown
  handfulUnsaved?: { change: (unsaved: boolean) => void }
}

// reportUnsaved tells the desktop app whether the page holds unsaved edits, so that it can ask
// before an update restarts it.
export function reportUnsaved(win: UnsavedWindow, unsaved: boolean) {
  win.handfulUnsaved?.change(unsaved)
}

// guardUnload refuses a reload or a close while the page holds unsaved edits, and returns what
// takes the guard away. The browser then asks its own question, and the desktop app asks with
// its dialog. A desktop app without handfulUnsaved does not ask: there a refused reload would do
// nothing, without a word, so the page has no guard.
export function guardUnload(win: UnsavedWindow, unsaved: () => boolean): () => void {
  if (win.handfulSettings && !win.handfulUnsaved) return () => {}
  const onUnload = (e: Event) => {
    if (unsaved()) e.preventDefault()
  }
  win.addEventListener("beforeunload", onUnload)
  return () => win.removeEventListener("beforeunload", onUnload)
}

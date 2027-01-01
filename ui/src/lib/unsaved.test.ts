import { assert, test } from "vitest"
import { guardUnload, reportUnsaved } from "./unsaved.ts"

type Bridges = Omit<Parameters<typeof guardUnload>[0], "addEventListener" | "removeEventListener">

const browser: Bridges = {}
const olderApp: Bridges = { handfulSettings: {} }
const app: Bridges = { handfulSettings: {}, handfulUnsaved: { change: () => {} } }

function windowOf(bridges: Bridges) {
  return Object.assign(new EventTarget(), bridges) as EventTarget & Parameters<typeof guardUnload>[0]
}

// refused fires beforeunload and tells whether the page refused to unload.
function refused(win: EventTarget): boolean {
  return !win.dispatchEvent(new Event("beforeunload", { cancelable: true }))
}

test("a browser page with unsaved edits refuses to unload", () => {
  const win = windowOf(browser)
  guardUnload(win, () => true)
  assert.isTrue(refused(win))
})

test("a page in a desktop app that asks refuses to unload with unsaved edits", () => {
  const win = windowOf(app)
  guardUnload(win, () => true)
  assert.isTrue(refused(win))
})

test("a page in a desktop app that can't ask unloads, unsaved edits or not", () => {
  const win = windowOf(olderApp)
  const unguard = guardUnload(win, () => true)
  assert.isFalse(refused(win))
  assert.isUndefined(unguard())
})

test("a page without unsaved edits unloads, and the answer is read at each unload", () => {
  const win = windowOf(app)
  let unsaved = false
  guardUnload(win, () => unsaved)
  assert.isFalse(refused(win))
  unsaved = true
  assert.isTrue(refused(win))
})

test("a page whose guard is taken away unloads", () => {
  const win = windowOf(browser)
  const unguard = guardUnload(win, () => true)
  unguard()
  assert.isFalse(refused(win))
})

test("the desktop app hears whether the page holds unsaved edits", () => {
  const heard: boolean[] = []
  const win = windowOf({ handfulSettings: {}, handfulUnsaved: { change: (unsaved) => heard.push(unsaved) } })
  reportUnsaved(win, true)
  reportUnsaved(win, false)
  assert.deepEqual(heard, [true, false])
})

test("a browser and an older desktop app hear nothing", () => {
  assert.doesNotThrow(() => reportUnsaved(windowOf(browser), true))
  assert.doesNotThrow(() => reportUnsaved(windowOf(olderApp), true))
})

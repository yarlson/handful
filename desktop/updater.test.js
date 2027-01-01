// The install of updater.js with unsaved edits in the window. Electron,
// electron-updater, codesign and the server are fakes; the updater, its model
// and its calls to the server are real.
const assert = require("node:assert/strict")
const childProcess = require("node:child_process")
const { EventEmitter } = require("node:events")
const fs = require("node:fs")
const os = require("node:os")
const path = require("node:path")
const { mock, test } = require("node:test")

const serverURL = "http://127.0.0.1:1"
const reviewer = { botId: "b1", name: "Reviewer", kind: "turn", since: 1 }

// stub puts a fake in place of an installed package, before updater.js loads it.
function stub(name, exports) {
  const file = require.resolve(name)
  require.cache[file] = { id: file, filename: file, loaded: true, exports }
}

// start returns a started updater with a downloaded update.
//   mayDiscard: the answer to the question about unsaved edits
//   running: the bots that work, as /api/version names them
//   choice: the button that the dialog about working bots answers with
async function start(t, { mayDiscard, running = [], choice }) {
  const calls = []
  const question = { open: false }
  const handlers = {}
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), "handful-updater-"))
  fs.writeFileSync(path.join(dir, "app-update.yml"), "")
  const resourcesPath = process.resourcesPath
  process.resourcesPath = dir

  const nativeUpdater = new EventEmitter()
  const autoUpdater = Object.assign(new EventEmitter(), { quitAndInstall: () => calls.push("quitAndInstall") })
  stub("electron-updater", { autoUpdater })
  stub("electron", {
    app: { getVersion: () => "1.0.0", getPath: () => dir, isPackaged: true, quit: () => calls.push("quit") },
    autoUpdater: nativeUpdater,
    BrowserWindow: { getAllWindows: () => [] },
    dialog: { showMessageBox: async ({ buttons }) => ({ response: buttons.indexOf(choice) }) },
    ipcMain: { handle: (channel, handler) => (handlers[channel] = handler) },
    shell: {},
  })
  mock.method(childProcess, "execFile", (_file, _args, _options, done) => done(null, "", "Authority=Developer ID Application: Me"))
  mock.method(globalThis, "fetch", async (url, { method = "GET" } = {}) => {
    const call = `${method} ${new URL(url).pathname}`
    if (call !== "GET /api/version") calls.push(call)
    return Response.json({ version: "1.0.0", running })
  })
  // The updater's timers poll the server and limit the install; no test waits for them.
  mock.timers.enable({ apis: ["setTimeout"] })
  delete require.cache[require.resolve("./updater")]
  t.after(() => {
    mock.timers.reset()
    mock.restoreAll()
    process.resourcesPath = resourcesPath
    fs.rmSync(dir, { recursive: true })
  })

  const updater = require("./updater").createUpdater({
    serverURL,
    configFile: () => path.join(dir, "config.json"),
    isTrusted: () => true,
    isAppURL: () => true,
    mayDiscard: () => {
      calls.push("ask")
      return mayDiscard
    },
    isAsking: () => question.open,
    hideWindow: () => {
      calls.push("hideWindow")
      return mayDiscard
    },
    apiKey: () => null,
  })
  await updater.start()
  autoUpdater.emit("update-downloaded", { version: "1.1.0" })
  // click runs a method of window.handfulUpdater; quit is ⌘Q, and returns whether it went on.
  const click = async (name) => {
    await handlers[`updater:${name}`]({})
    await settle()
  }
  const quit = async () => {
    let goesOn = true
    updater.handleBeforeQuit({
      preventDefault: () => {
        goesOn = false
      },
    })
    await settle()
    return goesOn
  }
  return { updater, calls, question, click, quit, nativeUpdater, autoUpdater }
}

// settle lets the fakes' promises and the install's setImmediate run.
async function settle() {
  for (let i = 0; i < 20; i++) await new Promise((resolve) => setImmediate(resolve))
}

test("Restart now asks before the install starts, and Keep editing leaves the update ready", async (t) => {
  const { updater, calls, click, quit } = await start(t, { mayDiscard: false })
  await click("restartNow")
  assert.deepEqual(calls, ["ask"])
  assert.equal(updater.snapshot().state, "ready")
  assert.equal(updater.isLeaving(), false)
  // ⌘Q still offers the update.
  assert.equal(await quit(), false)
  assert.deepEqual(calls, ["ask", "ask"])
})

test("Restart now installs after Discard, and from then on the window does not ask", async (t) => {
  const { updater, calls, click } = await start(t, { mayDiscard: true })
  await click("restartNow")
  assert.deepEqual(calls, ["ask", "quitAndInstall"])
  assert.equal(updater.snapshot().state, "restarting")
  assert.equal(updater.isLeaving(), true)
})

test("an install that failed lets the window ask again", async (t) => {
  const { updater, click, autoUpdater } = await start(t, { mayDiscard: true })
  await click("restartNow")
  autoUpdater.emit("error", new Error("Squirrel"))
  assert.equal(updater.isLeaving(), false)
})

test("an install that Squirrel.Mac starts late closes the window without a question", async (t) => {
  const { updater, nativeUpdater } = await start(t, { mayDiscard: false })
  nativeUpdater.emit("before-quit-for-update")
  assert.equal(updater.isLeaving(), true)
})

test("Update when idle asks once the bots are idle, and Keep editing lets them work again", async (t) => {
  const { updater, calls, click } = await start(t, { mayDiscard: false })
  await click("updateWhenIdle")
  assert.deepEqual(calls, ["POST /api/drain", "ask", "DELETE /api/drain"])
  assert.equal(updater.snapshot().state, "ready")
})

test("bots that finish while a reload's question is open do not cancel the update", async (t) => {
  const { updater, calls, question, click } = await start(t, { mayDiscard: true })
  question.open = true
  await click("updateWhenIdle")
  assert.deepEqual(calls, ["POST /api/drain"])
  assert.equal(updater.snapshot().state, "waiting")

  question.open = false
  mock.timers.tick(5_000) // the next poll
  await settle()
  assert.deepEqual(calls, ["POST /api/drain", "ask", "quitAndInstall"])
})

test("⌘Q with Quit and update later asks, and Keep editing cancels the quit", async (t) => {
  const { updater, calls, quit } = await start(t, { mayDiscard: false, running: [reviewer], choice: "Quit and update later" })
  assert.equal(await quit(), false)
  assert.deepEqual(calls, ["ask"])
  assert.equal(updater.isLeaving(), false)
})

test("⌘Q with Quit and update later quits after Discard", async (t) => {
  const { updater, calls, quit } = await start(t, { mayDiscard: true, running: [reviewer], choice: "Quit and update later" })
  await quit()
  assert.deepEqual(calls, ["ask", "quit"])
  assert.equal(updater.isLeaving(), true)
  assert.equal(await quit(), true)
})

test("⌘Q with Update when they finish waits only after the window is away", async (t) => {
  const options = { running: [reviewer], choice: "Update when they finish" }
  const kept = await start(t, { ...options, mayDiscard: false })
  await kept.quit()
  assert.deepEqual(kept.calls, ["hideWindow"])
  assert.equal(kept.updater.snapshot().state, "ready")
})

test("⌘Q with Update when they finish drains the server once the window is away", async (t) => {
  const { updater, calls, quit } = await start(t, { mayDiscard: true, running: [reviewer], choice: "Update when they finish" })
  await quit()
  assert.deepEqual(calls, ["hideWindow", "POST /api/drain"])
  assert.equal(updater.snapshot().state, "waiting")
})

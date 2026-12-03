const assert = require("node:assert/strict")
const http = require("node:http")
const { test } = require("node:test")
const { settingsMethods, oldAppPlaces, settingsAPI, createSettingsBridge, registerSettingsIPC } = require("./settings-bridge")

const configFile = "/Users/me/.handful/config.json"
const logFile = "/Users/me/Library/Logs/Handful/server.log"
const appBundle = "/Users/me/Apps/Handful.app"

// fakes builds a bridge whose dependencies log their calls.
function fakes({ settings = { status: 200, body: { values: {} } }, restart = { status: 202, body: {} }, started = true, open = "", chosen, files = [] } = {}) {
  const calls = []
  const deps = {
    api: {
      settings: async () => {
        calls.push("GET /api/settings")
        return settings
      },
      restart: async (when) => {
        calls.push(`POST /api/restart ${when}`)
        return restart
      },
    },
    registerAgent: async () => calls.push("registerAgent"),
    startServer: async () => {
      calls.push("startServer")
      return started
    },
    dialog: {
      showOpenDialog: async (options) => {
        calls.push(["showOpenDialog", options])
        return chosen ? { canceled: false, filePaths: [chosen] } : { canceled: true, filePaths: [] }
      },
      showErrorBox: (title, text) => calls.push(["showErrorBox", title, text]),
    },
    shell: {
      openPath: async (file) => {
        calls.push(["openPath", file])
        return open
      },
      showItemInFolder: (file) => calls.push(["showItemInFolder", file]),
    },
    ensureSettingsFile: () => {
      calls.push("ensureSettingsFile")
      return configFile
    },
    configFile: () => configFile,
    logFile,
    appBundle,
    exists: (file) => {
      calls.push(["exists", file])
      return files.includes(file)
    },
  }
  return { calls, bridge: createSettingsBridge(deps), deps }
}

test("restart now registers the agent again and waits for the server", async () => {
  const { calls, bridge } = fakes()
  assert.deepEqual(await bridge.restartServer("now"), { ok: true })
  assert.deepEqual(calls, ["GET /api/settings", "registerAgent", "startServer"])
})

test("restart now reports the log when the server does not start", async () => {
  const { bridge } = fakes({ started: false })
  assert.deepEqual(await bridge.restartServer("now"), { ok: false, error: `The server did not start. Its log is ${logFile}.` })
})

test("a restart is refused when a restarted server would not start", async () => {
  const startError = 'find Claude Code CLI "/nope": exec: "/nope": stat /nope: no such file or directory'
  for (const when of ["now", "idle"]) {
    const { calls, bridge } = fakes({ settings: { status: 200, body: { startError } } })
    assert.deepEqual(await bridge.restartServer(when), { ok: false, error: startError })
    assert.deepEqual(calls, ["GET /api/settings"], "nothing restarts")
  }
})

test("a server that does not answer is restarted now", async () => {
  const { calls, bridge } = fakes({ settings: null })
  assert.deepEqual(await bridge.restartServer("now"), { ok: true })
  assert.deepEqual(calls, ["GET /api/settings", "registerAgent", "startServer"])
})

test("restart when idle asks the server to restart once no work runs", async () => {
  const { calls, bridge } = fakes()
  assert.deepEqual(await bridge.restartServer("idle"), { ok: true })
  assert.deepEqual(calls, ["GET /api/settings", "POST /api/restart idle"])
})

test("restart when idle reports the server's refusal", async () => {
  const refused = fakes({ restart: { status: 409, statusText: "Conflict", body: { key: "claude", message: "Handful wouldn't start after a restart.", error: "x" } } })
  assert.deepEqual(await refused.bridge.restartServer("idle"), { ok: false, error: "Handful wouldn't start after a restart." })
  const manual = fakes({ restart: { status: 501, statusText: "Not Implemented", body: null } })
  assert.deepEqual(await manual.bridge.restartServer("idle"), { ok: false, error: "Not Implemented" })
  const bare = fakes({ restart: { status: 500, statusText: "", body: null } })
  assert.deepEqual(await bare.bridge.restartServer("idle"), { ok: false, error: "The server answered 500." })
  const gone = fakes({ restart: null })
  assert.deepEqual(await gone.bridge.restartServer("idle"), { ok: false, error: "The server did not answer." })
  assert.deepEqual(gone.calls, ["GET /api/settings", "POST /api/restart idle"], "no restart now instead")
})

test("restart refuses an unknown when, and a second restart while one runs", async () => {
  const { calls, bridge, deps } = fakes()
  for (const when of [undefined, "later", "", 1, { when: "now" }]) {
    assert.equal((await bridge.restartServer(when)).ok, false)
  }
  assert.deepEqual(calls, [])
  let finish
  deps.startServer = () => new Promise((resolve) => (finish = resolve))
  const slow = createSettingsBridge(deps)
  const first = slow.restartServer("now")
  while (!finish) await new Promise((resolve) => setImmediate(resolve))
  assert.deepEqual(await slow.restartServer("now"), { ok: false, error: "The server is restarting already." })
  finish(true)
  assert.deepEqual(await first, { ok: true })
})

test("chooseProgram titles the dialog for the key and returns the chosen program, or null when cancelled", async () => {
  for (const [key, title] of [
    ["claude", "Choose the Claude Code program"],
    ["codexAcp", "Choose the Codex ACP adapter"],
    ["agy", "Choose the Antigravity program"],
  ]) {
    const chose = fakes({ chosen: "/Users/me/.local/bin/" + key })
    assert.equal(await chose.bridge.chooseProgram(key), "/Users/me/.local/bin/" + key)
    const [, options] = chose.calls[0]
    assert.equal(options.title, title)
    assert.ok(options.properties.includes("openFile"))
    assert.ok(!options.properties.includes("multiSelections"))
  }
  assert.equal(await fakes().bridge.chooseProgram("claude"), null)
})

test("chooseProgram opens no dialog for a key that names no program", async () => {
  for (const key of ["model", "toString", undefined]) {
    const { calls, bridge } = fakes({ chosen: "/bin/sh" })
    assert.equal(await bridge.chooseProgram(key), null)
    assert.deepEqual(calls, [])
  }
})

test("openFile creates config.json if needed and opens it", async () => {
  const { calls, bridge } = fakes()
  await bridge.openFile()
  assert.deepEqual(calls, ["ensureSettingsFile", ["openPath", configFile]])
  const failed = fakes({ open: "No application knows how to open it." })
  await failed.bridge.openFile()
  assert.deepEqual(failed.calls.at(-1), ["showErrorBox", "Handful could not open the settings file", `${configFile}: No application knows how to open it.`])
  const broken = fakes()
  broken.deps.ensureSettingsFile = () => {
    throw new Error("EACCES: permission denied")
  }
  await createSettingsBridge(broken.deps).openFile()
  assert.deepEqual(broken.calls, [["showErrorBox", "Handful could not create the settings file", "EACCES: permission denied"]])
})

test("revealFile and revealLog show config.json and the server log", () => {
  const { calls, bridge } = fakes()
  bridge.revealFile("/etc/passwd")
  bridge.revealLog("/etc/passwd")
  assert.deepEqual(calls, [
    ["showItemInFolder", configFile],
    ["showItemInFolder", logFile],
  ])
})

test("revealFile shows config.json where the data folder is now", () => {
  const { calls, deps } = fakes()
  let file = "/Users/me/.yargpt/config.json"
  deps.configFile = () => file
  const bridge = createSettingsBridge(deps)
  bridge.revealFile()
  file = "/Users/me/.handful/config.json"
  bridge.revealFile()
  assert.deepEqual(calls, [
    ["showItemInFolder", "/Users/me/.yargpt/config.json"],
    ["showItemInFolder", "/Users/me/.handful/config.json"],
  ])
})

test("showYarGPTApp looks in /Applications, then next to Handful.app", () => {
  assert.deepEqual(oldAppPlaces(appBundle), ["/Applications/YarGPT.app", "/Users/me/Apps/YarGPT.app"])
  assert.deepEqual(oldAppPlaces("/Applications/Handful.app"), ["/Applications/YarGPT.app"])
})

test("showYarGPTApp shows the first YarGPT.app that exists, and returns whether it found one", async () => {
  const both = fakes({ files: ["/Applications/YarGPT.app", "/Users/me/Apps/YarGPT.app"] })
  assert.equal(await both.bridge.showYarGPTApp(), true)
  assert.deepEqual(both.calls, [
    ["exists", "/Applications/YarGPT.app"],
    ["showItemInFolder", "/Applications/YarGPT.app"],
  ])
  const nextTo = fakes({ files: ["/Users/me/Apps/YarGPT.app"] })
  assert.equal(await nextTo.bridge.showYarGPTApp(), true)
  assert.deepEqual(nextTo.calls.at(-1), ["showItemInFolder", "/Users/me/Apps/YarGPT.app"])
  const none = fakes({ files: ["/Users/me/YarGPT.app"] })
  assert.equal(await none.bridge.showYarGPTApp(), false)
  assert.deepEqual(none.calls, [
    ["exists", "/Applications/YarGPT.app"],
    ["exists", "/Users/me/Apps/YarGPT.app"],
  ])
})

test("the settings channels answer only the trusted page", async () => {
  const handlers = new Map()
  const ipcMain = { handle: (channel, fn) => handlers.set(channel, fn) }
  const { calls, bridge } = fakes()
  registerSettingsIPC(ipcMain, bridge, (event) => event.trusted)
  assert.deepEqual([...handlers.keys()], settingsMethods.map((name) => `settings:${name}`))
  for (const [, handler] of handlers) {
    await assert.rejects(handler({ trusted: false }, "now"), /not allowed/)
  }
  assert.deepEqual(calls, [])
  assert.deepEqual(await handlers.get("settings:restartServer")({ trusted: true }, "idle"), { ok: true })
  // A path that the page sends does not reach the bridge.
  await handlers.get("settings:revealLog")({ trusted: true }, "/etc/passwd")
  assert.deepEqual(calls.at(-1), ["showItemInFolder", logFile])
  const chosen = fakes({ chosen: "/opt/agy" })
  const chooser = new Map()
  registerSettingsIPC({ handle: (channel, fn) => chooser.set(channel, fn) }, chosen.bridge, () => true)
  assert.equal(await chooser.get("settings:chooseProgram")({}, "agy"), "/opt/agy")
  assert.equal(chosen.calls[0][1].title, "Choose the Antigravity program")
  // chooseClaude, for an older server's page, takes no argument from the page.
  assert.equal(await chooser.get("settings:chooseClaude")({}, "agy"), "/opt/agy")
  assert.equal(chosen.calls[1][1].title, "Choose the Claude Code program")
  // showYarGPTApp takes no argument: a path from the page is not shown.
  calls.length = 0
  assert.equal(await handlers.get("settings:showYarGPTApp")({ trusted: true }, "/etc/passwd"), false)
  assert.deepEqual(calls, [
    ["exists", "/Applications/YarGPT.app"],
    ["exists", "/Users/me/Apps/YarGPT.app"],
  ])
})

test("settingsAPI reads the settings and asks for a restart with a JSON body", async (t) => {
  const log = []
  const server = http.createServer((req, res) => {
    let body = ""
    req.on("data", (chunk) => (body += chunk))
    req.on("end", () => {
      log.push(`${req.method} ${req.url} ${body}`)
      if (req.method !== "GET" && req.headers["content-type"] !== "application/json") {
        res.writeHead(403).end()
      } else if (req.url === "/api/settings") {
        res.writeHead(200, { "Content-Type": "application/json" }).end('{"startError":"bad"}')
      } else if (body === '{"when":"idle"}') {
        res.writeHead(409, { "Content-Type": "application/json" }).end('{"key":"","message":"no","error":"no"}')
      } else {
        res.writeHead(501).end("not json")
      }
    })
  })
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve))
  t.after(() => new Promise((resolve) => server.close(resolve)))
  const api = settingsAPI(`http://127.0.0.1:${server.address().port}`)
  assert.deepEqual(await api.settings(), { status: 200, statusText: "OK", body: { startError: "bad" } })
  assert.deepEqual(await api.restart("idle"), { status: 409, statusText: "Conflict", body: { key: "", message: "no", error: "no" } })
  assert.deepEqual(await api.restart("now"), { status: 501, statusText: "Not Implemented", body: null })
  assert.deepEqual(log, ["GET /api/settings ", 'POST /api/restart {"when":"idle"}', 'POST /api/restart {"when":"now"}'])

  const closed = http.createServer()
  await new Promise((resolve) => closed.listen(0, "127.0.0.1", resolve))
  const port = closed.address().port
  await new Promise((resolve) => closed.close(resolve))
  assert.equal(await settingsAPI(`http://127.0.0.1:${port}`).settings(), null)
})

test("settingsAPI sends the key with a restart, and none without a key", async (t) => {
  const seen = []
  const server = http.createServer((req, res) => {
    seen.push(`${req.method} ${req.url} ${req.headers["x-handful-key"] ?? "-"}`)
    res.writeHead(202, { "Content-Type": "application/json" }).end("{}")
  })
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve))
  t.after(() => new Promise((resolve) => server.close(resolve)))
  const base = `http://127.0.0.1:${server.address().port}`
  let key = "k1"
  const api = settingsAPI(base, fetch, () => key)
  await api.settings()
  await api.restart("idle")
  key = null
  await api.restart("idle")
  assert.deepEqual(seen, ["GET /api/settings -", "POST /api/restart k1", "POST /api/restart -"])
})

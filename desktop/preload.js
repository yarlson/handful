// The bridges between the page and the main process: window.handfulUpdater
// for the updater, window.handfulSettings for the Settings page,
// window.handfulUnsaved for unsaved bot settings, and the page's
// handful:pair-request event for the Dock badge. The main process answers
// only the main frame of the server's page.
const { contextBridge, ipcRenderer } = require("electron")

// The same list as bridgeMethods in updater.js. A sandboxed preload can
// require only electron, so it cannot import that list.
const methods = [
  "download",
  "cancelDownload",
  "later",
  "skip",
  "restartNow",
  "updateWhenIdle",
  "cancelUpdate",
  "waitLonger",
  "retry",
  "openReleasePage",
  "check",
]

const updater = {
  get: () => ipcRenderer.invoke("updater:get"),
  onChange(callback) {
    const listener = (_event, state) => callback(state)
    ipcRenderer.on("updater:state", listener)
    return () => ipcRenderer.removeListener("updater:state", listener)
  },
}
for (const name of methods) updater[name] = () => ipcRenderer.invoke(`updater:${name}`)

contextBridge.exposeInMainWorld("handfulUpdater", updater)

// The methods of settingsMethods in settings-bridge.js.
//   restartServer("now" | "idle") -> {ok: true} | {ok: false, error}
//   chooseProgram("claude" | "codexAcp" | "agy") -> the chosen program's path, or null
//   chooseClaude() is chooseProgram("claude"), for an older server's page
//   openFile() opens config.json in the default editor
//   revealFile() shows config.json in the Finder, revealLog() the server log
//   showYarGPTApp() shows the old app in the Finder -> whether it found one
contextBridge.exposeInMainWorld("handfulSettings", {
  restartServer: (when) => ipcRenderer.invoke("settings:restartServer", when),
  chooseProgram: (key) => ipcRenderer.invoke("settings:chooseProgram", key),
  chooseClaude: () => ipcRenderer.invoke("settings:chooseClaude"),
  openFile: () => ipcRenderer.invoke("settings:openFile"),
  revealFile: () => ipcRenderer.invoke("settings:revealFile"),
  revealLog: () => ipcRenderer.invoke("settings:revealLog"),
  showYarGPTApp: () => ipcRenderer.invoke("settings:showYarGPTApp"),
})

// The page reports whether it holds unsaved edits. This object also tells the
// page that the app asks when beforeunload refuses (unsaved-edits.js); in an
// app without it, a refused reload or close does nothing, without a word.
contextBridge.exposeInMainWorld("handfulUnsaved", {
  change: (unsaved) => ipcRenderer.send("unsaved:change", unsaved === true),
})

// The page fires handful:pair-request with detail 1 while a phone waits to
// pair, and 0 when the request ends.
window.addEventListener("handful:pair-request", (event) => ipcRenderer.send("pair:change", event.detail === 1))

import { afterEach, assert, test, vi } from "vitest"
import { api, isNotFound, onKeyLost } from "./api.ts"

type Call = { method: string; url: string; body: unknown }

// stubFetch records each request and answers with status.
function stubFetch(status: number) {
  const calls: Call[] = []
  vi.stubGlobal("fetch", async (url: string, init: RequestInit) => {
    calls.push({
      method: init.method ?? "",
      url,
      body: typeof init.body === "string" ? JSON.parse(init.body) : undefined,
    })
    return new Response(status === 204 ? null : JSON.stringify({ id: "x" }), { status })
  })
  return calls
}

afterEach(() => {
  vi.unstubAllGlobals()
})

test("team and goal calls go to the server's routes with their bodies", async () => {
  const calls = stubFetch(200)
  await api.createTeam({
    name: "Ship",
    instructions: "Ship it.",
    memberIds: ["a1"],
    leadId: "a1",
    agreement: "Tests pass.",
  })
  await api.updateTeam("t1", { goalBudget: 12 })
  await api.board("t1")
  await api.extendGoal("g1", 10)
  assert.deepEqual(calls, [
    {
      method: "POST",
      url: "/api/teams",
      body: {
        name: "Ship",
        instructions: "Ship it.",
        memberIds: ["a1"],
        leadId: "a1",
        agreement: "Tests pass.",
      },
    },
    { method: "PATCH", url: "/api/teams/t1", body: { goalBudget: 12 } },
    { method: "GET", url: "/api/teams/t1/board", body: undefined },
    { method: "POST", url: "/api/goals/g1/extend", body: { turns: 10 } },
  ])
})

test("starting the plan posts to its route", async () => {
  const calls = stubFetch(200)
  await api.startNextGoal("t1")
  assert.deepEqual(calls, [{ method: "POST", url: "/api/teams/t1/goal-queue/start", body: {} }])
})

test("routine calls go to the server's routes with their bodies", async () => {
  const calls = stubFetch(200)
  await api.createRoutine("b1", { name: "Standup", prompt: "Sum up.", schedule: "@daily" })
  await api.updateRoutine("r1", { schedule: "@every 2h" })
  await api.updateRoutine("r1", { enabled: false })
  await api.updateRoutine("r1", { limits: { maxTurns: 20, maxBudgetUsd: 1.5, allowGrants: true } })
  await api.runRoutine("r1")
  await api.runRoutine("r1", "  \n")
  await api.runRoutine("r1", "Issue #12 was opened.\n")
  assert.deepEqual(calls, [
    {
      method: "POST",
      url: "/api/bots/b1/routines",
      body: { name: "Standup", prompt: "Sum up.", schedule: "@daily" },
    },
    { method: "PATCH", url: "/api/routines/r1", body: { schedule: "@every 2h" } },
    { method: "PATCH", url: "/api/routines/r1", body: { enabled: false } },
    {
      method: "PATCH",
      url: "/api/routines/r1",
      body: { limits: { maxTurns: 20, maxBudgetUsd: 1.5, allowGrants: true } },
    },
    { method: "POST", url: "/api/routines/r1/run", body: {} },
    { method: "POST", url: "/api/routines/r1/run", body: {} },
    { method: "POST", url: "/api/routines/r1/run", body: { text: "Issue #12 was opened.\n" } },
  ])
})

test("trigger URL token calls go to the server's routes", async () => {
  const calls = stubFetch(200)
  await api.newRoutineToken("r1")
  await api.deleteRoutineToken("r1")
  assert.deepEqual(calls, [
    { method: "POST", url: "/api/routines/r1/token", body: {} },
    { method: "DELETE", url: "/api/routines/r1/token", body: undefined },
  ])
})

test("GitHub trigger calls go to their routine's routes", async () => {
  const calls = stubFetch(200)
  const spec = {
    repo: "owner/name",
    category: "issue" as const,
    action: "opened",
    filters: [{ field: "labels", op: "is_one_of", value: "bug" }],
    skipMine: true,
    skipBots: false,
  }
  await api.addGitHubTrigger("r1", spec)
  await api.deleteGitHubTrigger("r1", "gt1")
  assert.deepEqual(calls, [
    { method: "POST", url: "/api/routines/r1/github-triggers", body: spec },
    { method: "DELETE", url: "/api/routines/r1/github-triggers/gt1", body: undefined },
  ])
})

test("event run calls go to the server's routes", async () => {
  const calls = stubFetch(200)
  await api.routineRuns("r1")
  await api.run("t1")
  await api.run("t1", 42)
  await api.stopRun("t1")
  assert.deepEqual(calls, [
    { method: "GET", url: "/api/routines/r1/runs", body: undefined },
    { method: "GET", url: "/api/runs/t1", body: undefined },
    { method: "GET", url: "/api/runs/t1?after=42", body: undefined },
    { method: "POST", url: "/api/runs/t1/stop", body: {} },
  ])
})

test("task calls go to the server's routes with their bodies", async () => {
  const calls = stubFetch(200)
  await api.userTask("t1", { text: "Ship CSV export.", startNow: true })
  await api.handOver("t2", { fromTeamId: "t1", text: "Spec it." })
  await api.takeTask("g1")
  await api.takeTask("g1", 2)
  await api.pushBack("g2", "Not ours.")
  await api.answerTask("g3", "macOS 15.")
  await api.pinTask("g4", true)
  await api.pinTask("g4", false)
  await api.stopTask("g5")
  await api.reopenTask("g5")
  await api.withdrawTask("g6")
  await api.approveTask("g7")
  await api.changesTask("g7", "Add a test.")
  await api.taskEvents("g7")
  await api.needsYou()
  await api.makeTask("t1", { text: "Clean up", turnIds: ["u1", "u2"] })
  await api.waitForBudget("t1")
  await api.updateTeam("t1", { dailyBudget: 400 })
  await api.updateTeam("t1", { decisionMinutes: 45, inboxMax: 8, inboxPerSender: 2 })
  assert.deepEqual(calls, [
    {
      method: "POST",
      url: "/api/teams/t1/tasks",
      body: { text: "Ship CSV export.", startNow: true },
    },
    { method: "POST", url: "/api/teams/t2/handoffs", body: { fromTeamId: "t1", text: "Spec it." } },
    { method: "POST", url: "/api/tasks/g1/take", body: { position: 0 } },
    { method: "POST", url: "/api/tasks/g1/take", body: { position: 2 } },
    { method: "POST", url: "/api/tasks/g2/push-back", body: { text: "Not ours." } },
    { method: "POST", url: "/api/tasks/g3/answer", body: { text: "macOS 15." } },
    { method: "POST", url: "/api/tasks/g4/pin", body: {} },
    { method: "DELETE", url: "/api/tasks/g4/pin", body: {} },
    { method: "POST", url: "/api/tasks/g5/stop", body: {} },
    { method: "POST", url: "/api/tasks/g5/reopen", body: {} },
    { method: "POST", url: "/api/tasks/g6/withdraw", body: {} },
    { method: "POST", url: "/api/tasks/g7/approve", body: {} },
    { method: "POST", url: "/api/tasks/g7/changes", body: { text: "Add a test." } },
    { method: "GET", url: "/api/tasks/g7/events", body: undefined },
    { method: "GET", url: "/api/needs-you", body: undefined },
    { method: "POST", url: "/api/teams/t1/tasks/from-turns", body: { text: "Clean up", turnIds: ["u1", "u2"] } },
    { method: "POST", url: "/api/teams/t1/budget/wait", body: {} },
    { method: "PATCH", url: "/api/teams/t1", body: { dailyBudget: 400 } },
    {
      method: "PATCH",
      url: "/api/teams/t1",
      body: { decisionMinutes: 45, inboxMax: 8, inboxPerSender: 2 },
    },
  ])
})

test("ordering the plan posts to its route and returns nothing", async () => {
  const calls = stubFetch(204)
  assert.strictEqual(await api.orderPlan("t1", ["g5", "g4"]), undefined)
  assert.deepEqual(calls, [{ method: "POST", url: "/api/teams/t1/plan", body: { order: ["g5", "g4"] } }])
})

test("a failed request throws the server's error without its invalid input prefix", async () => {
  vi.stubGlobal("fetch", async () =>
    Response.json({ error: "invalid input: Dev's inbox is full (10 waiting)." }, { status: 400 }),
  )
  const err = await api.userTask("t1", { text: "Again." }).catch((e: Error) => e)
  assert.strictEqual((err as Error).message, "Dev's inbox is full (10 waiting).")
})

test("a failed request without a server error throws its status", async () => {
  vi.stubGlobal("fetch", async () => Response.json({}, { status: 502 }))
  const err = await api.board("t1").catch((e: Error) => e)
  assert.strictEqual((err as Error).message, "GET /api/teams/t1/board failed with 502")
  assert.isFalse(isNotFound(err), "a 502")
})

test("a 404 is not found, and a thrown error without a status is not", async () => {
  vi.stubGlobal("fetch", async () => Response.json({ error: "entry e1 not found" }, { status: 404 }))
  const err = await api.entry("b1", "e1").catch((e: Error) => e)
  assert.isTrue(isNotFound(err))
  assert.strictEqual((err as Error).message, "entry e1 not found")
  assert.isFalse(isNotFound(new Error("Failed to fetch")))
})

test("one entry is read from its chat's route, with its id encoded", async () => {
  const calls = stubFetch(200)
  await api.entry("b1", "e/1?")
  assert.deepEqual(calls, [{ method: "GET", url: "/api/bots/b1/entries/e%2F1%3F", body: undefined }])
})

test("a message carries the draft's nonce, its files with their names and the questions it answers", async () => {
  const calls = stubFetch(202)
  await api.send("b1", "hi", "n1")
  await api.send("b1", "look", "n2", [{ data: "aGk=", name: "notes.md" }], ["q1"])
  assert.deepEqual(calls, [
    { method: "POST", url: "/api/bots/b1/messages", body: { text: "hi", media: [], names: [], clientNonce: "n1" } },
    {
      method: "POST",
      url: "/api/bots/b1/messages",
      body: { text: "look", media: ["aGk="], names: ["notes.md"], clientNonce: "n2", answers: ["q1"] },
    },
  ])
})

test("saveKey posts the pasted key to /api/key", async () => {
  const calls = stubFetch(204)
  await api.saveKey("abc")
  assert.deepEqual(calls, [{ method: "POST", url: "/api/key", body: { key: "abc" } }])
})

test("only a 401 runs what onKeyLost set", async () => {
  let lost = 0
  onKeyLost(() => lost++)
  for (const status of [400, 403, 404, 500]) {
    vi.stubGlobal("fetch", async () => Response.json({ error: "x" }, { status }))
    await api.createBot("Ana", "").catch(() => {})
  }
  assert.equal(lost, 0)
  vi.stubGlobal("fetch", async () => Response.json({ error: "x" }, { status: 401 }))
  await api.createBot("Ana", "").catch(() => {})
  assert.equal(lost, 1)
  onKeyLost(() => {})
})

test("settings and restart calls go to the server's routes with their bodies", async () => {
  const calls = stubFetch(200)
  await api.settings()
  await api.patchSettings({ maxParallel: 4, model: null })
  await api.resetSettingsFile()
  await api.restart("idle")
  await api.restart("now")
  await api.cancelRestart()
  assert.deepEqual(calls, [
    { method: "GET", url: "/api/settings", body: undefined },
    { method: "PATCH", url: "/api/settings", body: { maxParallel: 4, model: null } },
    { method: "PUT", url: "/api/settings/file", body: {} },
    { method: "POST", url: "/api/restart", body: { when: "idle" } },
    { method: "POST", url: "/api/restart", body: { when: "now" } },
    { method: "DELETE", url: "/api/restart", body: undefined },
  ])
})

test("the engines call asks the server which engine programs it finds", async () => {
  const calls = stubFetch(200)
  await api.engines()
  assert.deepEqual(calls, [{ method: "GET", url: "/api/engines", body: undefined }])
})

test("phone access calls go to the server's routes with their bodies", async () => {
  const calls = stubFetch(200)
  await api.phone()
  await api.phoneOn({
    proxy: "cloudflare",
    hosts: ["phone.example.com"],
    teamDomain: "you.cloudflareaccess.com",
    aud: "abc",
  })
  await api.phoneOff()
  await api.startPairing("chat+approve")
  await api.setPairingScope("view")
  await api.decidePairing("r/1", "allow")
  await api.decidePairing("r2", "deny")
  await api.phoneSessions()
  await api.revokePhone("s/1")
  await api.revokeAllPhones()
  await api.pair("k7qm2xpd9wtr", "Pixel 8")
  await api.pairStatus()
  assert.deepEqual(calls, [
    { method: "GET", url: "/api/phone", body: undefined },
    {
      method: "POST",
      url: "/api/phone/on",
      body: { proxy: "cloudflare", hosts: ["phone.example.com"], teamDomain: "you.cloudflareaccess.com", aud: "abc" },
    },
    { method: "POST", url: "/api/phone/off", body: {} },
    { method: "POST", url: "/api/phone/pairing", body: { scope: "chat+approve" } },
    { method: "PATCH", url: "/api/phone/pairing", body: { scope: "view" } },
    { method: "POST", url: "/api/phone/pairing/r%2F1", body: { decision: "allow" } },
    { method: "POST", url: "/api/phone/pairing/r2", body: { decision: "deny" } },
    { method: "GET", url: "/api/phone/sessions", body: undefined },
    { method: "DELETE", url: "/api/phone/sessions/s%2F1", body: undefined },
    { method: "DELETE", url: "/api/phone/sessions", body: undefined },
    { method: "POST", url: "/pair", body: { code: "k7qm2xpd9wtr", deviceName: "Pixel 8" } },
    { method: "GET", url: "/pair-status", body: undefined },
  ])
})

test("a chat's entries come as a window of its newest, an older page, or the changes since a rev", async () => {
  vi.stubGlobal("fetch", async (url: string, init: RequestInit) => {
    calls.push({ method: init.method ?? "", url, body: undefined })
    return new Response(JSON.stringify({ entries: [{ id: "e1" }] }), { status: 200 })
  })
  const calls: Call[] = []
  assert.deepEqual(await api.entryWindow("b1", 200), [{ id: "e1" }] as never)
  await api.entryWindow("b1", 200, 31)
  assert.deepEqual(await api.entries("b1", 7), [{ id: "e1" }] as never)
  assert.deepEqual(
    calls.map((c) => `${c.method} ${c.url}`),
    [
      "GET /api/bots/b1/entries?limit=200",
      "GET /api/bots/b1/entries?limit=200&before=31",
      "GET /api/bots/b1/entries?after=7",
    ],
  )
})

test("a bot's usage comes from its usage route", async () => {
  const calls = stubFetch(200)
  await api.usage("b1")
  assert.deepEqual(calls, [{ method: "GET", url: "/api/bots/b1/usage", body: undefined }])
})

test("the plan's usage windows come from their route", async () => {
  const calls = stubFetch(200)
  await api.planWindows()
  assert.deepEqual(calls, [{ method: "GET", url: "/api/plan-windows", body: undefined }])
})

test("each bot's spend of a period comes from the spend route", async () => {
  const calls = stubFetch(200)
  await api.spend("24h")
  await api.spend("7d")
  assert.deepEqual(calls, [
    { method: "GET", url: "/api/spend?period=24h", body: undefined },
    { method: "GET", url: "/api/spend?period=7d", body: undefined },
  ])
})

test("a bot's own skills are listed, read and deleted on the bot's skills route", async () => {
  const calls = stubFetch(204)
  await api.botSkills("b1")
  await api.botSkill("b1", "deploy")
  await api.deleteBotSkill("b1", "deploy")
  assert.deepEqual(calls, [
    { method: "GET", url: "/api/bots/b1/skills", body: undefined },
    { method: "GET", url: "/api/bots/b1/skills/deploy", body: undefined },
    { method: "DELETE", url: "/api/bots/b1/skills/deploy", body: undefined },
  ])
})

test("a bot's settings, its hue among them, patch the bot's route", async () => {
  const calls = stubFetch(200)
  await api.updateBot("b1", { name: "Ana", hue: "lime" })
  assert.deepEqual(calls, [{ method: "PATCH", url: "/api/bots/b1", body: { name: "Ana", hue: "lime" } }])
})

test("Stop turn posts to its own route, and Stop keeps its route", async () => {
  const calls = stubFetch(200)
  await api.stopTurn("b1")
  await api.interrupt("b1")
  assert.deepEqual(calls, [
    { method: "POST", url: "/api/bots/b1/stop-turn", body: {} },
    { method: "POST", url: "/api/bots/b1/interrupt", body: {} },
  ])
})

test("a chat search sends its query encoded, so that & # % and spaces stay text", async () => {
  const calls = stubFetch(200)
  await api.searchEntries("b1", "50% & #2 a+b")
  assert.deepEqual(calls, [{ method: "GET", url: "/api/bots/b1/search?q=50%25%20%26%20%232%20a%2Bb", body: undefined }])
})

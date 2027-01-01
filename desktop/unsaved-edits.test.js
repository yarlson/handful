const assert = require("node:assert/strict")
const { test } = require("node:test")
const { createUnsavedEdits } = require("./unsaved-edits")

const keepEditing = 0
const discard = 1

// fakes answers each dialog with answer, a button's index or a function that returns one.
function fakes({ answer = keepEditing, leaving = false } = {}) {
  const dialogs = []
  const edits = createUnsavedEdits({
    showDialog: (options) => {
      dialogs.push(options)
      return typeof answer === "function" ? answer(edits) : answer
    },
    isLeaving: () => leaving,
  })
  return { edits, dialogs }
}

// unload is a reload or a close that the page refuses; it returns whether it goes on.
function unload(edits) {
  let goesOn = false
  edits.handlePreventUnload({
    preventDefault: () => {
      goesOn = true
    },
  })
  return goesOn
}

test("a refused unload asks Discard changes?, and Escape keeps editing", () => {
  const { edits, dialogs } = fakes()
  unload(edits)
  assert.deepEqual(dialogs, [
    {
      type: "warning",
      message: "Discard changes?",
      detail: "The settings you changed are not saved.",
      buttons: ["Keep editing", "Discard"],
      defaultId: 0,
      cancelId: 0,
    },
  ])
})

test("Discard lets the unload go on, and Keep editing stops it", () => {
  assert.equal(unload(fakes({ answer: discard }).edits), true)
  assert.equal(unload(fakes({ answer: keepEditing }).edits), false)
})

test("a second close while the question is open shows no second dialog and does not close", () => {
  let second
  let asking
  const { edits, dialogs } = fakes({
    answer: (open) => {
      second = unload(open)
      asking = open.isAsking()
      return discard
    },
  })
  assert.equal(unload(edits), true)
  assert.equal(second, false)
  assert.equal(asking, true)
  assert.equal(edits.isAsking(), false)
  assert.equal(dialogs.length, 1)
})

test("a close while the question is open is stopped, and a close at another time goes on", () => {
  const close = (edits) => {
    let stopped = false
    edits.handleClose({
      preventDefault: () => {
        stopped = true
      },
    })
    return stopped
  }
  let during
  const { edits } = fakes({
    answer: (open) => {
      during = close(open)
      return discard
    },
  })
  assert.equal(close(edits), false)
  unload(edits)
  assert.equal(during, true)
  assert.equal(close(edits), false)
})

test("the next unload asks again after Keep editing, and after a dialog that failed", () => {
  const kept = fakes()
  unload(kept.edits)
  unload(kept.edits)
  assert.equal(kept.dialogs.length, 2)

  const failed = fakes({
    answer: () => {
      throw new Error("no window")
    },
  })
  assert.throws(() => unload(failed.edits), /no window/)
  assert.throws(() => unload(failed.edits), /no window/)
})

test("an app that quits with the user's consent does not ask again", () => {
  const { edits, dialogs } = fakes({ leaving: true })
  assert.equal(unload(edits), true)
  assert.equal(dialogs.length, 0)
})

test("mayDiscard asks only while the page reports unsaved edits", () => {
  const { edits, dialogs } = fakes()
  assert.equal(edits.any(), false)
  assert.equal(edits.mayDiscard(), true)
  edits.change(true)
  assert.equal(edits.any(), true)
  assert.equal(edits.mayDiscard(), false)
  edits.change(false)
  assert.equal(edits.mayDiscard(), true)
  assert.equal(dialogs.length, 1)
})

test("mayDiscard goes on after Discard", () => {
  const { edits } = fakes({ answer: discard })
  edits.change(true)
  assert.equal(edits.mayDiscard(), true)
})

test("a report that is not a boolean counts as no unsaved edits", () => {
  const { edits } = fakes()
  edits.change("yes")
  assert.equal(edits.any(), false)
})

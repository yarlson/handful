// The question before a reload, a close, a quit or an update drops the bot
// settings that the page holds unsaved. Electron shows no dialog of its own
// for a page's beforeunload: it refuses the unload without a word. Electron
// comes in as dependencies, so the tests run without it.

// The words of DiscardDialog in ui/src/components/leave.tsx.
const discardDialog = {
  type: "warning",
  message: "Discard changes?",
  detail: "The settings you changed are not saved.",
  buttons: ["Keep editing", "Discard"],
  defaultId: 0,
  cancelId: 0,
}

// createUnsavedEdits follows the page's unsaved edits.
//   showDialog(options): shows the dialog, blocks until the answer, and
//     returns the index of the chosen button
//   isLeaving(): whether the app quits already with the user's consent
function createUnsavedEdits({ showDialog, isLeaving }) {
  let unsaved = false
  let asking = false

  // ask returns whether the user chose Discard. Events still arrive while the
  // dialog is open; a second close then counts as Keep editing.
  function ask() {
    if (asking) return false
    asking = true
    try {
      return discardDialog.buttons[showDialog(discardDialog)] === "Discard"
    } finally {
      asking = false
    }
  }

  return {
    // change takes the page's report. It comes from the page, so only true counts.
    change(value) {
      unsaved = value === true
    },
    // any reports whether the page holds unsaved edits.
    any: () => unsaved,
    // isAsking reports whether the dialog is open now.
    isAsking: () => asking,
    // mayDiscard asks when there are unsaved edits, and returns whether to go on.
    mayDiscard: () => !unsaved || ask(),
    // handleClose stops a close of the window while the dialog is open. Electron
    // takes a second close as final, and would close without the answer.
    handleClose(event) {
      if (asking) event.preventDefault()
    },
    // handlePreventUnload answers will-prevent-unload, which fires when the
    // page's beforeunload refuses. preventDefault lets the unload go on.
    handlePreventUnload(event) {
      if (isLeaving() || ask()) event.preventDefault()
    },
  }
}

module.exports = { discardDialog, createUnsavedEdits }

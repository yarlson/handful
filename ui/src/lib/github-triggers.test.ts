import { assert, test } from "vitest"
import type { GitHubTriggerSpec } from "./api"
import {
  ACTIONS,
  CATEGORIES,
  eventWords,
  FIELDS,
  filteredLine,
  filterWords,
  isYesNo,
  newDraft,
  newFilter,
  opsOf,
  skipOff,
  specOf,
  withCategory,
  withField,
} from "./github-triggers"

test("a new trigger is any pull request event with no filter and both skips on", () => {
  assert.deepEqual(newDraft(), {
    repo: "",
    category: "pull_request",
    action: "",
    filters: [],
    skipMine: true,
    skipBots: true,
  })
})

test("the form offers the categories, actions and fields that the server takes", () => {
  assert.deepEqual(CATEGORIES, [
    { value: "pull_request", label: "Pull request" },
    { value: "issue", label: "Issue" },
    { value: "release", label: "Release" },
  ])
  assert.deepEqual(ACTIONS, {
    pull_request: ["opened", "closed", "merged", "reopened", "assigned", "unassigned", "labeled", "unlabeled"],
    issue: ["opened", "closed", "reopened", "assigned", "unassigned", "labeled", "unlabeled"],
    release: ["published"],
  })
  assert.deepEqual(FIELDS, {
    pull_request: [
      { value: "author", label: "Author" },
      { value: "title", label: "Title" },
      { value: "body", label: "Body" },
      { value: "base_branch", label: "Base branch" },
      { value: "head_branch", label: "Head branch" },
      { value: "labels", label: "Labels" },
      { value: "is_draft", label: "Is draft" },
      { value: "is_merged", label: "Is merged" },
    ],
    issue: [
      { value: "author", label: "Author" },
      { value: "title", label: "Title" },
      { value: "body", label: "Body" },
      { value: "labels", label: "Labels" },
    ],
    release: [],
  })
})

test("is draft and is merged take only equals; other fields take every operator", () => {
  assert.isTrue(isYesNo("is_draft"))
  assert.isTrue(isYesNo("is_merged"))
  assert.isFalse(isYesNo("labels"))
  assert.deepEqual(
    opsOf("is_merged").map((o) => o.value),
    ["equals"],
  )
  assert.deepEqual(
    opsOf("title").map((o) => o.label),
    ["equals", "contains", "starts with", "is one of", "is not one of", "matches regex"],
  )
})

const draft: GitHubTriggerSpec = {
  repo: " owner/name ",
  category: "pull_request",
  action: "merged",
  filters: [
    { field: "labels", op: "is_one_of", value: "bug" },
    { field: "base_branch", op: "equals", value: "main" },
  ],
  skipMine: false,
  skipBots: true,
}

test("a new category resets the action and keeps only the filters that it has", () => {
  assert.deepEqual(withCategory(draft, "issue"), {
    ...draft,
    category: "issue",
    action: "",
    filters: [{ field: "labels", op: "is_one_of", value: "bug" }],
  })
  assert.deepEqual(withCategory(draft, "release").filters, [])
})

test("a new filter row tests the category's first field with equals", () => {
  assert.deepEqual(newFilter("issue"), { field: "author", op: "equals", value: "" })
})

test("a yes-or-no field gets equals true, and leaving one empties the value", () => {
  assert.deepEqual(withField({ field: "title", op: "contains", value: "fix" }, "is_draft"), {
    field: "is_draft",
    op: "equals",
    value: "true",
  })
  assert.deepEqual(withField({ field: "is_draft", op: "equals", value: "false" }, "title"), {
    field: "title",
    op: "equals",
    value: "",
  })
  assert.deepEqual(withField({ field: "title", op: "contains", value: "fix" }, "body"), {
    field: "body",
    op: "contains",
    value: "fix",
  })
})

test("the saved trigger has the repository trimmed and the rest as drafted", () => {
  assert.deepEqual(specOf(draft), { ...draft, repo: "owner/name" })
})

test("a trigger's event and filters read as words", () => {
  assert.equal(eventWords({ category: "pull_request", action: "opened" }), "pull request opened")
  assert.equal(eventWords({ category: "issue", action: "" }), "any issue event")
  assert.equal(
    filterWords({ field: "base_branch", op: "is_not_one_of", value: 'main,"dev"' }),
    'base branch is not one of "main,\\"dev\\""',
  )
})

test("the filtered count reads as a line", () => {
  assert.equal(filteredLine(0), "0 events filtered out today")
  assert.equal(filteredLine(1), "1 event filtered out today")
  assert.equal(filteredLine(14), "14 events filtered out today")
})

test("the loop warning shows when either skip is off", () => {
  assert.isFalse(skipOff({ skipMine: true, skipBots: true }))
  assert.isTrue(skipOff({ skipMine: false, skipBots: true }))
  assert.isTrue(skipOff({ skipMine: true, skipBots: false }))
})

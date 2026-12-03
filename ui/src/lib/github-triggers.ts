// GitHub triggers: the choices of the trigger form and the words of a saved trigger. The
// server checks every field again (core/githubmatch.go); these lists only offer its values.

import type { GitHubCategory, GitHubFilter, GitHubTrigger, GitHubTriggerSpec } from "@/lib/api"

export const CATEGORIES: readonly { value: GitHubCategory; label: string }[] = [
  { value: "pull_request", label: "Pull request" },
  { value: "issue", label: "Issue" },
  { value: "release", label: "Release" },
]

// ACTIONS are the actions that GitHub's events feed reports, per category.
export const ACTIONS: Record<GitHubCategory, readonly string[]> = {
  pull_request: ["opened", "closed", "merged", "reopened", "assigned", "unassigned", "labeled", "unlabeled"],
  issue: ["opened", "closed", "reopened", "assigned", "unassigned", "labeled", "unlabeled"],
  release: ["published"],
}

// FIELDS are the fields that a filter can test, per category, with their labels.
export const FIELDS: Record<GitHubCategory, readonly { value: string; label: string }[]> = {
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
}

const OPS = [
  { value: "equals", label: "equals" },
  { value: "contains", label: "contains" },
  { value: "starts_with", label: "starts with" },
  { value: "is_one_of", label: "is one of" },
  { value: "is_not_one_of", label: "is not one of" },
  { value: "matches_regex", label: "matches regex" },
] as const

// MAX_FILTERS is the most filters that the server takes on one trigger.
export const MAX_FILTERS = 10

// isYesNo reports whether field takes only "equals", with "true" or "false".
export function isYesNo(field: string): boolean {
  return field === "is_draft" || field === "is_merged"
}

// opsOf returns the operators that a filter on field can use.
export function opsOf(field: string): readonly { value: string; label: string }[] {
  return isYesNo(field) ? OPS.slice(0, 1) : OPS
}

// newDraft returns the form of a new trigger: any pull request event, no filter, both skips on.
export function newDraft(): GitHubTriggerSpec {
  return { repo: "", category: "pull_request", action: "", filters: [], skipMine: true, skipBots: true }
}

// withCategory changes the category of draft d: the action goes back to any action, and the
// filters keep only the rows whose field the new category has.
export function withCategory(d: GitHubTriggerSpec, category: GitHubCategory): GitHubTriggerSpec {
  const fields = FIELDS[category].map((f) => f.value)
  return { ...d, category, action: "", filters: d.filters.filter((f) => fields.includes(f.field)) }
}

// newFilter returns a new filter row for a trigger on category.
export function newFilter(category: GitHubCategory): GitHubFilter {
  return { field: FIELDS[category][0].value, op: "equals", value: "" }
}

// withField changes the field of filter f. A yes-or-no field gets "equals true"; a move from a
// yes-or-no field to a text field empties the value.
export function withField(f: GitHubFilter, field: string): GitHubFilter {
  if (isYesNo(field)) return { field, op: "equals", value: "true" }
  if (isYesNo(f.field)) return { field, op: "equals", value: "" }
  return { ...f, field }
}

// specOf returns the trigger that draft d saves, with the repository trimmed.
export function specOf(d: GitHubTriggerSpec): GitHubTriggerSpec {
  return { ...d, repo: d.repo.trim() }
}

// skipOff reports whether draft d has a skip off, so that a bot's own action on GitHub can
// start the routine again.
export function skipOff(d: Pick<GitHubTriggerSpec, "skipMine" | "skipBots">): boolean {
  return !d.skipMine || !d.skipBots
}

// eventWords words the event of trigger t: "pull request opened", or "any issue event".
export function eventWords(t: Pick<GitHubTrigger, "category" | "action">): string {
  const category = t.category.replaceAll("_", " ")
  return t.action ? `${category} ${t.action}` : `any ${category} event`
}

// filterWords words filter f: `base branch equals "main"`.
export function filterWords(f: GitHubFilter): string {
  return `${f.field.replaceAll("_", " ")} ${f.op.replaceAll("_", " ")} ${JSON.stringify(f.value)}`
}

// filteredLine words how many events the skips and filters of a trigger dropped today.
export function filteredLine(n: number): string {
  return `${n} event${n === 1 ? "" : "s"} filtered out today`
}

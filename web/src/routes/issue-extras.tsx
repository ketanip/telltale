import * as React from "react"
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { Link } from "@tanstack/react-router"
import {
  BellOffIcon,
  BellIcon,
  BotIcon,
  GitPullRequestIcon,
  ThumbsDownIcon,
  ThumbsUpIcon,
  Trash2Icon,
} from "lucide-react"

import type { IssueNote } from "@/api"
import {
  addIssueNoteMutation,
  exportIssueForAgentOptions,
  getIssueAlertMuteOptions,
  getIssueClaimOptions,
  linkIssueFixMutation,
  listIssueFixesOptions,
  listIssueNotesOptions,
  listProposalsOptions,
  markIssueFixMergedMutation,
  muteIssueAlertsMutation,
  rateIssueNoteMutation,
  releaseIssueClaimMutation,
  renewIssueClaimMutation,
  unlinkIssueFixMutation,
  unmuteIssueAlertsMutation,
} from "@/api/@tanstack/react-query.gen"
import { fail, ok, when } from "@/components/app/bits"
import { timeAgo } from "@/components/app/issue-bits"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { Input } from "@/components/ui/input"
import { NativeSelect, NativeSelectOption } from "@/components/ui/native-select"
import { Textarea } from "@/components/ui/textarea"

const hoursFromNow = (h: number) =>
  new Date(Date.now() + h * 3_600_000).toISOString()

/** Mute / unmute alerts for this issue. */
export function MuteAlertsButton({ issueId }: { issueId: string }) {
  const qc = useQueryClient()
  const path = { issue: issueId }
  const q = useQuery({
    ...getIssueAlertMuteOptions({ path }),
    meta: { silent: true },
  })
  const after = (t: string) => () => {
    ok(t)
    void qc.invalidateQueries()
  }
  const mute = useMutation({
    ...muteIssueAlertsMutation(),
    onSuccess: after("Alerts muted"),
  })
  const unmute = useMutation({
    ...unmuteIssueAlertsMutation(),
    onSuccess: after("Alerts on again"),
  })
  if (q.data?.muted)
    return (
      <Button
        variant="outline"
        size="sm"
        disabled={unmute.isPending}
        onClick={() => unmute.mutate({ path })}
      >
        <BellIcon /> Unmute alerts
      </Button>
    )
  return (
    <DropdownMenu>
      <DropdownMenuTrigger render={<Button variant="outline" size="sm" />}>
        <BellOffIcon /> Mute alerts
      </DropdownMenuTrigger>
      <DropdownMenuContent align="start">
        <DropdownMenuItem
          onClick={() =>
            mute.mutate({ path, body: { until: hoursFromNow(1) } })
          }
        >
          For 1 hour
        </DropdownMenuItem>
        <DropdownMenuItem
          onClick={() =>
            mute.mutate({ path, body: { until: hoursFromNow(24) } })
          }
        >
          For 24 hours
        </DropdownMenuItem>
        <DropdownMenuItem
          onClick={() =>
            mute.mutate({ path, body: { until: hoursFromNow(24 * 7) } })
          }
        >
          For 7 days
        </DropdownMenuItem>
        <DropdownMenuItem onClick={() => mute.mutate({ path, body: {} })}>
          Until I unmute
        </DropdownMenuItem>
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

/** Copy the server-built Markdown for an agent (falls back to the local text). */
export function CopyForAgentButton({
  issueId,
  fallback,
}: {
  issueId: string
  fallback: string
}) {
  const qc = useQueryClient()
  const [busy, setBusy] = React.useState(false)
  return (
    <Button
      variant="outline"
      size="sm"
      disabled={busy}
      onClick={async () => {
        setBusy(true)
        let text = fallback
        try {
          text = await qc.fetchQuery({
            ...exportIssueForAgentOptions({ path: { issue: issueId } }),
            staleTime: 0,
          })
        } catch {
          /* use the local summary */
        }
        void navigator.clipboard?.writeText(text)
        ok("Copied for an agent")
        setBusy(false)
      }}
    >
      <BotIcon /> Copy for agent
    </Button>
  )
}

/** Claim banner, pending-proposals banner and muted banner. */
export function IssueBanners({
  issueId,
  meId,
}: {
  issueId: string
  meId?: number
}) {
  const qc = useQueryClient()
  const path = { issue: issueId }
  const claim = useQuery({
    ...getIssueClaimOptions({ path }),
    meta: { silent: true },
  })
  const proposals = useQuery({
    ...listProposalsOptions({ query: { status: "pending", limit: 100 } }),
    meta: { silent: true },
  })
  const mute = useQuery({
    ...getIssueAlertMuteOptions({ path }),
    meta: { silent: true },
  })
  const done = (t: string) => () => {
    ok(t)
    void qc.invalidateQueries()
  }
  const release = useMutation({
    ...releaseIssueClaimMutation(),
    onSuccess: done("Claim released"),
  })
  const renew = useMutation({
    ...renewIssueClaimMutation(),
    onSuccess: done("Claim renewed"),
  })
  const c = claim.data?.claimed ? claim.data.claim : undefined
  const idNum = (() => {
    const p = (proposals.data?.proposals ?? []).filter(
      (x) =>
        x.path_params?.issue !== undefined &&
        String(x.path_params.issue).toLowerCase() === issueId.toLowerCase()
    )
    return p
  })()
  const pend = idNum.length
  return (
    <>
      {c ? (
        <Alert>
          <BotIcon />
          <AlertTitle>
            Claimed by {c.holder_name}
            {c.holder_type === "agent" ? " (agent)" : ""}
          </AlertTitle>
          <AlertDescription className="flex flex-wrap items-center gap-2">
            Someone is working on this until {when(c.expires_at)}.
            {c.holder_id === meId && c.holder_type === "user" ? (
              <Button
                variant="outline"
                size="xs"
                onClick={() => renew.mutate({ path, body: {} })}
              >
                Renew
              </Button>
            ) : null}
            <Button
              variant="outline"
              size="xs"
              onClick={() => release.mutate({ path })}
            >
              Release claim
            </Button>
          </AlertDescription>
        </Alert>
      ) : null}
      {pend > 0 ? (
        <Alert>
          <BotIcon />
          <AlertTitle>
            {pend} agent proposal{pend === 1 ? "" : "s"} waiting for approval
          </AlertTitle>
          <AlertDescription>
            <Link to="/agents" className="underline">
              Review in the Agents inbox
            </Link>
          </AlertDescription>
        </Alert>
      ) : null}
      {mute.data?.muted ? (
        <Alert>
          <BellOffIcon />
          <AlertTitle>Alerts for this issue are muted</AlertTitle>
          <AlertDescription>
            {mute.data.muted_until
              ? `Until ${when(mute.data.muted_until)}.`
              : "Until someone unmutes them."}
          </AlertDescription>
        </Alert>
      ) : null}
    </>
  )
}

const kinds: IssueNote["kind"][] = [
  "analysis",
  "root_cause",
  "fix_plan",
  "progress",
  "handoff",
]

export function Notes({ issueId }: { issueId: string }) {
  const qc = useQueryClient()
  const path = { issue: issueId }
  const q = useQuery(listIssueNotesOptions({ path }))
  const [body, setBody] = React.useState("")
  const [kind, setKind] = React.useState<IssueNote["kind"]>("analysis")
  const add = useMutation({
    ...addIssueNoteMutation(),
    onSuccess: () => {
      setBody("")
      void qc.invalidateQueries()
    },
  })
  const rate = useMutation({
    ...rateIssueNoteMutation(),
    onSuccess: () => void qc.invalidateQueries(),
  })
  const notes = q.data?.notes ?? []
  return (
    <div className="grid gap-3">
      {notes.length === 0 && !q.isLoading ? (
        <p className="text-sm text-muted-foreground">
          No notes yet. Agents and people can leave analysis, root causes and
          fix plans here.
        </p>
      ) : null}
      {notes.map((n) => (
        <div key={n.id} className="grid gap-2 border p-3">
          <div className="flex flex-wrap items-center gap-2 text-sm">
            <span className="font-medium">{n.author_name}</span>
            {n.author_type === "agent" ? (
              <Badge variant="secondary" className="gap-1">
                <BotIcon /> agent
              </Badge>
            ) : null}
            <Badge variant="outline">{n.kind.replace("_", " ")}</Badge>
            {n.confidence !== undefined ? (
              <Badge variant="outline">
                confidence {Math.round(n.confidence * 100)}%
              </Badge>
            ) : null}
            <span className="text-xs text-muted-foreground">
              {timeAgo(n.created_at)}
            </span>
          </div>
          <p className="text-sm whitespace-pre-wrap">{n.body}</p>
          {(n.links ?? []).length ? (
            <div className="flex flex-wrap gap-2 text-xs">
              {n.links?.map((l) => (
                <a
                  key={l.url}
                  href={l.url}
                  target="_blank"
                  rel="noreferrer"
                  className="underline"
                >
                  {l.title || l.url}
                </a>
              ))}
            </div>
          ) : null}
          <div className="flex items-center gap-1">
            <Button
              variant={n.my_rating === 1 ? "secondary" : "ghost"}
              size="xs"
              onClick={() =>
                rate.mutate({
                  path: { note_id: n.id },
                  body: { rating: n.my_rating === 1 ? 0 : 1 },
                })
              }
            >
              <ThumbsUpIcon /> {n.helpful}
            </Button>
            <Button
              variant={n.my_rating === -1 ? "secondary" : "ghost"}
              size="xs"
              onClick={() =>
                rate.mutate({
                  path: { note_id: n.id },
                  body: { rating: n.my_rating === -1 ? 0 : -1 },
                })
              }
            >
              <ThumbsDownIcon /> {n.unhelpful}
            </Button>
          </div>
        </div>
      ))}
      <div className="grid gap-2">
        <Textarea
          aria-label="Add a note"
          rows={3}
          value={body}
          onChange={(e) => setBody(e.target.value)}
          placeholder="Add a note: what you found, the likely cause, the plan…"
        />
        <div className="flex items-center gap-2">
          <NativeSelect
            aria-label="Kind of note"
            value={kind}
            onChange={(e) => setKind(e.target.value as IssueNote["kind"])}
          >
            {kinds.map((k) => (
              <NativeSelectOption key={k} value={k}>
                {k.replace("_", " ")}
              </NativeSelectOption>
            ))}
          </NativeSelect>
          <Button
            size="sm"
            disabled={!body.trim() || add.isPending}
            onClick={() => add.mutate({ path, body: { body, kind } })}
          >
            Add note
          </Button>
        </div>
      </div>
    </div>
  )
}

export function Fixes({ issueId }: { issueId: string }) {
  const qc = useQueryClient()
  const path = { issue: issueId }
  const q = useQuery(listIssueFixesOptions({ path }))
  const [url, setUrl] = React.useState("")
  const [title, setTitle] = React.useState("")
  const [onMerge, setOnMerge] = React.useState<"none" | "now" | "next_release">(
    "next_release"
  )
  const refresh = () => void qc.invalidateQueries()
  const link = useMutation({
    ...linkIssueFixMutation(),
    onSuccess: () => {
      setUrl("")
      setTitle("")
      ok("Fix linked")
      refresh()
    },
    onError: (e) => fail(e, "Could not link the fix"),
    meta: { silent: true },
  })
  const unlink = useMutation({
    ...unlinkIssueFixMutation(),
    onSuccess: refresh,
  })
  const merged = useMutation({
    ...markIssueFixMergedMutation(),
    onSuccess: () => {
      ok("Marked as merged")
      refresh()
    },
  })
  const fixes = q.data?.fixes ?? []
  return (
    <div className="grid gap-3">
      {fixes.length === 0 && !q.isLoading ? (
        <p className="text-sm text-muted-foreground">No fix linked yet.</p>
      ) : null}
      {fixes.map((f) => (
        <div
          key={f.id}
          className="flex flex-wrap items-center gap-2 border p-3 text-sm"
        >
          <GitPullRequestIcon className="size-4" />
          <a
            href={f.url}
            target="_blank"
            rel="noreferrer"
            className="font-medium underline"
          >
            {f.title || f.url}
          </a>
          <Badge
            variant={
              f.status === "merged"
                ? "secondary"
                : f.status === "closed"
                  ? "outline"
                  : "default"
            }
          >
            {f.status}
          </Badge>
          <Badge variant="outline">{f.provider}</Badge>
          {f.resolve_on_merge !== "none" ? (
            <Badge variant="outline">
              resolves {f.resolve_on_merge.replace("_", " ")} on merge
            </Badge>
          ) : null}
          <span className="text-xs text-muted-foreground">
            linked by {f.linked_by_name}
          </span>
          <span className="ml-auto flex gap-1">
            {f.status === "open" ? (
              <Button
                variant="outline"
                size="xs"
                onClick={() =>
                  merged.mutate({
                    path,
                    body: { fix_id: f.id, resolution: f.resolve_on_merge },
                  })
                }
              >
                Mark merged
              </Button>
            ) : null}
            <Button
              variant="ghost"
              size="icon-xs"
              aria-label="Unlink fix"
              onClick={() => unlink.mutate({ path: { fix_id: f.id } })}
            >
              <Trash2Icon />
            </Button>
          </span>
        </div>
      ))}
      <div className="grid gap-2 sm:grid-cols-[1fr_1fr_auto_auto]">
        <Input
          aria-label="Pull request or commit URL"
          placeholder="https://github.com/org/repo/pull/123"
          value={url}
          onChange={(e) => setUrl(e.target.value)}
        />
        <Input
          aria-label="Title"
          placeholder="Title (optional)"
          value={title}
          onChange={(e) => setTitle(e.target.value)}
        />
        <NativeSelect
          aria-label="On merge"
          value={onMerge}
          onChange={(e) => setOnMerge(e.target.value as typeof onMerge)}
        >
          <NativeSelectOption value="next_release">
            Resolve in next release
          </NativeSelectOption>
          <NativeSelectOption value="now">Resolve now</NativeSelectOption>
          <NativeSelectOption value="none">Do not resolve</NativeSelectOption>
        </NativeSelect>
        <Button
          size="sm"
          disabled={!url || link.isPending}
          onClick={() =>
            link.mutate({
              path,
              body: {
                url,
                title: title || undefined,
                resolve_on_merge: onMerge,
              },
            })
          }
        >
          Link fix
        </Button>
      </div>
    </div>
  )
}

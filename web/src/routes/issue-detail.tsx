import * as React from "react"
import {
  useInfiniteQuery,
  useMutation,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query"
import { Link, useNavigate } from "@tanstack/react-router"
import {
  BotIcon,
  CheckIcon,
  ChevronDownIcon,
  ClipboardCopyIcon,
  EyeIcon,
  EyeOffIcon,
  LinkIcon,
  RotateCcwIcon,
  Trash2Icon,
  UserPlusIcon,
} from "lucide-react"

import type { ActivityEntry, Issue, ResolveBody, SnoozeInBody } from "@/api"
import {
  addCommentMutation,
  assignIssueMutation,
  deleteCommentMutation,
  discardIssueMutation,
  getEventOptions,
  getIssueOptions,
  getLatestEventOptions,
  ignoreIssueMutation,
  listCommentsOptions,
  listIssueActivityInfiniteOptions,
  listIssueEventsInfiniteOptions,
  listIssueFacetsOptions,
  listMembersOptions,
  listWatchersOptions,
  resolveIssueMutation,
  snoozeIssueMutation,
  unassignIssueMutation,
  unresolveIssueMutation,
  unwatchIssueMutation,
  watchIssueMutation,
} from "@/api/@tanstack/react-query.gen"
import { LevelBadge, StatusBadge, timeAgo } from "@/components/app/issue-bits"
import {
  CopyForAgentButton,
  Fixes,
  IssueBanners,
  MuteAlertsButton,
  Notes,
} from "@/routes/issue-extras"
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@/components/ui/alert-dialog"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { Avatar, AvatarFallback } from "@/components/ui/avatar"
import { Badge } from "@/components/ui/badge"
import {
  Breadcrumb,
  BreadcrumbItem,
  BreadcrumbLink,
  BreadcrumbList,
  BreadcrumbPage,
  BreadcrumbSeparator,
} from "@/components/ui/breadcrumb"
import { Button } from "@/components/ui/button"
import { ButtonGroup } from "@/components/ui/button-group"
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card"
import {
  CodeBlock,
  CodeBlockActions,
  CodeBlockContent,
  CodeBlockCopyButton,
  CodeBlockHeader,
  CodeBlockLine,
  CodeBlockTitle,
} from "@/components/ui/code-block"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { Progress } from "@/components/ui/progress"
import { Skeleton } from "@/components/ui/skeleton"
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { Textarea } from "@/components/ui/textarea"
import { toast } from "@/components/ui/toast"
import { initials, useWhoami } from "@/lib/auth"
import {
  eventMessage,
  parseBreadcrumbs,
  parseExceptions,
} from "@/lib/event-payload"

const hours = (h: number) => new Date(Date.now() + h * 3_600_000).toISOString()

export function IssueDetailPage({
  issueId,
  eventId,
}: {
  issueId: string
  eventId?: string
}) {
  const qc = useQueryClient()
  const navigate = useNavigate()
  const me = useWhoami()?.user
  const path = { issue: issueId }
  const [tab, setTab] = React.useState("stack")
  const [discardOpen, setDiscardOpen] = React.useState(false)

  const issueQ = useQuery(getIssueOptions({ path }))
  const issue = issueQ.data
  const latestQ = useQuery({
    ...getLatestEventOptions({ path }),
    enabled: !eventId,
    meta: { silent: true },
  })
  const pickedQ = useQuery({
    ...getEventOptions({ path: { issue: issueId, event_id: eventId ?? "" } }),
    enabled: !!eventId,
  })
  const eventQ = eventId ? pickedQ : latestQ
  const members = useQuery({ ...listMembersOptions(), meta: { silent: true } })
  const watchers = useQuery({
    ...listWatchersOptions({ path }),
    meta: { silent: true },
  })
  const watching = !!me && !!watchers.data?.user_ids?.includes(me.id)
  const memberName = (id?: number) => {
    const u = members.data?.members?.find((m) => m.id === id)
    return u ? u.display_name || u.username : undefined
  }

  const refresh = () => void qc.invalidateQueries()
  const onChange = (what: string) => (r: unknown) => {
    if ((r as { status?: string })?.status === "approval_required") {
      toast.add({
        type: "info",
        title: "Sent for approval",
        description: "A person must approve this change.",
      })
    } else {
      toast.add({ type: "success", title: what })
    }
    refresh()
  }
  const resolve = useMutation({
    ...resolveIssueMutation(),
    onSuccess: onChange("Issue resolved"),
  })
  const unresolve = useMutation({
    ...unresolveIssueMutation(),
    onSuccess: onChange("Issue reopened"),
  })
  const ignore = useMutation({
    ...ignoreIssueMutation(),
    onSuccess: onChange("Issue ignored"),
  })
  const snooze = useMutation({
    ...snoozeIssueMutation(),
    onSuccess: onChange("Issue snoozed"),
  })
  const assign = useMutation({
    ...assignIssueMutation(),
    onSuccess: onChange("Assignee updated"),
  })
  const unassign = useMutation({
    ...unassignIssueMutation(),
    onSuccess: onChange("Assignee removed"),
  })
  const watch = useMutation({
    ...watchIssueMutation(),
    onSuccess: onChange("Watching this issue"),
  })
  const unwatch = useMutation({
    ...unwatchIssueMutation(),
    onSuccess: onChange("Stopped watching"),
  })
  const discard = useMutation({
    ...discardIssueMutation(),
    onSuccess: (r) => {
      onChange("Future events are now discarded")(r)
      setDiscardOpen(false)
    },
  })

  if (issueQ.isPending) {
    return (
      <div className="flex flex-col gap-4">
        <Skeleton className="h-5 w-64" />
        <Skeleton className="h-8 w-2/3" />
        <Skeleton className="h-40 w-full" />
      </div>
    )
  }
  if (!issue) {
    return (
      <Alert variant="destructive">
        <AlertTitle>Issue not found</AlertTitle>
        <AlertDescription>
          It may have been deleted.{" "}
          <Link to="/issues" className="underline">
            Back to issues
          </Link>
        </AlertDescription>
      </Alert>
    )
  }

  const release = eventQ.data?.release ?? issue.first_release
  const doResolve = (b: ResolveBody) => resolve.mutate({ path, body: b })
  const doSnooze = (b: SnoozeInBody) => snooze.mutate({ path, body: b })
  const resolved = issue.status !== "unresolved"
  const assignee = memberName(issue.assignee_user_id)

  return (
    <>
      <Breadcrumb>
        <BreadcrumbList>
          <BreadcrumbItem>
            <BreadcrumbLink render={<Link to="/issues" />}>
              Issues
            </BreadcrumbLink>
          </BreadcrumbItem>
          <BreadcrumbSeparator />
          <BreadcrumbItem>
            <BreadcrumbLink
              render={
                <Link to="/issues" search={{ project: issue.project_slug }} />
              }
            >
              {issue.project_slug}
            </BreadcrumbLink>
          </BreadcrumbItem>
          <BreadcrumbSeparator />
          <BreadcrumbItem>
            <BreadcrumbPage>{issue.short_id}</BreadcrumbPage>
          </BreadcrumbItem>
        </BreadcrumbList>
      </Breadcrumb>

      <div className="flex flex-col gap-3">
        <div className="flex flex-wrap items-center gap-2">
          <LevelBadge level={issue.level} />
          <StatusBadge
            issue={{
              status: issue.status,
              regressed: !!issue.regressed_at && issue.status === "unresolved",
              snoozed: !!issue.snooze,
            }}
          />
          {issue.resolution ? (
            <Badge variant="outline">
              {issue.resolution.replaceAll("_", " ")}
            </Badge>
          ) : null}
          {release ? <Badge variant="outline">{release}</Badge> : null}
          {assignee ? (
            <Badge variant="secondary">assigned to {assignee}</Badge>
          ) : null}
        </div>
        <h1 className="text-xl font-semibold break-words">{issue.title}</h1>
        <p className="text-sm text-muted-foreground">{issue.culprit}</p>

        <div className="flex flex-wrap gap-2">
          {resolved ? (
            <Button
              size="sm"
              disabled={unresolve.isPending}
              onClick={() => unresolve.mutate({ path })}
            >
              <RotateCcwIcon /> Reopen
            </Button>
          ) : (
            <ButtonGroup>
              <Button
                size="sm"
                disabled={resolve.isPending}
                onClick={() => doResolve({ resolution: "now" })}
              >
                <CheckIcon /> Resolve
              </Button>
              <DropdownMenu>
                <DropdownMenuTrigger
                  render={
                    <Button size="icon-sm" aria-label="More resolve options" />
                  }
                >
                  <ChevronDownIcon />
                </DropdownMenuTrigger>
                <DropdownMenuContent align="start">
                  <DropdownMenuItem
                    onClick={() => doResolve({ resolution: "now" })}
                  >
                    Resolve now
                  </DropdownMenuItem>
                  <DropdownMenuItem
                    onClick={() => doResolve({ resolution: "in_next_release" })}
                  >
                    Resolve in the next release
                  </DropdownMenuItem>
                  {release ? (
                    <DropdownMenuItem
                      onClick={() =>
                        doResolve({ resolution: "in_release", release })
                      }
                    >
                      Resolve in {release}
                    </DropdownMenuItem>
                  ) : null}
                </DropdownMenuContent>
              </DropdownMenu>
            </ButtonGroup>
          )}

          {!resolved ? (
            <DropdownMenu>
              <DropdownMenuTrigger
                render={<Button variant="outline" size="sm" />}
              >
                <EyeOffIcon /> Ignore <ChevronDownIcon />
              </DropdownMenuTrigger>
              <DropdownMenuContent align="start">
                <DropdownMenuGroup>
                  <DropdownMenuLabel>Snooze until…</DropdownMenuLabel>
                  <DropdownMenuItem onClick={() => doSnooze({ events: 100 })}>
                    it happens 100 more times
                  </DropdownMenuItem>
                  <DropdownMenuItem onClick={() => doSnooze({ users: 50 })}>
                    it affects 50 more users
                  </DropdownMenuItem>
                  <DropdownMenuItem
                    onClick={() => doSnooze({ until: hours(24) })}
                  >
                    24 hours from now
                  </DropdownMenuItem>
                  <DropdownMenuItem
                    onClick={() => doSnooze({ until: hours(24 * 7) })}
                  >
                    a week from now
                  </DropdownMenuItem>
                </DropdownMenuGroup>
                <DropdownMenuSeparator />
                <DropdownMenuItem onClick={() => ignore.mutate({ path })}>
                  Ignore forever
                </DropdownMenuItem>
              </DropdownMenuContent>
            </DropdownMenu>
          ) : null}

          <DropdownMenu>
            <DropdownMenuTrigger
              render={<Button variant="outline" size="sm" />}
            >
              <UserPlusIcon /> Assign <ChevronDownIcon />
            </DropdownMenuTrigger>
            <DropdownMenuContent align="start">
              {issue.assignee_user_id ? (
                <>
                  <DropdownMenuItem onClick={() => unassign.mutate({ path })}>
                    Unassign
                  </DropdownMenuItem>
                  <DropdownMenuSeparator />
                </>
              ) : null}
              {members.data?.members
                ?.filter((u) => u.active)
                .map((u) => (
                  <DropdownMenuItem
                    key={u.id}
                    onClick={() =>
                      assign.mutate({ path, body: { user_id: u.id } })
                    }
                  >
                    {u.display_name || u.username}
                  </DropdownMenuItem>
                ))}
            </DropdownMenuContent>
          </DropdownMenu>

          <Button
            variant="outline"
            size="sm"
            onClick={() =>
              watching ? unwatch.mutate({ path }) : watch.mutate({ path })
            }
          >
            {watching ? <EyeOffIcon /> : <EyeIcon />}{" "}
            {watching ? "Unwatch" : "Watch"}
          </Button>
          <Button
            variant="outline"
            size="sm"
            onClick={() => {
              void navigator.clipboard?.writeText(window.location.href)
              toast.add({ type: "success", title: "Link copied" })
            }}
          >
            <LinkIcon /> Copy link
          </Button>
          <CopyForAgentButton
            issueId={issueId}
            fallback={agentMarkdown(issue, eventQ.data?.payload)}
          />
          <MuteAlertsButton issueId={issueId} />
          <Button
            variant="outline"
            size="sm"
            onClick={() => {
              void navigator.clipboard?.writeText(
                agentMarkdown(issue, eventQ.data?.payload)
              )
              toast.add({ type: "success", title: "Markdown copied" })
            }}
          >
            <ClipboardCopyIcon /> Copy as Markdown
          </Button>
          <Button
            variant="destructive"
            size="sm"
            onClick={() => setDiscardOpen(true)}
          >
            <Trash2Icon /> Discard future events
          </Button>
        </div>
      </div>

      <IssueBanners issueId={issueId} meId={me?.id} />

      <div className="grid gap-4 md:grid-cols-4">
        {[
          ["Events", issue.times_seen.toLocaleString()],
          ["Users affected", issue.user_count.toLocaleString()],
          ["First seen", timeAgo(issue.first_seen)],
          ["Last seen", timeAgo(issue.last_seen)],
        ].map(([label, value]) => (
          <Card key={label} size="sm">
            <CardHeader>
              <CardTitle className="text-xs font-normal text-muted-foreground">
                {label}
              </CardTitle>
            </CardHeader>
            <CardContent className="text-xl font-semibold">{value}</CardContent>
          </Card>
        ))}
      </div>

      {eventId ? (
        <Alert>
          <AlertTitle>Showing event {eventId.slice(0, 8)}…</AlertTitle>
          <AlertDescription>
            <Link
              to="/issues/$issueId"
              params={{ issueId }}
              className="underline"
            >
              Show the latest event
            </Link>
          </AlertDescription>
        </Alert>
      ) : null}

      <Tabs value={tab} onValueChange={(v) => setTab(String(v))}>
        <TabsList>
          <TabsTrigger value="stack">Stack trace</TabsTrigger>
          <TabsTrigger value="breadcrumbs">Breadcrumbs</TabsTrigger>
          <TabsTrigger value="tags">Tags</TabsTrigger>
          <TabsTrigger value="events">Events</TabsTrigger>
          <TabsTrigger value="comments">Comments</TabsTrigger>
          <TabsTrigger value="notes">Notes</TabsTrigger>
          <TabsTrigger value="fixes">Fixes</TabsTrigger>
          <TabsTrigger value="activity">Activity</TabsTrigger>
          <TabsTrigger value="json">Raw JSON</TabsTrigger>
        </TabsList>

        <TabsContent value="stack" className="flex flex-col gap-3 pt-3">
          <StackTrace
            loading={eventQ.isPending}
            payload={eventQ.data?.payload}
          />
        </TabsContent>
        <TabsContent value="breadcrumbs" className="pt-3">
          <Breadcrumbs payload={eventQ.data?.payload} />
        </TabsContent>
        <TabsContent value="tags" className="pt-3">
          <Tags issueId={issueId} />
        </TabsContent>
        <TabsContent value="events" className="pt-3">
          <Events
            issueId={issueId}
            current={eventQ.data?.event_id}
            onOpen={(id) => {
              setTab("stack")
              void navigate({
                to: "/issues/$issueId",
                params: { issueId },
                search: { event: id },
              })
            }}
          />
        </TabsContent>
        <TabsContent value="comments" className="pt-3">
          <Comments issueId={issueId} meId={me?.id} />
        </TabsContent>
        <TabsContent value="notes" className="pt-3">
          <Notes issueId={issueId} />
        </TabsContent>
        <TabsContent value="fixes" className="pt-3">
          <Fixes issueId={issueId} />
        </TabsContent>
        <TabsContent value="activity" className="pt-3">
          <Activity issueId={issueId} />
        </TabsContent>
        <TabsContent value="json" className="pt-3">
          {eventQ.data ? (
            <CodeBlock size="sm">
              <CodeBlockHeader>
                <CodeBlockTitle>event {eventQ.data.event_id}</CodeBlockTitle>
                <CodeBlockActions>
                  <CodeBlockCopyButton
                    value={JSON.stringify(eventQ.data.payload, null, 2)}
                  />
                </CodeBlockActions>
              </CodeBlockHeader>
              <CodeBlockContent lineNumbers>
                {JSON.stringify(eventQ.data.payload, null, 2)}
              </CodeBlockContent>
            </CodeBlock>
          ) : (
            <Empty>
              {eventQ.isPending
                ? "Loading…"
                : "No event stored for this issue."}
            </Empty>
          )}
        </TabsContent>
      </Tabs>

      <AlertDialog open={discardOpen} onOpenChange={setDiscardOpen}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>Discard future events?</AlertDialogTitle>
            <AlertDialogDescription>
              New events matching {issue.short_id} are dropped on arrival and no
              longer counted. Existing events stay. You can turn this off again.
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>Cancel</AlertDialogCancel>
            <AlertDialogAction onClick={() => discard.mutate({ path })}>
              Discard
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </>
  )
}

function Empty({ children }: { children: React.ReactNode }) {
  return (
    <p className="border p-6 text-center text-sm text-muted-foreground">
      {children}
    </p>
  )
}

function StackTrace({
  loading,
  payload,
}: {
  loading: boolean
  payload: unknown
}) {
  if (loading) return <Skeleton className="h-40 w-full" />
  const exceptions = parseExceptions(payload)
  if (exceptions.length === 0) {
    const msg = eventMessage(payload)
    return (
      <Empty>
        {msg ? `Message event: ${msg}` : "This event has no stack trace."}
      </Empty>
    )
  }
  return (
    <>
      {exceptions.map((ex, n) => (
        <div key={n} className="flex flex-col gap-3">
          <div>
            <div className="font-medium">
              {ex.type}
              {ex.handled === false ? (
                <Badge variant="destructive" className="ml-2">
                  unhandled
                </Badge>
              ) : null}
            </div>
            <div className="text-sm text-muted-foreground">{ex.value}</div>
          </div>
          {ex.frames.map((f, i) => (
            <CodeBlock
              key={i}
              size="sm"
              className={f.inApp ? "" : "opacity-60"}
            >
              <CodeBlockHeader>
                <CodeBlockTitle>
                  {f.file} in <b>{f.fn}</b>
                  {f.line !== undefined
                    ? ` at line ${f.line}${f.col !== undefined ? `:${f.col}` : ""}`
                    : ""}
                </CodeBlockTitle>
                <CodeBlockActions>
                  <Badge variant={f.inApp ? "secondary" : "outline"}>
                    {f.inApp ? "in app" : "library"}
                  </Badge>
                  {f.context.length ? (
                    <CodeBlockCopyButton
                      value={f.context.map(([, c]) => c).join("\n")}
                    />
                  ) : null}
                </CodeBlockActions>
              </CodeBlockHeader>
              {f.context.length ? (
                <CodeBlockContent lineNumbers startLine={f.context[0][0]}>
                  {f.context.map(([ln, code]) => (
                    <CodeBlockLine
                      key={ln}
                      variant={ln === f.line ? "highlighted" : "default"}
                    >
                      {code}
                    </CodeBlockLine>
                  ))}
                </CodeBlockContent>
              ) : null}
            </CodeBlock>
          ))}
        </div>
      ))}
    </>
  )
}

function Breadcrumbs({ payload }: { payload: unknown }) {
  const crumbs = parseBreadcrumbs(payload)
  if (crumbs.length === 0) return <Empty>No breadcrumbs on this event.</Empty>
  return (
    <div className="border">
      <Table>
        <TableHeader>
          <TableRow>
            <TableHead>Time</TableHead>
            <TableHead>Category</TableHead>
            <TableHead>Message</TableHead>
            <TableHead>Level</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {crumbs.map((b, i) => (
            <TableRow key={i}>
              <TableCell className="font-mono text-xs">{b.time}</TableCell>
              <TableCell>
                <Badge variant="outline">{b.category}</Badge>
              </TableCell>
              <TableCell className="font-mono text-xs break-all whitespace-normal">
                {b.message}
              </TableCell>
              <TableCell>
                <Badge
                  variant={
                    b.level === "error"
                      ? "destructive"
                      : b.level === "warning"
                        ? "outline"
                        : "secondary"
                  }
                >
                  {b.level}
                </Badge>
              </TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
    </div>
  )
}

function Tags({ issueId }: { issueId: string }) {
  const q = useQuery(
    listIssueFacetsOptions({ path: { issue: issueId }, query: { top: 5 } })
  )
  if (q.isPending) return <Skeleton className="h-32 w-full" />
  const facets = q.data?.facets ?? []
  if (facets.length === 0) return <Empty>No tags yet.</Empty>
  return (
    <div className="grid gap-4 md:grid-cols-2">
      {facets.map((t) => (
        <Card key={t.key} size="sm">
          <CardHeader>
            <CardTitle>{t.key}</CardTitle>
          </CardHeader>
          <CardContent className="flex flex-col gap-2">
            {t.values?.map((v) => (
              <div key={v.value} className="flex flex-col gap-1">
                <div className="flex justify-between gap-2 text-xs">
                  <Link
                    to="/issues"
                    search={{
                      q: `${t.key}:${/\s/.test(v.value) ? `"${v.value}"` : v.value}`,
                    }}
                    className="truncate hover:underline"
                  >
                    {v.value}
                  </Link>
                  <span className="shrink-0 text-muted-foreground">
                    {v.count.toLocaleString()} · {Math.round(v.percent)}%
                  </span>
                </div>
                <Progress value={v.percent} />
              </div>
            ))}
          </CardContent>
        </Card>
      ))}
    </div>
  )
}

function Events({
  issueId,
  current,
  onOpen,
}: {
  issueId: string
  current?: string
  onOpen: (id: string) => void
}) {
  const q = useInfiniteQuery({
    ...listIssueEventsInfiniteOptions({
      path: { issue: issueId },
      query: { limit: 25 },
    }),
    initialPageParam: "",
    getNextPageParam: (last) => last.next_cursor || undefined,
  })
  const events = q.data?.pages.flatMap((p) => p.events ?? []) ?? []
  if (q.isPending) return <Skeleton className="h-32 w-full" />
  if (events.length === 0) return <Empty>No events.</Empty>
  return (
    <div className="flex flex-col gap-3">
      <div className="border">
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>Event</TableHead>
              <TableHead>When</TableHead>
              <TableHead>Release</TableHead>
              <TableHead>Environment</TableHead>
              <TableHead />
            </TableRow>
          </TableHeader>
          <TableBody>
            {events.map((e) => (
              <TableRow
                key={e.event_id}
                data-state={e.event_id === current ? "selected" : undefined}
              >
                <TableCell className="font-mono text-xs">
                  {e.event_id.slice(0, 12)}…
                </TableCell>
                <TableCell>{timeAgo(e.occurred_at)}</TableCell>
                <TableCell>{e.release ?? "—"}</TableCell>
                <TableCell>{e.environment ?? "—"}</TableCell>
                <TableCell className="text-right">
                  <Button
                    variant="outline"
                    size="xs"
                    onClick={() => onOpen(e.event_id)}
                  >
                    View
                  </Button>
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      </div>
      {q.hasNextPage ? (
        <div>
          <Button
            variant="outline"
            size="sm"
            disabled={q.isFetchingNextPage}
            onClick={() => void q.fetchNextPage()}
          >
            Load more
          </Button>
        </div>
      ) : null}
    </div>
  )
}

function Comments({ issueId, meId }: { issueId: string; meId?: number }) {
  const qc = useQueryClient()
  const path = { issue: issueId }
  const q = useQuery(listCommentsOptions({ path }))
  const [body, setBody] = React.useState("")
  const add = useMutation({
    ...addCommentMutation(),
    onSuccess: () => {
      setBody("")
      void qc.invalidateQueries()
    },
  })
  const del = useMutation({
    ...deleteCommentMutation(),
    onSuccess: () => void qc.invalidateQueries(),
  })
  const comments = q.data?.comments ?? []
  return (
    <div className="flex flex-col gap-4">
      {q.isPending ? <Skeleton className="h-20 w-full" /> : null}
      {!q.isPending && comments.length === 0 ? (
        <Empty>No comments yet.</Empty>
      ) : null}
      {comments.map((c) => (
        <div key={c.id} className="flex items-start gap-3">
          {c.author_type === "agent" ? (
            <div className="flex size-7 shrink-0 items-center justify-center bg-secondary">
              <BotIcon className="size-4" />
            </div>
          ) : (
            <Avatar className="size-7">
              <AvatarFallback className="text-[10px]">
                {initials(c.author_name)}
              </AvatarFallback>
            </Avatar>
          )}
          <div className="min-w-0 flex-1 text-sm">
            <div className="flex flex-wrap items-center gap-2">
              <span className="font-medium">{c.author_name}</span>
              {c.author_type === "agent" ? (
                <Badge variant="secondary">agent</Badge>
              ) : null}
              <span className="text-xs text-muted-foreground">
                {timeAgo(c.created_at)}
                {c.edited_at ? " · edited" : ""}
              </span>
              {c.author_type === "user" && c.author_id === meId ? (
                <Button
                  variant="ghost"
                  size="icon-xs"
                  aria-label="Delete comment"
                  onClick={() => del.mutate({ path: { comment_id: c.id } })}
                >
                  <Trash2Icon />
                </Button>
              ) : null}
            </div>
            <p className="break-words whitespace-pre-wrap">{c.body}</p>
          </div>
        </div>
      ))}
      <form
        className="flex flex-col gap-2"
        onSubmit={(e) => {
          e.preventDefault()
          if (body.trim()) add.mutate({ path, body: { body } })
        }}
      >
        <Textarea
          value={body}
          onChange={(e) => setBody(e.target.value)}
          placeholder="Add a comment…"
          aria-label="Comment"
        />
        <div>
          <Button
            type="submit"
            size="sm"
            disabled={!body.trim() || add.isPending}
          >
            Comment
          </Button>
        </div>
      </form>
    </div>
  )
}

function actionText(a: ActivityEntry) {
  return a.action.replaceAll(/[._]/g, " ")
}

function Activity({ issueId }: { issueId: string }) {
  const q = useInfiniteQuery({
    ...listIssueActivityInfiniteOptions({
      path: { issue: issueId },
      query: { limit: 25 },
    }),
    initialPageParam: "",
    getNextPageParam: (last) => last.next_cursor || undefined,
  })
  const entries = q.data?.pages.flatMap((p) => p.entries ?? []) ?? []
  if (q.isPending) return <Skeleton className="h-32 w-full" />
  if (entries.length === 0) return <Empty>No activity yet.</Empty>
  return (
    <div className="flex flex-col gap-4">
      {entries.map((a) => (
        <div key={a.id} className="flex items-start gap-3">
          {a.actor_type === "agent" ? (
            <div className="flex size-7 shrink-0 items-center justify-center bg-secondary">
              <BotIcon className="size-4" />
            </div>
          ) : (
            <Avatar className="size-7">
              <AvatarFallback className="text-[10px]">
                {a.actor_type === "system" ? "TT" : initials(a.actor_name)}
              </AvatarFallback>
            </Avatar>
          )}
          <div className="text-sm">
            <span className="flex flex-wrap items-center gap-2">
              <span className="font-medium">{a.actor_name}</span>
              {a.actor_type === "agent" ? (
                <Badge variant="secondary">agent</Badge>
              ) : null}
              {a.via ? <Badge variant="outline">via {a.via}</Badge> : null}
            </span>
            {actionText(a)}
            <div className="text-xs text-muted-foreground">
              {timeAgo(a.created_at)}
            </div>
          </div>
        </div>
      ))}
      {q.hasNextPage ? (
        <div>
          <Button
            variant="outline"
            size="sm"
            disabled={q.isFetchingNextPage}
            onClick={() => void q.fetchNextPage()}
          >
            Load more
          </Button>
        </div>
      ) : null}
    </div>
  )
}

function agentMarkdown(i: Issue, payload: unknown) {
  const frames = parseExceptions(payload)
    .flatMap((e) => e.frames)
    .filter((f) => f.inApp)
  return `# ${i.short_id}: ${i.title}

- Project: ${i.project_slug}
- Status: ${i.status} · Level: ${i.level}
- Events: ${i.times_seen} · Users: ${i.user_count}
- Culprit: ${i.culprit}
${i.first_release ? `- First release: ${i.first_release}\n` : ""}
## Stack (in app)
${frames.map((f) => `- ${f.file}:${f.line ?? "?"} in ${f.fn}`).join("\n") || "(none)"}
`
}

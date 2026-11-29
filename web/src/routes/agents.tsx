import * as React from "react"
import { useInfiniteQuery, useMutation, useQuery } from "@tanstack/react-query"
import {
  BotIcon,
  CheckIcon,
  ExternalLinkIcon,
  FileTextIcon,
  PlusIcon,
  SendIcon,
  Trash2Icon,
  XIcon,
} from "lucide-react"
import { Bar, BarChart, CartesianGrid, XAxis, YAxis } from "recharts"

import type { AgentBudgetRow, AgentTrigger, ProposalView } from "@/api"
import {
  approveProposalMutation,
  createAgentTriggerMutation,
  deleteAgentTriggerMutation,
  getAgentActivitySummaryOptions,
  getAgentContextOptions,
  listAgentBudgetsOptions,
  listAgentTriggerDeliveriesOptions,
  listAgentTriggersOptions,
  listProposalsInfiniteOptions,
  rejectProposalMutation,
  testAgentTriggerMutation,
  updateAgentTriggerMutation,
} from "@/api/@tanstack/react-query.gen"
import {
  ago,
  Confirm,
  CopyField,
  EmptyNote,
  ListSkeleton,
  ok,
  ProjectSelect,
  Snippet,
  useProjectChoice,
  useRefresh,
  when,
} from "@/components/app/bits"
import { PageHeader } from "@/components/app/page-header"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/components/ui/card"
import {
  ChartContainer,
  ChartTooltip,
  ChartTooltipContent,
  type ChartConfig,
} from "@/components/ui/chart"
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"
import {
  Field,
  FieldContent,
  FieldDescription,
  FieldGroup,
  FieldLabel,
} from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import {
  Item,
  ItemActions,
  ItemContent,
  ItemDescription,
  ItemGroup,
  ItemTitle,
} from "@/components/ui/item"
import { NativeSelect, NativeSelectOption } from "@/components/ui/native-select"
import { Progress } from "@/components/ui/progress"
import { Switch } from "@/components/ui/switch"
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
import { useIsAdmin } from "@/lib/auth"
import { TrustBadge } from "@/routes/tokens"
import { DeliveryStatus } from "@/routes/alerts"

type Status = "pending" | "approved" | "rejected" | "expired" | "failed"

function payloadText(p: unknown) {
  if (p === undefined || p === null) return ""
  try {
    return JSON.stringify(p, null, 2)
  } catch {
    return ""
  }
}

function ProposalDialog({
  proposal,
  mode,
  onClose,
}: {
  proposal: ProposalView
  mode: "approve" | "reject"
  onClose: () => void
}) {
  const refresh = useRefresh()
  const [note, setNote] = React.useState("")
  const done = () => {
    ok(mode === "approve" ? "Approved and applied" : "Rejected")
    refresh()
    onClose()
  }
  const approve = useMutation({ ...approveProposalMutation(), onSuccess: done })
  const reject = useMutation({ ...rejectProposalMutation(), onSuccess: done })
  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>
            {mode === "approve" ? "Approve" : "Reject"} {proposal.action}
          </DialogTitle>
          <DialogDescription>
            {proposal.agent.name} asked to change {proposal.target_type}
            {proposal.target_id ? ` #${proposal.target_id}` : ""}.
            {mode === "approve"
              ? " The change is applied now and logged with your name as the approver."
              : ""}
          </DialogDescription>
        </DialogHeader>
        <Field>
          <FieldLabel htmlFor="pr-note">
            Note to the agent (optional)
          </FieldLabel>
          <Textarea
            id="pr-note"
            rows={3}
            value={note}
            onChange={(e) => setNote(e.target.value)}
          />
        </Field>
        <DialogFooter>
          <Button variant="outline" onClick={onClose}>
            Cancel
          </Button>
          <Button
            variant={mode === "reject" ? "destructive" : "default"}
            disabled={approve.isPending || reject.isPending}
            onClick={() =>
              (mode === "approve" ? approve : reject).mutate({
                path: { proposal_id: proposal.id },
                body: { note: note || undefined },
              })
            }
          >
            {mode === "approve" ? "Approve" : "Reject"}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

function Proposals() {
  const [status, setStatus] = React.useState<Status | "">("pending")
  const [act, setAct] = React.useState<{
    p: ProposalView
    mode: "approve" | "reject"
  } | null>(null)
  const q = useInfiniteQuery({
    ...listProposalsInfiniteOptions({
      query: { status: status || undefined, limit: 20 },
    }),
    initialPageParam: "",
    getNextPageParam: (last) => last.next_cursor || undefined,
  })
  const rows = q.data?.pages.flatMap((p) => p.proposals ?? []) ?? []
  return (
    <div className="grid gap-3">
      <div className="w-48">
        <NativeSelect
          value={status}
          onChange={(e) => setStatus(e.target.value as Status | "")}
        >
          <NativeSelectOption value="pending">Pending</NativeSelectOption>
          <NativeSelectOption value="">All</NativeSelectOption>
          {["approved", "rejected", "expired", "failed"].map((s) => (
            <NativeSelectOption key={s} value={s} className="capitalize">
              {s}
            </NativeSelectOption>
          ))}
        </NativeSelect>
      </div>
      {q.isPending ? (
        <ListSkeleton rows={2} />
      ) : rows.length === 0 ? (
        <EmptyNote
          title={
            status === "pending"
              ? "Nothing waiting for approval"
              : "No proposals"
          }
          description="When an agent with approval trust wants to change something, it appears here."
        />
      ) : (
        <ItemGroup className="gap-3">
          {rows.map((p) => {
            const body = payloadText(p.payload)
            return (
              <Item key={p.id} variant="outline" className="items-start">
                <ItemContent>
                  <ItemTitle>
                    <BotIcon className="size-4" /> {p.agent.name}
                    <Badge variant="secondary">via {p.agent.via}</Badge>
                    <Badge
                      variant={
                        p.status === "pending"
                          ? "outline"
                          : p.status === "approved"
                            ? "secondary"
                            : "destructive"
                      }
                    >
                      {p.status}
                    </Badge>
                  </ItemTitle>
                  <ItemDescription className="line-clamp-none">
                    Wants to{" "}
                    <span className="font-mono text-xs">{p.action}</span> on{" "}
                    {p.target_type}
                    {p.target_id ? ` #${p.target_id}` : ""} ·{" "}
                    {when(p.created_at)}
                    {p.status === "pending"
                      ? ` · expires ${ago(p.expires_at)}`
                      : ""}
                    {p.decided_by
                      ? ` · ${p.status} by ${p.decided_by.name}`
                      : ""}
                  </ItemDescription>
                  {body ? (
                    <pre className="mt-2 max-h-40 overflow-auto border bg-muted/40 p-2 text-xs">
                      {body}
                    </pre>
                  ) : null}
                  {p.note ? (
                    <p className="mt-1 text-xs text-muted-foreground">
                      Note: {p.note}
                    </p>
                  ) : null}
                </ItemContent>
                {p.status === "pending" ? (
                  <ItemActions>
                    <Button
                      size="sm"
                      onClick={() => setAct({ p, mode: "approve" })}
                    >
                      <CheckIcon /> Approve
                    </Button>
                    <Button
                      size="sm"
                      variant="outline"
                      onClick={() => setAct({ p, mode: "reject" })}
                    >
                      <XIcon /> Reject
                    </Button>
                  </ItemActions>
                ) : null}
              </Item>
            )
          })}
        </ItemGroup>
      )}
      {q.hasNextPage ? (
        <Button
          variant="outline"
          size="sm"
          className="w-fit"
          onClick={() => void q.fetchNextPage()}
        >
          Load more
        </Button>
      ) : null}
      {act ? (
        <ProposalDialog
          proposal={act.p}
          mode={act.mode}
          onClose={() => setAct(null)}
        />
      ) : null}
    </div>
  )
}

const actConfig = {
  count: { label: "Actions", color: "var(--chart-3)" },
} satisfies ChartConfig

function AgentActivity({
  agent,
  onClose,
}: {
  agent: AgentBudgetRow
  onClose: () => void
}) {
  const q = useQuery(
    getAgentActivitySummaryOptions({ path: { token_id: agent.token_id } })
  )
  const days = (q.data?.by_day ?? []).map((d) => ({
    day: d.day.slice(5),
    count: d.count,
  }))
  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="sm:max-w-xl">
        <DialogHeader>
          <DialogTitle>{agent.name} · activity</DialogTitle>
          <DialogDescription>
            {q.data
              ? `${q.data.total} actions between ${when(q.data.from)} and ${when(q.data.to)}`
              : "Loading…"}
          </DialogDescription>
        </DialogHeader>
        {q.isLoading ? <ListSkeleton rows={2} /> : null}
        {days.length ? (
          <ChartContainer config={actConfig} className="h-36 w-full">
            <BarChart data={days}>
              <CartesianGrid vertical={false} />
              <XAxis
                dataKey="day"
                tickLine={false}
                axisLine={false}
                fontSize={10}
              />
              <YAxis
                tickLine={false}
                axisLine={false}
                fontSize={10}
                width={28}
              />
              <ChartTooltip content={<ChartTooltipContent />} />
              <Bar
                dataKey="count"
                fill="var(--color-count)"
                isAnimationActive={false}
              />
            </BarChart>
          </ChartContainer>
        ) : null}
        <Table>
          <TableBody>
            {(q.data?.by_action ?? []).map((a) => (
              <TableRow key={a.action}>
                <TableCell className="font-mono text-xs">{a.action}</TableCell>
                <TableCell className="text-right tabular-nums">
                  {a.count}
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
        <DialogFooter>
          <Button onClick={onClose}>Close</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

function AgentList() {
  const q = useQuery(listAgentBudgetsOptions())
  const [open, setOpen] = React.useState<AgentBudgetRow | null>(null)
  const rows = q.data?.agents ?? []
  if (q.isLoading) return <ListSkeleton />
  if (rows.length === 0)
    return (
      <EmptyNote
        title="No agents yet"
        description="Create an agent token under Tokens."
      />
    )
  return (
    <div className="border">
      <Table>
        <TableHeader>
          <TableRow>
            <TableHead>Agent</TableHead>
            <TableHead>Trust</TableHead>
            <TableHead>Today&apos;s budget</TableHead>
            <TableHead>Pending</TableHead>
            <TableHead>Last action</TableHead>
            <TableHead />
          </TableRow>
        </TableHeader>
        <TableBody>
          {rows.map((a) => (
            <TableRow key={a.token_id}>
              <TableCell>
                <div className="font-medium">{a.name}</div>
                <div className="font-mono text-xs text-muted-foreground">
                  {a.prefix}…
                </div>
              </TableCell>
              <TableCell>
                <TrustBadge trust={a.trust_level} />
              </TableCell>
              <TableCell className="min-w-40">
                <div className="mb-1 text-xs tabular-nums">
                  {a.used_today}/{a.daily_budget} · {a.left_today} left
                </div>
                <Progress
                  value={
                    a.daily_budget ? (a.used_today / a.daily_budget) * 100 : 0
                  }
                />
              </TableCell>
              <TableCell className="tabular-nums">
                {a.pending_proposals ?? 0}
              </TableCell>
              <TableCell className="text-xs text-muted-foreground">
                {ago(a.last_action_at)}
              </TableCell>
              <TableCell className="text-right">
                <Button variant="ghost" size="xs" onClick={() => setOpen(a)}>
                  Activity
                </Button>
              </TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
      {open ? (
        <AgentActivity agent={open} onClose={() => setOpen(null)} />
      ) : null}
    </div>
  )
}

function TriggerDialog({
  project,
  onClose,
}: {
  project: string
  onClose: () => void
}) {
  const refresh = useRefresh()
  const { projects } = useProjectChoice(project)
  const [proj, setProj] = React.useState(project)
  const [name, setName] = React.useState("")
  const [url, setUrl] = React.useState("")
  const [secret, setSecret] = React.useState("")
  const [query, setQuery] = React.useState("")
  const [created, setCreated] = React.useState(true)
  const [regressed, setRegressed] = React.useState(true)
  const [max, setMax] = React.useState("30")
  const m = useMutation({
    ...createAgentTriggerMutation(),
    onSuccess: () => {
      ok("Trigger created")
      refresh()
      onClose()
    },
  })
  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>New agent trigger</DialogTitle>
          <DialogDescription>
            Telltale calls this webhook (signed with the secret) when a matching
            issue appears, so an agent can pick it up.
          </DialogDescription>
        </DialogHeader>
        <FieldGroup>
          <Field>
            <FieldLabel htmlFor="tg-proj">Project</FieldLabel>
            <NativeSelect
              id="tg-proj"
              value={proj}
              onChange={(e) => setProj(e.target.value)}
            >
              {projects.map((p) => (
                <NativeSelectOption key={p.id} value={p.slug}>
                  {p.slug}
                </NativeSelectOption>
              ))}
            </NativeSelect>
          </Field>
          <Field>
            <FieldLabel htmlFor="tg-name">Name</FieldLabel>
            <Input
              id="tg-name"
              value={name}
              onChange={(e) => setName(e.target.value)}
              placeholder="triage-agent"
            />
          </Field>
          <Field>
            <FieldLabel htmlFor="tg-url">Webhook URL</FieldLabel>
            <Input
              id="tg-url"
              type="url"
              value={url}
              onChange={(e) => setUrl(e.target.value)}
              placeholder="https://agents.example.com/hook"
            />
          </Field>
          <Field>
            <FieldLabel htmlFor="tg-secret">Signing secret</FieldLabel>
            <Input
              id="tg-secret"
              type="password"
              autoComplete="off"
              value={secret}
              onChange={(e) => setSecret(e.target.value)}
            />
            <FieldDescription>
              Used for the HMAC signature header. Stored encrypted, never shown
              again.
            </FieldDescription>
          </Field>
          <Field>
            <FieldLabel htmlFor="tg-q">
              Only issues matching (optional)
            </FieldLabel>
            <Input
              id="tg-q"
              value={query}
              onChange={(e) => setQuery(e.target.value)}
              placeholder="level:error environment:production"
            />
          </Field>
          <Field orientation="horizontal">
            <FieldContent>
              <FieldLabel>New issues</FieldLabel>
            </FieldContent>
            <Switch
              checked={created}
              onCheckedChange={setCreated}
              aria-label="On new issues"
            />
          </Field>
          <Field orientation="horizontal">
            <FieldContent>
              <FieldLabel>Regressions</FieldLabel>
            </FieldContent>
            <Switch
              checked={regressed}
              onCheckedChange={setRegressed}
              aria-label="On regressions"
            />
          </Field>
          <Field>
            <FieldLabel htmlFor="tg-max">Max calls per hour</FieldLabel>
            <Input
              id="tg-max"
              value={max}
              onChange={(e) => setMax(e.target.value)}
            />
          </Field>
        </FieldGroup>
        <DialogFooter>
          <Button variant="outline" onClick={onClose}>
            Cancel
          </Button>
          <Button
            disabled={!name || !url || !secret || !proj || m.isPending}
            onClick={() =>
              m.mutate({
                body: {
                  project: proj,
                  name,
                  url,
                  secret,
                  query: query || undefined,
                  on_created: created,
                  on_regressed: regressed,
                  max_per_hour: Number(max) || undefined,
                },
              })
            }
          >
            Create trigger
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

function TriggerLog({
  trigger,
  onClose,
}: {
  trigger: AgentTrigger
  onClose: () => void
}) {
  const q = useQuery(
    listAgentTriggerDeliveriesOptions({
      path: { trigger_id: trigger.id },
      query: { limit: 30 },
    })
  )
  const rows = q.data?.deliveries ?? []
  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="sm:max-w-2xl">
        <DialogHeader>
          <DialogTitle>Deliveries · {trigger.name}</DialogTitle>
        </DialogHeader>
        {q.isLoading ? (
          <ListSkeleton rows={2} />
        ) : rows.length === 0 ? (
          <p className="text-sm text-muted-foreground">Nothing sent yet.</p>
        ) : (
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>When</TableHead>
                <TableHead>Event</TableHead>
                <TableHead>Attempts</TableHead>
                <TableHead>Status</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {rows.map((d) => (
                <TableRow key={d.id}>
                  <TableCell className="text-xs">
                    {when(d.created_at)}
                  </TableCell>
                  <TableCell>{d.event}</TableCell>
                  <TableCell className="tabular-nums">
                    {d.attempts}
                    {d.response_code ? ` · ${d.response_code}` : ""}
                  </TableCell>
                  <TableCell>
                    <DeliveryStatus d={d} />
                    {d.last_error ? (
                      <div className="text-xs text-destructive">
                        {d.last_error}
                      </div>
                    ) : null}
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        )}
        <DialogFooter>
          <Button onClick={onClose}>Close</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

function Triggers() {
  const refresh = useRefresh()
  const { slug, setSlug } = useProjectChoice()
  const q = useQuery({
    ...listAgentTriggersOptions({ query: { project: slug || undefined } }),
    enabled: slug !== "",
  })
  const [creating, setCreating] = React.useState(false)
  const [del, setDel] = React.useState<AgentTrigger | null>(null)
  const [log, setLog] = React.useState<AgentTrigger | null>(null)
  const toggle = useMutation({
    ...updateAgentTriggerMutation(),
    onSuccess: refresh,
  })
  const remove = useMutation({
    ...deleteAgentTriggerMutation(),
    onSuccess: () => {
      ok("Trigger deleted")
      refresh()
    },
  })
  const test = useMutation({
    ...testAgentTriggerMutation(),
    onSuccess: () => {
      ok("Test queued", "See Deliveries for the result.")
      refresh()
    },
  })
  const rows = q.data?.triggers ?? []
  return (
    <div className="grid gap-3">
      <div className="flex items-center gap-2">
        <div className="w-48">
          <ProjectSelect value={slug} onChange={setSlug} />
        </div>
        <Button size="sm" disabled={!slug} onClick={() => setCreating(true)}>
          <PlusIcon /> New trigger
        </Button>
      </div>
      {q.isLoading ? (
        <ListSkeleton rows={2} />
      ) : rows.length === 0 ? (
        <EmptyNote
          title="No triggers"
          description="A trigger calls your agent runner when a matching issue is created or regresses."
        />
      ) : (
        <ItemGroup className="gap-3">
          {rows.map((t) => (
            <Item key={t.id} variant="outline">
              <ItemContent>
                <ItemTitle>{t.name}</ItemTitle>
                <ItemDescription>
                  {t.url} ·{" "}
                  {[
                    t.on_created ? "new issues" : "",
                    t.on_regressed ? "regressions" : "",
                  ]
                    .filter(Boolean)
                    .join(" + ") || "no events"}
                  {t.query ? ` · ${t.query}` : ""} · max {t.max_per_hour}/h
                </ItemDescription>
              </ItemContent>
              <ItemActions>
                <Button variant="ghost" size="sm" onClick={() => setLog(t)}>
                  Deliveries
                </Button>
                <Button
                  variant="ghost"
                  size="sm"
                  disabled={test.isPending}
                  onClick={() => test.mutate({ path: { trigger_id: t.id } })}
                >
                  <SendIcon /> Test
                </Button>
                <Button
                  variant="ghost"
                  size="icon-sm"
                  aria-label={`Delete ${t.name}`}
                  onClick={() => setDel(t)}
                >
                  <Trash2Icon />
                </Button>
                <Switch
                  checked={t.enabled}
                  aria-label={`Enable ${t.name}`}
                  onCheckedChange={(v) =>
                    toggle.mutate({
                      path: { trigger_id: t.id },
                      body: { enabled: v },
                    })
                  }
                />
              </ItemActions>
            </Item>
          ))}
        </ItemGroup>
      )}
      {creating ? (
        <TriggerDialog project={slug} onClose={() => setCreating(false)} />
      ) : null}
      {log ? <TriggerLog trigger={log} onClose={() => setLog(null)} /> : null}
      <Confirm
        open={del !== null}
        onOpenChange={(o) => !o && setDel(null)}
        title={`Delete "${del?.name}"?`}
        destructive
        confirmLabel="Delete"
        onConfirm={() => del && remove.mutate({ path: { trigger_id: del.id } })}
      />
    </div>
  )
}

function Connect() {
  const q = useQuery({ ...getAgentContextOptions(), meta: { silent: true } })
  const links = q.data?.links
  const mcp = links?.mcp ?? `${window.location.origin}/mcp`
  const llms = links?.llms_txt ?? `${window.location.origin}/llms.txt`
  const claude = `claude mcp add --transport http telltale ${mcp} \\
  --header "Authorization: Bearer tt_agent_…"`
  const cursor = JSON.stringify(
    {
      mcpServers: {
        telltale: { url: mcp, headers: { Authorization: "Bearer tt_agent_…" } },
      },
    },
    null,
    2
  )
  const restish = `restish api configure telltale ${links?.openapi ?? `${window.location.origin}/openapi.json`}
restish telltale list-issues --query "is:unresolved"`
  const ready = [
    "Triage the newest unresolved issues in my project. For each one add a note with root cause and confidence. Do not change status.",
    "Investigate one issue: claim it, find the cause in the repo, and propose resolve in the next release with a link to your PR.",
    "Write this week's summary for the team: what broke, what regressed, what got fixed.",
  ]
  return (
    <div className="grid gap-4">
      <Card size="sm">
        <CardHeader>
          <CardTitle>Remote MCP server</CardTitle>
          <CardDescription>
            Streamable HTTP. Authenticated with an agent token (Tokens → New
            agent token).
          </CardDescription>
        </CardHeader>
        <CardContent className="flex flex-col gap-3">
          <CopyField value={mcp} className="max-w-xl" />
          <div className="flex items-center gap-2 text-xs text-muted-foreground">
            <FileTextIcon className="size-3.5" /> Machine-readable overview for
            agents:
            <a
              href={llms}
              target="_blank"
              rel="noreferrer"
              className="inline-flex items-center gap-1 underline"
            >
              /llms.txt <ExternalLinkIcon className="size-3" />
            </a>
          </div>
        </CardContent>
      </Card>
      <Tabs defaultValue="claude">
        <TabsList>
          <TabsTrigger value="claude">Claude Code</TabsTrigger>
          <TabsTrigger value="cursor">Cursor / other MCP</TabsTrigger>
          <TabsTrigger value="restish">Restish (CLI)</TabsTrigger>
        </TabsList>
        <TabsContent value="claude" className="pt-3">
          <Snippet title="Terminal" value={claude} />
        </TabsContent>
        <TabsContent value="cursor" className="pt-3">
          <Snippet title="mcp.json" value={cursor} />
        </TabsContent>
        <TabsContent value="restish" className="pt-3">
          <Snippet title="Terminal" value={restish} />
        </TabsContent>
      </Tabs>
      <div className="grid gap-4 md:grid-cols-2">
        <Card size="sm">
          <CardHeader>
            <CardTitle>How agents behave here</CardTitle>
          </CardHeader>
          <CardContent className="grid gap-2 text-sm text-muted-foreground">
            <p>
              <b>Read-only</b> agents can look but not change. <b>Approval</b>{" "}
              agents&apos; changes become proposals you approve in the Proposals
              tab. <b>Full</b> agents change things at once, still marked as
              agent.
            </p>
            <p>
              Every agent has a daily action budget and a per-minute rate limit.
              Agents can never discard or delete issues.
            </p>
            <p>
              Comments, notes and claims go straight through for approval
              agents.
            </p>
          </CardContent>
        </Card>
        <Card size="sm">
          <CardHeader>
            <CardTitle>Ready-made prompts</CardTitle>
            <CardDescription>
              Paste into your agent after connecting it.
            </CardDescription>
          </CardHeader>
          <CardContent>
            <ItemGroup>
              {ready.map((r) => (
                <Item key={r} variant="outline" size="sm">
                  <ItemContent>
                    <ItemDescription className="line-clamp-none">
                      {r}
                    </ItemDescription>
                  </ItemContent>
                  <ItemActions>
                    <Button
                      variant="outline"
                      size="xs"
                      onClick={() => {
                        void navigator.clipboard?.writeText(r)
                        ok("Copied")
                      }}
                    >
                      Copy
                    </Button>
                  </ItemActions>
                </Item>
              ))}
            </ItemGroup>
          </CardContent>
        </Card>
      </div>
      {q.data ? (
        <Card size="sm">
          <CardHeader>
            <CardTitle>Your agent context</CardTitle>
            <CardDescription>
              What an agent sees when it asks who it is, using your session.
            </CardDescription>
          </CardHeader>
          <CardContent>
            <pre className="max-h-64 overflow-auto border bg-muted/40 p-2 text-xs whitespace-pre-wrap">
              {q.data.markdown}
            </pre>
          </CardContent>
        </Card>
      ) : null}
    </div>
  )
}

export function AgentsPage() {
  const isAdmin = useIsAdmin()
  const [tab, setTab] = React.useState("proposals")
  return (
    <>
      <PageHeader
        title="Agents"
        description="Review what agents want to change, watch their budgets and connect new ones over MCP."
      />
      <Tabs value={tab} onValueChange={(v) => setTab(String(v))}>
        <TabsList>
          <TabsTrigger value="proposals">Proposals</TabsTrigger>
          <TabsTrigger value="agents">Agents</TabsTrigger>
          <TabsTrigger value="triggers">Triggers</TabsTrigger>
          <TabsTrigger value="connect">Connect</TabsTrigger>
        </TabsList>
        <TabsContent value="proposals" className="pt-3">
          <Proposals />
        </TabsContent>
        <TabsContent value="agents" className="pt-3">
          {isAdmin ? (
            <AgentList />
          ) : (
            <EmptyNote
              title="Admins only"
              description="Agent budgets and activity are visible to admins."
            />
          )}
        </TabsContent>
        <TabsContent value="triggers" className="pt-3">
          <Triggers />
        </TabsContent>
        <TabsContent value="connect" className="pt-3">
          <Connect />
        </TabsContent>
      </Tabs>
    </>
  )
}

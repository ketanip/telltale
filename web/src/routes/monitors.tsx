import * as React from "react"
import {
  useInfiniteQuery,
  useMutation,
  useQueries,
  useQuery,
} from "@tanstack/react-query"
import { Link, useNavigate } from "@tanstack/react-router"
import {
  ChevronLeftIcon,
  PauseIcon,
  PlayIcon,
  PlusIcon,
  RotateCcwIcon,
  Trash2Icon,
} from "lucide-react"
import { Bar, BarChart, CartesianGrid, XAxis, YAxis } from "recharts"

import type { Monitor, MonitorSchedule } from "@/api"
import {
  createMonitorMutation,
  deleteMonitorMutation,
  disableMonitorMutation,
  getMonitorOptions,
  getMonitorUptimeOptions,
  listMonitorCheckInsInfiniteOptions,
  listMonitorsOptions,
  pauseMonitorMutation,
  resumeMonitorMutation,
  rotateMonitorTokensMutation,
  updateMonitorMutation,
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
  useProjects,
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
  FieldDescription,
  FieldGroup,
  FieldLabel,
} from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { NativeSelect, NativeSelectOption } from "@/components/ui/native-select"
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table"

const kindLabel = {
  cron: "Cron (SDK)",
  heartbeat: "Heartbeat URL",
  uptime: "Uptime check",
} as const

export function MonitorBadge({ status }: { status: Monitor["status"] }) {
  const bad = status === "error" || status === "missed" || status === "timeout"
  return (
    <Badge
      variant={bad ? "destructive" : status === "ok" ? "secondary" : "outline"}
    >
      {status}
    </Badge>
  )
}

function scheduleText(m: Monitor) {
  const s = m.schedule
  if (m.kind === "uptime" && m.uptime)
    return `${m.uptime.method} ${m.uptime.url}`
  if (s.type === "crontab") return s.crontab ?? ""
  return `every ${s.value} ${s.unit}${(s.value ?? 1) > 1 ? "s" : ""}`
}

export function MonitorsPage() {
  const { projects, isLoading } = useProjects()
  const results = useQueries({
    queries: projects.map((p) => ({
      ...listMonitorsOptions({ path: { project: p.slug } }),
      refetchInterval: 30_000,
    })),
  })
  const [creating, setCreating] = React.useState(false)
  const rows = results.flatMap((r, i) =>
    (r.data?.monitors ?? []).map((m) => ({ m, slug: projects[i].slug }))
  )
  const failing = rows.filter(({ m }) =>
    ["error", "missed", "timeout"].includes(m.status)
  ).length
  const healthy = rows.filter(({ m }) => m.status === "ok").length
  return (
    <>
      <PageHeader
        title="Monitors"
        description="Cron jobs, heartbeats and uptime checks in one place."
      >
        <Button
          size="sm"
          disabled={projects.length === 0}
          onClick={() => setCreating(true)}
        >
          <PlusIcon /> New monitor
        </Button>
      </PageHeader>
      <div className="grid gap-4 md:grid-cols-3">
        <Card size="sm">
          <CardHeader>
            <CardDescription>Healthy</CardDescription>
            <CardTitle className="text-2xl">{healthy}</CardTitle>
          </CardHeader>
        </Card>
        <Card size="sm">
          <CardHeader>
            <CardDescription>Failing right now</CardDescription>
            <CardTitle
              className={`text-2xl ${failing ? "text-destructive" : ""}`}
            >
              {failing}
            </CardTitle>
          </CardHeader>
        </Card>
        <Card size="sm">
          <CardHeader>
            <CardDescription>Monitors</CardDescription>
            <CardTitle className="text-2xl">{rows.length}</CardTitle>
          </CardHeader>
        </Card>
      </div>
      {isLoading || results.some((r) => r.isLoading) ? (
        <ListSkeleton />
      ) : rows.length === 0 ? (
        <EmptyNote
          title="No monitors yet"
          description="Create a cron, heartbeat or uptime monitor."
        />
      ) : (
        <div className="border">
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>Monitor</TableHead>
                <TableHead>Type</TableHead>
                <TableHead>Schedule</TableHead>
                <TableHead>Status</TableHead>
                <TableHead>Last</TableHead>
                <TableHead>Next</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {rows.map(({ m, slug }) => (
                <TableRow key={m.id}>
                  <TableCell className="font-medium">
                    <Link
                      to="/monitors/$project/$monitor"
                      params={{ project: slug, monitor: m.slug }}
                      className="hover:underline"
                    >
                      {m.name || m.slug}
                    </Link>
                    <div className="text-xs text-muted-foreground">{slug}</div>
                  </TableCell>
                  <TableCell>
                    <Badge variant="outline">{kindLabel[m.kind]}</Badge>
                  </TableCell>
                  <TableCell className="max-w-64 truncate font-mono text-xs">
                    {scheduleText(m)}
                  </TableCell>
                  <TableCell>
                    <MonitorBadge status={m.status} />
                  </TableCell>
                  <TableCell className="text-xs text-muted-foreground">
                    {ago(m.last_check_in_at)}
                  </TableCell>
                  <TableCell className="text-xs text-muted-foreground">
                    {m.next_expected_at ? when(m.next_expected_at) : "—"}
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </div>
      )}
      <Card size="sm">
        <CardHeader>
          <CardTitle>Report a cron job without an SDK</CardTitle>
          <CardDescription>
            Each heartbeat monitor gets a secret URL. Ping it when the job
            succeeds or fails.
          </CardDescription>
        </CardHeader>
        <CardContent>
          <Snippet
            title="crontab"
            value={`0 3 * * * /opt/backup.sh \\
  && curl -fsS "<ping url>" \\
  || curl -fsS "<ping url>?status=error"`}
          />
        </CardContent>
      </Card>
      {creating ? (
        <MonitorDialog monitor={null} onClose={() => setCreating(false)} />
      ) : null}
    </>
  )
}

const units = ["minute", "hour", "day", "week", "month"] as const

function MonitorDialog({
  monitor,
  project: fixedProject,
  onClose,
}: {
  monitor: Monitor | null
  project?: string
  onClose: () => void
}) {
  const refresh = useRefresh()
  const { projects } = useProjects()
  const editing = monitor !== null
  const [project, setProject] = React.useState(fixedProject ?? "")
  const slugProject = project || projects[0]?.slug || ""
  const [kind, setKind] = React.useState<Monitor["kind"]>(
    monitor?.kind ?? "cron"
  )
  const [name, setName] = React.useState(monitor?.name ?? "")
  const [slug, setSlug] = React.useState(monitor?.slug ?? "")
  const [tz, setTz] = React.useState(monitor?.timezone ?? "UTC")
  const [schedType, setSchedType] = React.useState<MonitorSchedule["type"]>(
    monitor?.schedule.type ?? "crontab"
  )
  const [crontab, setCrontab] = React.useState(
    monitor?.schedule.crontab ?? "0 3 * * *"
  )
  const [value, setValue] = React.useState(
    String(monitor?.schedule.value ?? (kind === "uptime" ? 60 : 1))
  )
  const [unit, setUnit] = React.useState<string>(
    monitor?.schedule.unit ?? (kind === "uptime" ? "second" : "hour")
  )
  const [margin, setMargin] = React.useState(
    String(monitor?.checkin_margin ?? 5)
  )
  const [runtime, setRuntime] = React.useState(
    String(monitor?.max_runtime ?? 30)
  )
  const [failT, setFailT] = React.useState(
    String(monitor?.failure_threshold ?? 1)
  )
  const [recT, setRecT] = React.useState(
    String(monitor?.recovery_threshold ?? 1)
  )
  const [url, setUrl] = React.useState(monitor?.uptime?.url ?? "")
  const [method, setMethod] = React.useState<"GET" | "HEAD" | "POST">(
    monitor?.uptime?.method ?? "GET"
  )
  const [expected, setExpected] = React.useState(
    String(monitor?.uptime?.expected_status ?? "")
  )
  const [timeout, setTimeoutMs] = React.useState(
    String(monitor?.uptime?.timeout_ms ?? 10000)
  )
  const done = () => {
    ok(editing ? "Monitor saved" : "Monitor created")
    refresh()
    onClose()
  }
  const create = useMutation({ ...createMonitorMutation(), onSuccess: done })
  const update = useMutation({ ...updateMonitorMutation(), onSuccess: done })

  const schedule: MonitorSchedule =
    kind === "uptime"
      ? { type: "interval", value: Number(value), unit: "second" }
      : schedType === "crontab"
        ? { type: "crontab", crontab }
        : {
            type: "interval",
            value: Number(value),
            unit: unit as MonitorSchedule["unit"],
          }
  const uptime =
    kind === "uptime"
      ? {
          url,
          method,
          timeout_ms: Number(timeout) || undefined,
          expected_status: expected ? Number(expected) : undefined,
        }
      : undefined
  const common = {
    name: name || undefined,
    timezone: tz,
    checkin_margin: Number(margin),
    max_runtime: Number(runtime),
    failure_threshold: Number(failT),
    recovery_threshold: Number(recT),
    schedule,
    uptime,
  }
  const submit = () =>
    editing
      ? update.mutate({
          path: { project: fixedProject ?? slugProject, monitor: monitor.slug },
          body: { ...common, slug },
        })
      : create.mutate({
          path: { project: slugProject },
          body: { ...common, kind, slug },
        })
  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="max-h-[90vh] overflow-y-auto sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>{editing ? "Edit monitor" : "New monitor"}</DialogTitle>
          <DialogDescription>
            {kind === "cron"
              ? "A job that checks in through the SDK. Missed or failed runs raise an alert."
              : kind === "heartbeat"
                ? "A job that calls a secret URL when it runs."
                : "Telltale requests a URL on a schedule and records the result."}
          </DialogDescription>
        </DialogHeader>
        <FieldGroup>
          {!editing ? (
            <>
              <Field>
                <FieldLabel htmlFor="mo-project">Project</FieldLabel>
                <ProjectSelect
                  id="mo-project"
                  value={slugProject}
                  onChange={setProject}
                />
              </Field>
              <Field>
                <FieldLabel htmlFor="mo-kind">Type</FieldLabel>
                <NativeSelect
                  id="mo-kind"
                  value={kind}
                  onChange={(e) => {
                    const k = e.target.value as Monitor["kind"]
                    setKind(k)
                    if (k === "uptime") {
                      setValue("60")
                    }
                  }}
                >
                  {(Object.keys(kindLabel) as (keyof typeof kindLabel)[]).map(
                    (k) => (
                      <NativeSelectOption key={k} value={k}>
                        {kindLabel[k]}
                      </NativeSelectOption>
                    )
                  )}
                </NativeSelect>
              </Field>
            </>
          ) : null}
          <div className="grid grid-cols-2 gap-3">
            <Field>
              <FieldLabel htmlFor="mo-name">Name</FieldLabel>
              <Input
                id="mo-name"
                value={name}
                onChange={(e) => setName(e.target.value)}
                placeholder="Nightly backup"
              />
            </Field>
            <Field>
              <FieldLabel htmlFor="mo-slug">Slug</FieldLabel>
              <Input
                id="mo-slug"
                value={slug}
                onChange={(e) => setSlug(e.target.value)}
                placeholder="nightly-backup"
              />
            </Field>
          </div>
          {kind === "uptime" ? (
            <>
              <Field>
                <FieldLabel htmlFor="mo-url">URL</FieldLabel>
                <Input
                  id="mo-url"
                  value={url}
                  onChange={(e) => setUrl(e.target.value)}
                  placeholder="https://shop.example.com/health"
                />
              </Field>
              <div className="grid grid-cols-3 gap-3">
                <Field>
                  <FieldLabel htmlFor="mo-method">Method</FieldLabel>
                  <NativeSelect
                    id="mo-method"
                    value={method}
                    onChange={(e) =>
                      setMethod(e.target.value as "GET" | "HEAD" | "POST")
                    }
                  >
                    <NativeSelectOption>GET</NativeSelectOption>
                    <NativeSelectOption>HEAD</NativeSelectOption>
                    <NativeSelectOption>POST</NativeSelectOption>
                  </NativeSelect>
                </Field>
                <Field>
                  <FieldLabel htmlFor="mo-exp">Expected status</FieldLabel>
                  <Input
                    id="mo-exp"
                    value={expected}
                    onChange={(e) => setExpected(e.target.value)}
                    placeholder="any 2xx"
                  />
                </Field>
                <Field>
                  <FieldLabel htmlFor="mo-to">Timeout (ms)</FieldLabel>
                  <Input
                    id="mo-to"
                    value={timeout}
                    onChange={(e) => setTimeoutMs(e.target.value)}
                  />
                </Field>
              </div>
              <Field>
                <FieldLabel htmlFor="mo-int">Check every (seconds)</FieldLabel>
                <Input
                  id="mo-int"
                  value={value}
                  onChange={(e) => setValue(e.target.value)}
                />
              </Field>
            </>
          ) : (
            <>
              <Field>
                <FieldLabel htmlFor="mo-st">Schedule</FieldLabel>
                <NativeSelect
                  id="mo-st"
                  value={schedType}
                  onChange={(e) =>
                    setSchedType(e.target.value as MonitorSchedule["type"])
                  }
                >
                  <NativeSelectOption value="crontab">
                    Crontab
                  </NativeSelectOption>
                  <NativeSelectOption value="interval">
                    Every N units
                  </NativeSelectOption>
                </NativeSelect>
              </Field>
              {schedType === "crontab" ? (
                <Field>
                  <FieldLabel htmlFor="mo-cron">Crontab</FieldLabel>
                  <Input
                    id="mo-cron"
                    className="font-mono"
                    value={crontab}
                    onChange={(e) => setCrontab(e.target.value)}
                  />
                  <FieldDescription>
                    5 fields, or @hourly, @daily.
                  </FieldDescription>
                </Field>
              ) : (
                <div className="grid grid-cols-2 gap-3">
                  <Field>
                    <FieldLabel htmlFor="mo-val">Every</FieldLabel>
                    <Input
                      id="mo-val"
                      value={value}
                      onChange={(e) => setValue(e.target.value)}
                    />
                  </Field>
                  <Field>
                    <FieldLabel htmlFor="mo-unit">Unit</FieldLabel>
                    <NativeSelect
                      id="mo-unit"
                      value={unit}
                      onChange={(e) => setUnit(e.target.value)}
                    >
                      {units.map((u) => (
                        <NativeSelectOption key={u}>{u}</NativeSelectOption>
                      ))}
                    </NativeSelect>
                  </Field>
                </div>
              )}
              <div className="grid grid-cols-3 gap-3">
                <Field>
                  <FieldLabel htmlFor="mo-tz">Timezone</FieldLabel>
                  <Input
                    id="mo-tz"
                    value={tz}
                    onChange={(e) => setTz(e.target.value)}
                  />
                </Field>
                <Field>
                  <FieldLabel htmlFor="mo-margin">Margin (min)</FieldLabel>
                  <Input
                    id="mo-margin"
                    value={margin}
                    onChange={(e) => setMargin(e.target.value)}
                  />
                </Field>
                <Field>
                  <FieldLabel htmlFor="mo-rt">Max runtime (min)</FieldLabel>
                  <Input
                    id="mo-rt"
                    value={runtime}
                    onChange={(e) => setRuntime(e.target.value)}
                  />
                </Field>
              </div>
            </>
          )}
          <div className="grid grid-cols-2 gap-3">
            <Field>
              <FieldLabel htmlFor="mo-ft">Failures before alert</FieldLabel>
              <Input
                id="mo-ft"
                value={failT}
                onChange={(e) => setFailT(e.target.value)}
              />
            </Field>
            <Field>
              <FieldLabel htmlFor="mo-rc">Successes to recover</FieldLabel>
              <Input
                id="mo-rc"
                value={recT}
                onChange={(e) => setRecT(e.target.value)}
              />
            </Field>
          </div>
        </FieldGroup>
        <DialogFooter>
          <Button variant="outline" onClick={onClose}>
            Cancel
          </Button>
          <Button
            disabled={!slug || create.isPending || update.isPending}
            onClick={submit}
          >
            {editing ? "Save" : "Create monitor"}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

const upConfig = {
  ok: { label: "Passed", color: "var(--chart-2)" },
  failures: { label: "Failed", color: "var(--destructive)" },
} satisfies ChartConfig

export function MonitorDetailPage({
  project,
  monitor,
}: {
  project: string
  monitor: string
}) {
  const navigate = useNavigate()
  const refresh = useRefresh()
  const q = useQuery({
    ...getMonitorOptions({ path: { project, monitor } }),
    refetchInterval: 30_000,
  })
  const m = q.data
  const uptime = useQuery({
    ...getMonitorUptimeOptions({ path: { project, monitor } }),
    meta: { silent: true },
  })
  const checks = useInfiniteQuery({
    ...listMonitorCheckInsInfiniteOptions({
      path: { project, monitor },
      query: { limit: 20 },
    }),
    initialPageParam: "",
    getNextPageParam: (last) => last.next_cursor || undefined,
  })
  const path = { project, monitor }
  const after = (t: string) => () => {
    ok(t)
    refresh()
  }
  const pause = useMutation({
    ...pauseMonitorMutation(),
    onSuccess: after("Paused"),
  })
  const resume = useMutation({
    ...resumeMonitorMutation(),
    onSuccess: after("Resumed"),
  })
  const disable = useMutation({
    ...disableMonitorMutation(),
    onSuccess: after("Disabled"),
  })
  const rotate = useMutation({
    ...rotateMonitorTokensMutation(),
    onSuccess: after("URLs rotated"),
  })
  const del = useMutation({
    ...deleteMonitorMutation(),
    onSuccess: () => {
      ok("Monitor deleted")
      refresh()
      void navigate({ to: "/monitors" })
    },
  })
  const [edit, setEdit] = React.useState(false)
  const [ask, setAsk] = React.useState<"delete" | "rotate" | "disable" | null>(
    null
  )
  const buckets = (uptime.data?.buckets ?? []).map((b) => ({
    day: new Date(b.start).toLocaleDateString("en-GB", {
      day: "2-digit",
      month: "short",
    }),
    ok: b.checks - b.failures,
    failures: b.failures,
  }))
  const rows = checks.data?.pages.flatMap((p) => p.check_ins ?? []) ?? []
  return (
    <>
      <PageHeader
        title={m ? m.name || m.slug : monitor}
        description={m ? `${project} · ${kindLabel[m.kind]}` : project}
      >
        <Button
          variant="outline"
          size="sm"
          onClick={() => void navigate({ to: "/monitors" })}
        >
          <ChevronLeftIcon /> All monitors
        </Button>
        {m ? (
          <>
            <Button variant="outline" size="sm" onClick={() => setEdit(true)}>
              Edit
            </Button>
            {m.status === "paused" || m.status === "disabled" ? (
              <Button
                variant="outline"
                size="sm"
                onClick={() => resume.mutate({ path })}
              >
                <PlayIcon /> Resume
              </Button>
            ) : (
              <Button
                variant="outline"
                size="sm"
                onClick={() => pause.mutate({ path })}
              >
                <PauseIcon /> Pause
              </Button>
            )}
            <Button
              variant="outline"
              size="sm"
              onClick={() => setAsk("disable")}
            >
              Disable
            </Button>
            <Button
              variant="outline"
              size="sm"
              onClick={() => setAsk("rotate")}
            >
              <RotateCcwIcon /> Rotate URLs
            </Button>
            <Button
              variant="destructive"
              size="sm"
              onClick={() => setAsk("delete")}
            >
              <Trash2Icon /> Delete
            </Button>
          </>
        ) : null}
      </PageHeader>
      {q.isLoading ? <ListSkeleton /> : null}
      {m ? (
        <>
          <div className="grid gap-4 md:grid-cols-4">
            <Card size="sm">
              <CardHeader>
                <CardDescription>Status</CardDescription>
                <CardTitle>
                  <MonitorBadge status={m.status} />
                </CardTitle>
              </CardHeader>
            </Card>
            <Card size="sm">
              <CardHeader>
                <CardDescription>Schedule</CardDescription>
                <CardTitle className="truncate font-mono text-sm">
                  {scheduleText(m)}
                </CardTitle>
              </CardHeader>
            </Card>
            <Card size="sm">
              <CardHeader>
                <CardDescription>Last check-in</CardDescription>
                <CardTitle className="text-sm">
                  {ago(m.last_check_in_at)}
                </CardTitle>
              </CardHeader>
            </Card>
            <Card size="sm">
              <CardHeader>
                <CardDescription>
                  Uptime ({uptime.data ? "30 days" : "…"})
                </CardDescription>
                <CardTitle className="text-2xl">
                  {uptime.data?.uptime_percent !== undefined
                    ? `${uptime.data.uptime_percent.toFixed(2)}%`
                    : "—"}
                </CardTitle>
              </CardHeader>
            </Card>
          </div>
          <div className="grid gap-4 lg:grid-cols-2">
            <Card size="sm">
              <CardHeader>
                <CardTitle>URLs</CardTitle>
                <CardDescription>
                  The URLs are the secret. Rotating replaces them.
                </CardDescription>
              </CardHeader>
              <CardContent className="grid gap-3">
                {m.ping_url ? (
                  <div className="grid gap-1">
                    <span className="text-xs text-muted-foreground">
                      Heartbeat URL
                    </span>
                    <CopyField value={m.ping_url} />
                  </div>
                ) : null}
                <div className="grid gap-1">
                  <span className="text-xs text-muted-foreground">
                    Badge URL
                  </span>
                  <CopyField value={m.badge_url} />
                  <img
                    src={m.badge_url}
                    alt={`Status badge for ${m.name || m.slug}`}
                    className="mt-1 h-5 w-fit"
                  />
                </div>
              </CardContent>
            </Card>
            <Card size="sm">
              <CardHeader>
                <CardTitle>Uptime history</CardTitle>
                <CardDescription>
                  Checks per day, passed and failed.
                </CardDescription>
              </CardHeader>
              <CardContent>
                {buckets.length === 0 ? (
                  <p className="text-sm text-muted-foreground">No data yet.</p>
                ) : (
                  <ChartContainer config={upConfig} className="h-40 w-full">
                    <BarChart data={buckets}>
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
                        dataKey="ok"
                        stackId="a"
                        fill="var(--color-ok)"
                        isAnimationActive={false}
                      />
                      <Bar
                        dataKey="failures"
                        stackId="a"
                        fill="var(--color-failures)"
                        isAnimationActive={false}
                      />
                    </BarChart>
                  </ChartContainer>
                )}
              </CardContent>
            </Card>
          </div>
          {m.uptime?.last_error ? (
            <p className="text-sm text-destructive">
              Last error: {m.uptime.last_error}
            </p>
          ) : null}
          <Card size="sm">
            <CardHeader>
              <CardTitle>Check-ins</CardTitle>
            </CardHeader>
            <CardContent className="grid gap-3">
              {rows.length === 0 && !checks.isLoading ? (
                <p className="text-sm text-muted-foreground">
                  No check-ins yet.
                </p>
              ) : (
                <Table>
                  <TableHeader>
                    <TableRow>
                      <TableHead>Started</TableHead>
                      <TableHead>Status</TableHead>
                      <TableHead>Duration</TableHead>
                      <TableHead>Expected</TableHead>
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {rows.map((c) => (
                      <TableRow key={c.id}>
                        <TableCell className="text-xs">
                          {when(c.started_at)}
                        </TableCell>
                        <TableCell>
                          <Badge
                            variant={
                              c.status === "ok"
                                ? "secondary"
                                : c.status === "in_progress"
                                  ? "outline"
                                  : "destructive"
                            }
                          >
                            {c.status}
                          </Badge>
                        </TableCell>
                        <TableCell className="text-xs tabular-nums">
                          {c.duration_ms !== undefined
                            ? `${c.duration_ms} ms`
                            : "—"}
                        </TableCell>
                        <TableCell className="text-xs text-muted-foreground">
                          {c.expected_at ? when(c.expected_at) : "—"}
                        </TableCell>
                      </TableRow>
                    ))}
                  </TableBody>
                </Table>
              )}
              {checks.hasNextPage ? (
                <Button
                  variant="outline"
                  size="sm"
                  className="w-fit"
                  disabled={checks.isFetchingNextPage}
                  onClick={() => void checks.fetchNextPage()}
                >
                  Load more
                </Button>
              ) : null}
            </CardContent>
          </Card>
        </>
      ) : null}
      {edit && m ? (
        <MonitorDialog
          monitor={m}
          project={project}
          onClose={() => setEdit(false)}
        />
      ) : null}
      <Confirm
        open={ask !== null}
        onOpenChange={(o) => !o && setAsk(null)}
        destructive
        title={
          ask === "delete"
            ? "Delete this monitor?"
            : ask === "rotate"
              ? "Rotate the heartbeat and badge URLs?"
              : "Disable this monitor?"
        }
        description={
          ask === "delete"
            ? "Its check-in history is deleted too."
            : ask === "rotate"
              ? "Jobs using the old heartbeat URL will stop reporting until updated."
              : "No check-ins are expected and no alerts fire until you resume it."
        }
        confirmLabel={
          ask === "delete" ? "Delete" : ask === "rotate" ? "Rotate" : "Disable"
        }
        onConfirm={() => {
          if (ask === "delete") del.mutate({ path })
          else if (ask === "rotate") rotate.mutate({ path })
          else disable.mutate({ path })
        }}
      />
    </>
  )
}

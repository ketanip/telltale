import * as React from "react"
import { useMutation, useQuery } from "@tanstack/react-query"
import { Link, useNavigate } from "@tanstack/react-router"
import { ChevronLeftIcon, EyeIcon, EyeOffIcon } from "lucide-react"
import { CartesianGrid, Line, LineChart, XAxis, YAxis } from "recharts"

import type { ReleaseHealth } from "@/api"
import {
  getReleaseOptions,
  hideEnvironmentMutation,
  listDeploysOptions,
  listEnvironmentsOptions,
  listOrgReleasesOptions,
  listReleasesOptions,
  queryReleaseHealthOptions,
  unhideEnvironmentMutation,
} from "@/api/@tanstack/react-query.gen"
import {
  ago,
  EmptyNote,
  ListSkeleton,
  ProjectSelect,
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
import { Progress } from "@/components/ui/progress"
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table"

const pct = (n?: number) =>
  n === undefined || n === null ? "—" : `${n.toFixed(2)}%`

function CrashFree({ n }: { n?: number }) {
  if (n === undefined || n === null)
    return <span className="text-muted-foreground">no sessions</span>
  return <Badge variant={n < 99 ? "destructive" : "secondary"}>{pct(n)}</Badge>
}

export function ReleasesPage() {
  const { projects } = useProjects()
  const [project, setProject] = React.useState("")
  const org = useQuery({
    ...listOrgReleasesOptions({ query: { limit: 50 } }),
    enabled: project === "",
  })
  const per = useQuery({
    ...listReleasesOptions({
      path: { project: project || "-" },
      query: { limit: 50 },
    }),
    enabled: project !== "",
  })
  const q = project ? per : org
  const rows = q.data?.releases ?? []
  const slugOf = (ids: number[] | null | undefined) =>
    projects.find((p) => p.id === ids?.[0])?.slug ?? project
  return (
    <>
      <PageHeader
        title="Releases"
        description="Release health from SDK sessions: how many sessions ended without a crash."
      >
        <div className="w-48">
          <ProjectSelect
            value={project}
            onChange={setProject}
            all="All projects"
          />
        </div>
      </PageHeader>
      {q.isLoading ? (
        <ListSkeleton />
      ) : rows.length === 0 ? (
        <EmptyNote
          title="No releases yet"
          description="Releases appear when an SDK sends a release name."
        />
      ) : (
        <div className="border">
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>Release</TableHead>
                <TableHead>Project</TableHead>
                <TableHead>Created</TableHead>
                <TableHead>Crash-free sessions</TableHead>
                <TableHead>Crash-free users</TableHead>
                <TableHead className="text-right">Sessions</TableHead>
                <TableHead className="text-right">New issues</TableHead>
                <TableHead className="text-right">Deploys</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {rows.map((r) => {
                const slug = slugOf(r.project_ids)
                return (
                  <TableRow key={`${slug}/${r.version}`}>
                    <TableCell className="font-medium">
                      <Link
                        to="/releases/$project/$version"
                        params={{ project: slug, version: r.version }}
                        className="hover:underline"
                      >
                        {r.version}
                      </Link>
                    </TableCell>
                    <TableCell className="text-muted-foreground">
                      {slug}
                    </TableCell>
                    <TableCell className="text-xs text-muted-foreground">
                      {ago(r.date_released ?? r.created_at)}
                    </TableCell>
                    <TableCell>
                      <CrashFree n={r.health?.crash_free_sessions} />
                    </TableCell>
                    <TableCell>
                      <CrashFree n={r.health?.crash_free_users} />
                    </TableCell>
                    <TableCell className="text-right tabular-nums">
                      {(r.health?.sessions ?? 0).toLocaleString()}
                    </TableCell>
                    <TableCell className="text-right tabular-nums">
                      {r.new_issues}
                    </TableCell>
                    <TableCell className="text-right tabular-nums">
                      {r.deploy_count}
                    </TableCell>
                  </TableRow>
                )
              })}
            </TableBody>
          </Table>
        </div>
      )}
      {project ? <EnvironmentsCard project={project} /> : null}
    </>
  )
}

function EnvironmentsCard({ project }: { project: string }) {
  const refresh = useRefresh()
  const envs = useQuery(listEnvironmentsOptions({ path: { project } }))
  const hide = useMutation({
    ...hideEnvironmentMutation(),
    onSuccess: refresh,
  })
  const unhide = useMutation({
    ...unhideEnvironmentMutation(),
    onSuccess: refresh,
  })
  const list = envs.data?.environments ?? []
  return (
    <Card size="sm">
      <CardHeader>
        <CardTitle>Environments · {project}</CardTitle>
        <CardDescription>
          Hidden environments are left out of issue filters and release health.
        </CardDescription>
      </CardHeader>
      <CardContent className="flex flex-wrap gap-2">
        {list.length === 0 ? (
          <span className="text-sm text-muted-foreground">
            No environments seen yet.
          </span>
        ) : null}
        {list.map((e) => (
          <div key={e.id} className="flex items-center gap-2 border px-2 py-1">
            <span className={e.hidden ? "text-muted-foreground" : ""}>
              {e.name}
            </span>
            {e.hidden ? <Badge variant="outline">hidden</Badge> : null}
            <Button
              variant="ghost"
              size="icon-xs"
              aria-label={e.hidden ? `Show ${e.name}` : `Hide ${e.name}`}
              onClick={() =>
                (e.hidden ? unhide : hide).mutate({
                  path: { project, environment: e.name },
                })
              }
            >
              {e.hidden ? <EyeIcon /> : <EyeOffIcon />}
            </Button>
          </div>
        ))}
      </CardContent>
    </Card>
  )
}

const config = {
  crash_free_sessions: {
    label: "Crash-free sessions",
    color: "var(--chart-2)",
  },
  crash_free_users: { label: "Crash-free users", color: "var(--chart-4)" },
} satisfies ChartConfig

function Stat({ label, value }: { label: string; value: string }) {
  return (
    <Card size="sm">
      <CardHeader>
        <CardDescription>{label}</CardDescription>
        <CardTitle className="text-2xl tabular-nums">{value}</CardTitle>
      </CardHeader>
    </Card>
  )
}

export function ReleaseDetailPage({
  project,
  version,
}: {
  project: string
  version: string
}) {
  const navigate = useNavigate()
  const rel = useQuery(
    getReleaseOptions({
      path: { project, version },
      query: { health_days: 14 },
    })
  )
  const deploys = useQuery(listDeploysOptions({ path: { project, version } }))
  const health = useQuery({
    ...queryReleaseHealthOptions({
      path: { project },
      query: { release: version },
    }),
    meta: { silent: true },
  })
  const r = rel.data
  const totals: ReleaseHealth | undefined =
    health.data?.totals ?? r?.health ?? undefined
  const series = (health.data?.series ?? []).map((b) => ({
    day: new Date(b.start).toLocaleDateString("en-GB", {
      day: "2-digit",
      month: "short",
    }),
    crash_free_sessions: b.crash_free_sessions ?? null,
    crash_free_users: b.crash_free_users ?? null,
  }))
  return (
    <>
      <PageHeader
        title={`Release ${version}`}
        description={`${project}${r ? ` · created ${when(r.created_at)}` : ""}`}
      >
        <Button
          variant="outline"
          size="sm"
          onClick={() => void navigate({ to: "/releases" })}
        >
          <ChevronLeftIcon /> All releases
        </Button>
      </PageHeader>
      {rel.isLoading ? <ListSkeleton /> : null}
      <div className="grid gap-4 md:grid-cols-4">
        <Stat
          label="Crash-free sessions"
          value={pct(totals?.crash_free_sessions)}
        />
        <Stat label="Crash-free users" value={pct(totals?.crash_free_users)} />
        <Stat
          label="Sessions"
          value={(totals?.sessions ?? 0).toLocaleString()}
        />
        <Stat label="New issues" value={String(r?.new_issues ?? 0)} />
      </div>
      <Card size="sm">
        <CardHeader>
          <CardTitle>Crash-free over time</CardTitle>
          <CardDescription>
            {totals
              ? `${totals.crashed} crashed, ${totals.errored} errored, ${totals.abnormal} abnormal of ${totals.sessions} sessions.`
              : "No session data."}
          </CardDescription>
        </CardHeader>
        <CardContent>
          {series.length === 0 ? (
            <p className="text-sm text-muted-foreground">
              No session data for this release yet.
            </p>
          ) : (
            <ChartContainer config={config} className="h-56 w-full">
              <LineChart data={series}>
                <CartesianGrid vertical={false} />
                <XAxis
                  dataKey="day"
                  tickLine={false}
                  axisLine={false}
                  fontSize={10}
                />
                <YAxis
                  domain={[(min: number) => Math.floor(min - 1), 100]}
                  tickLine={false}
                  axisLine={false}
                  fontSize={10}
                  width={32}
                />
                <ChartTooltip content={<ChartTooltipContent />} />
                <Line
                  dataKey="crash_free_sessions"
                  stroke="var(--color-crash_free_sessions)"
                  strokeWidth={2}
                  dot={false}
                  isAnimationActive={false}
                />
                <Line
                  dataKey="crash_free_users"
                  stroke="var(--color-crash_free_users)"
                  strokeWidth={2}
                  dot={false}
                  isAnimationActive={false}
                />
              </LineChart>
            </ChartContainer>
          )}
          {totals && totals.sessions > 0 ? (
            <div className="mt-3 flex items-center gap-2 text-xs text-muted-foreground">
              <span className="w-24">Healthy</span>
              <Progress
                value={((totals.exited ?? 0) / totals.sessions) * 100}
                className="flex-1"
              />
            </div>
          ) : null}
        </CardContent>
      </Card>
      <Card size="sm">
        <CardHeader>
          <CardTitle>Deploys</CardTitle>
        </CardHeader>
        <CardContent>
          {(deploys.data?.deploys ?? []).length === 0 ? (
            <p className="text-sm text-muted-foreground">
              No deploys recorded for this release.
            </p>
          ) : (
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>Environment</TableHead>
                  <TableHead>Name</TableHead>
                  <TableHead>Finished</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {deploys.data?.deploys?.map((d) => (
                  <TableRow key={d.id}>
                    <TableCell>
                      <Badge variant="outline">{d.environment}</Badge>
                    </TableCell>
                    <TableCell>{d.name ?? "—"}</TableCell>
                    <TableCell className="text-xs text-muted-foreground">
                      {when(d.date_finished)}
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          )}
        </CardContent>
      </Card>
    </>
  )
}

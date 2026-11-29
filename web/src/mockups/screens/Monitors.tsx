import { PlusIcon } from "lucide-react"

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
  CodeBlock,
  CodeBlockActions,
  CodeBlockContent,
  CodeBlockCopyButton,
  CodeBlockHeader,
  CodeBlockTitle,
} from "@/components/ui/code-block"
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table"
import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from "@/components/ui/tooltip"
import { MonitorBadge, PageHeader } from "../bits"
import { monitors, type MonitorStatus } from "../data"

const kindLabel = {
  cron: "Cron (SDK)",
  heartbeat: "Heartbeat URL",
  uptime: "Uptime check",
}

function History({ runs }: { runs: MonitorStatus[] }) {
  return (
    <div className="flex gap-0.5">
      {runs.map((r, i) => (
        <Tooltip key={i}>
          <TooltipTrigger
            render={
              <span
                className={`block h-5 w-1.5 ${r === "ok" ? "bg-emerald-500" : r === "paused" ? "bg-muted" : "bg-destructive"}`}
              />
            }
          />
          <TooltipContent>{r}</TooltipContent>
        </Tooltip>
      ))}
    </div>
  )
}

export function MonitorsScreen() {
  return (
    <>
      <PageHeader
        title="Monitors"
        description="Cron jobs, heartbeats and uptime checks in one place."
      >
        <Button size="sm">
          <PlusIcon /> New monitor
        </Button>
      </PageHeader>

      <div className="grid gap-4 md:grid-cols-3">
        <Card size="sm">
          <CardHeader>
            <CardDescription>Healthy</CardDescription>
            <CardTitle className="text-2xl">2</CardTitle>
          </CardHeader>
        </Card>
        <Card size="sm">
          <CardHeader>
            <CardDescription>Failing right now</CardDescription>
            <CardTitle className="text-2xl text-destructive">3</CardTitle>
          </CardHeader>
        </Card>
        <Card size="sm">
          <CardHeader>
            <CardDescription>Uptime, last 30 days</CardDescription>
            <CardTitle className="text-2xl">99.94%</CardTitle>
          </CardHeader>
        </Card>
      </div>

      <div className="border">
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>Monitor</TableHead>
              <TableHead>Type</TableHead>
              <TableHead>Schedule</TableHead>
              <TableHead>Status</TableHead>
              <TableHead>Recent runs</TableHead>
              <TableHead>Last</TableHead>
              <TableHead>Next</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {monitors.map((m) => (
              <TableRow key={m.name}>
                <TableCell className="font-medium">{m.name}</TableCell>
                <TableCell>
                  <Badge variant="outline">{kindLabel[m.kind]}</Badge>
                </TableCell>
                <TableCell className="font-mono text-xs">
                  {m.schedule}
                </TableCell>
                <TableCell>
                  <MonitorBadge status={m.status} />
                </TableCell>
                <TableCell>
                  <History runs={m.history} />
                </TableCell>
                <TableCell className="text-xs text-muted-foreground">
                  {m.last}
                </TableCell>
                <TableCell className="text-xs text-muted-foreground">
                  {m.next}
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      </div>

      <Card size="sm">
        <CardHeader>
          <CardTitle>Report a cron job without an SDK</CardTitle>
          <CardDescription>
            Each heartbeat monitor gets a secret URL. Ping it when the job
            succeeds or fails.
          </CardDescription>
        </CardHeader>
        <CardContent>
          <CodeBlock size="sm">
            <CodeBlockHeader>
              <CodeBlockTitle>crontab</CodeBlockTitle>
              <CodeBlockActions>
                <CodeBlockCopyButton value={heartbeatCron} />
              </CodeBlockActions>
            </CodeBlockHeader>
            <CodeBlockContent>{heartbeatCron}</CodeBlockContent>
          </CodeBlock>
        </CardContent>
      </Card>
    </>
  )
}

const heartbeatCron = `0 3 * * * /opt/db-backup.sh \\
  && curl -fsS https://telltale.example.com/api/monitors/hb_7Kq2…/ping \\
  || curl -fsS "https://telltale.example.com/api/monitors/hb_7Kq2…/ping?status=error"`

import { CartesianGrid, Line, LineChart, XAxis, YAxis } from "recharts"

import { Badge } from "@/components/ui/badge"
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/components/ui/card"
import {
  ChartContainer,
  ChartLegend,
  ChartLegendContent,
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
import { PageHeader } from "../bits"
import { crashFreeSeries, releases } from "../data"

const config = {
  r2131: { label: "2.13.1", color: "var(--chart-2)" },
  r2140: { label: "2.14.0", color: "var(--destructive)" },
} satisfies ChartConfig

export function ReleasesScreen() {
  return (
    <>
      <PageHeader
        title="Releases"
        description="Release health from SDK sessions: how many sessions ended without a crash."
      />

      <Card size="sm">
        <CardHeader>
          <CardTitle>Crash-free sessions · web-shop</CardTitle>
          <CardDescription>
            2.14.0 dropped to 97.8% after release; 3 new issues started in it.
          </CardDescription>
        </CardHeader>
        <CardContent>
          <ChartContainer config={config} className="h-56 w-full">
            <LineChart data={crashFreeSeries}>
              <CartesianGrid vertical={false} />
              <XAxis
                dataKey="day"
                tickLine={false}
                axisLine={false}
                fontSize={10}
              />
              <YAxis
                domain={[97, 100]}
                tickLine={false}
                axisLine={false}
                fontSize={10}
                width={32}
              />
              <ChartTooltip content={<ChartTooltipContent />} />
              <ChartLegend content={<ChartLegendContent />} />
              <Line
                dataKey="r2131"
                stroke="var(--color-r2131)"
                strokeWidth={2}
                dot={false}
                isAnimationActive={false}
              />
              <Line
                dataKey="r2140"
                stroke="var(--color-r2140)"
                strokeWidth={2}
                dot={false}
                isAnimationActive={false}
                connectNulls={false}
              />
            </LineChart>
          </ChartContainer>
        </CardContent>
      </Card>

      <div className="border">
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>Release</TableHead>
              <TableHead>Released</TableHead>
              <TableHead>Crash-free sessions</TableHead>
              <TableHead>Adoption</TableHead>
              <TableHead className="text-right">Sessions</TableHead>
              <TableHead className="text-right">New issues</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {releases.map((r) => (
              <TableRow key={r.version}>
                <TableCell className="font-medium">{r.version}</TableCell>
                <TableCell className="text-xs text-muted-foreground">
                  {r.date}
                </TableCell>
                <TableCell>
                  <Badge
                    variant={r.crashFree < 99 ? "destructive" : "secondary"}
                  >
                    {r.crashFree}%
                  </Badge>
                </TableCell>
                <TableCell className="w-48">
                  <div className="flex items-center gap-2">
                    <Progress value={r.adoption} className="flex-1" />
                    <span className="w-9 text-xs text-muted-foreground">
                      {r.adoption}%
                    </span>
                  </div>
                </TableCell>
                <TableCell className="text-right tabular-nums">
                  {r.sessions.toLocaleString()}
                </TableCell>
                <TableCell className="text-right tabular-nums">
                  {r.newIssues}
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      </div>
    </>
  )
}

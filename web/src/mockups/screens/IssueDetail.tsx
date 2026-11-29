import {
  BotIcon,
  CheckIcon,
  ClipboardCopyIcon,
  GitPullRequestIcon,
  ThumbsDownIcon,
  ThumbsUpIcon,
  HourglassIcon,
  ChevronDownIcon,
  ExternalLinkIcon,
  EyeOffIcon,
  LinkIcon,
  Trash2Icon,
  UserPlusIcon,
} from "lucide-react"
import { Bar, BarChart, XAxis } from "recharts"

import {
  Alert,
  AlertAction,
  AlertDescription,
  AlertTitle,
} from "@/components/ui/alert"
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
  ChartContainer,
  ChartTooltip,
  ChartTooltipContent,
  type ChartConfig,
} from "@/components/ui/chart"
import {
  CodeBlock,
  CodeBlockContent,
  CodeBlockCopyButton,
  CodeBlockActions,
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
import { AgentBadge, LevelBadge, StatusBadge, ViaBadge } from "../bits"
import { activity, breadcrumbs, issues, stackFrames, tags } from "../data"

const chartConfig = {
  events: { label: "Events", color: "var(--chart-3)" },
} satisfies ChartConfig

export function IssueDetailScreen({ id }: { id?: string }) {
  const issue = issues.find((i) => i.id === id) ?? issues[0]
  const rawJson = rawJsonFor(issue.release)
  const hourly = issue.trend.map((events, h) => ({ hour: `${h}:00`, events }))

  return (
    <>
      <Breadcrumb>
        <BreadcrumbList>
          <BreadcrumbItem>
            <BreadcrumbLink href="#/issues">Issues</BreadcrumbLink>
          </BreadcrumbItem>
          <BreadcrumbSeparator />
          <BreadcrumbItem>
            <BreadcrumbLink href="#/issues">{issue.project}</BreadcrumbLink>
          </BreadcrumbItem>
          <BreadcrumbSeparator />
          <BreadcrumbItem>
            <BreadcrumbPage>{issue.id}</BreadcrumbPage>
          </BreadcrumbItem>
        </BreadcrumbList>
      </Breadcrumb>

      <div className="flex flex-col gap-3">
        <div className="flex flex-wrap items-center gap-2">
          <LevelBadge level={issue.level} />
          <StatusBadge status={issue.status} />
          <Badge variant="outline">{issue.release}</Badge>
        </div>
        <h1 className="text-xl font-semibold">{issue.title}</h1>
        <p className="text-sm text-muted-foreground">{issue.culprit}</p>

        {issue.id === "WEB-SHOP-142" ? (
          <>
            <Alert>
              <HourglassIcon />
              <AlertTitle className="flex items-center gap-2">
                Claimed by claude-fixer <AgentBadge /> · 23 min left on lease
              </AlertTitle>
              <AlertDescription>
                Other agents will skip this issue until the lease ends or the
                agent releases it.
              </AlertDescription>
            </Alert>
            <Alert>
              <BotIcon />
              <AlertTitle className="flex items-center gap-2">
                claude-fixer <AgentBadge /> proposes: Resolve in next release
              </AlertTitle>
              <AlertDescription>
                Trust level: approval required. Nothing changes until a person
                approves.
              </AlertDescription>
              <AlertAction className="flex gap-2">
                <Button size="xs">
                  <CheckIcon /> Approve
                </Button>
                <Button size="xs" variant="outline">
                  Reject
                </Button>
              </AlertAction>
            </Alert>
          </>
        ) : null}

        <div className="flex flex-wrap gap-2">
          <ButtonGroup>
            <Button size="sm">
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
                <DropdownMenuItem>Resolve now</DropdownMenuItem>
                <DropdownMenuItem>Resolve in the next release</DropdownMenuItem>
                <DropdownMenuItem>Resolve in {issue.release}</DropdownMenuItem>
              </DropdownMenuContent>
            </DropdownMenu>
          </ButtonGroup>

          <DropdownMenu>
            <DropdownMenuTrigger
              render={<Button variant="outline" size="sm" />}
            >
              <EyeOffIcon /> Ignore <ChevronDownIcon />
            </DropdownMenuTrigger>
            <DropdownMenuContent align="start">
              <DropdownMenuGroup>
                <DropdownMenuLabel>Snooze until…</DropdownMenuLabel>
                <DropdownMenuItem>it happens 100 more times</DropdownMenuItem>
                <DropdownMenuItem>it affects 50 more users</DropdownMenuItem>
                <DropdownMenuItem>24 hours from now</DropdownMenuItem>
                <DropdownMenuItem>a week from now</DropdownMenuItem>
              </DropdownMenuGroup>
              <DropdownMenuSeparator />
              <DropdownMenuItem>Ignore forever</DropdownMenuItem>
            </DropdownMenuContent>
          </DropdownMenu>

          <Button variant="outline" size="sm">
            <UserPlusIcon /> Assign
          </Button>
          <Button variant="outline" size="sm">
            <ExternalLinkIcon /> Create GitHub issue
          </Button>
          <Button variant="outline" size="sm">
            <LinkIcon /> Copy link
          </Button>
          <Button
            variant="outline"
            size="sm"
            onClick={() =>
              void navigator.clipboard?.writeText(agentMarkdown(issue))
            }
          >
            <BotIcon /> Copy for agent
          </Button>
          <Button
            variant="outline"
            size="sm"
            onClick={() =>
              void navigator.clipboard?.writeText(agentMarkdown(issue))
            }
          >
            <ClipboardCopyIcon /> Copy as Markdown
          </Button>
          <Button variant="destructive" size="sm">
            <Trash2Icon /> Discard future events
          </Button>
        </div>
      </div>

      <div className="grid gap-4 md:grid-cols-4">
        {[
          ["Events", issue.events.toLocaleString()],
          ["Users affected", issue.users.toLocaleString()],
          ["First seen", issue.firstSeen],
          ["Last seen", issue.lastSeen],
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

      <Card size="sm">
        <CardHeader>
          <CardTitle>Events in the last 24 hours</CardTitle>
        </CardHeader>
        <CardContent>
          <ChartContainer config={chartConfig} className="h-32 w-full">
            <BarChart data={hourly}>
              <XAxis
                dataKey="hour"
                tickLine={false}
                axisLine={false}
                interval={3}
                fontSize={10}
              />
              <ChartTooltip content={<ChartTooltipContent />} />
              <Bar
                dataKey="events"
                fill="var(--color-events)"
                isAnimationActive={false}
              />
            </BarChart>
          </ChartContainer>
        </CardContent>
      </Card>

      <Tabs defaultValue="stack">
        <TabsList>
          <TabsTrigger value="stack">Stack trace</TabsTrigger>
          <TabsTrigger value="breadcrumbs">Breadcrumbs</TabsTrigger>
          <TabsTrigger value="tags">Tags</TabsTrigger>
          <TabsTrigger value="activity">Activity</TabsTrigger>
          <TabsTrigger value="json">Raw JSON</TabsTrigger>
        </TabsList>

        <TabsContent value="stack" className="flex flex-col gap-3 pt-3">
          <p className="text-xs text-muted-foreground">
            Symbolicated with the source map for debug ID 3f2a…c91e (uploaded by
            sentry-cli).
          </p>
          {stackFrames.map((f) => (
            <CodeBlock
              key={f.file + f.line}
              size="sm"
              className={f.inApp ? "" : "opacity-60"}
            >
              <CodeBlockHeader>
                <CodeBlockTitle>
                  {f.file} in <b>{f.fn}</b> at line {f.line}:{f.col}
                </CodeBlockTitle>
                <CodeBlockActions>
                  {f.inApp ? (
                    <Badge variant="secondary">in app</Badge>
                  ) : (
                    <Badge variant="outline">library</Badge>
                  )}
                  <CodeBlockCopyButton
                    value={f.context.map(([, c]) => c).join("\n")}
                  />
                </CodeBlockActions>
              </CodeBlockHeader>
              {f.context.length ? (
                <CodeBlockContent lineNumbers startLine={f.context[0][0]}>
                  {f.context.map(([n, code]) => (
                    <CodeBlockLine
                      key={n}
                      variant={n === f.line ? "highlighted" : "default"}
                    >
                      {code}
                    </CodeBlockLine>
                  ))}
                </CodeBlockContent>
              ) : null}
            </CodeBlock>
          ))}
        </TabsContent>

        <TabsContent value="breadcrumbs" className="pt-3">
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
                {breadcrumbs.map((b, i) => (
                  <TableRow key={i}>
                    <TableCell className="font-mono text-xs">
                      {b.time}
                    </TableCell>
                    <TableCell>
                      <Badge variant="outline">{b.category}</Badge>
                    </TableCell>
                    <TableCell className="font-mono text-xs">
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
        </TabsContent>

        <TabsContent value="tags" className="grid gap-4 pt-3 md:grid-cols-2">
          {tags.map((t) => (
            <Card key={t.key} size="sm">
              <CardHeader>
                <CardTitle>{t.key}</CardTitle>
              </CardHeader>
              <CardContent className="flex flex-col gap-2">
                {t.values.map(([v, pct]) => (
                  <div key={v} className="flex flex-col gap-1">
                    <div className="flex justify-between text-xs">
                      <span>{v}</span>
                      <span className="text-muted-foreground">{pct}%</span>
                    </div>
                    <Progress value={pct} />
                  </div>
                ))}
              </CardContent>
            </Card>
          ))}
        </TabsContent>

        <TabsContent value="activity" className="flex flex-col gap-4 pt-3">
          {issue.id === "WEB-SHOP-142" ? (
            <>
              <Card size="sm">
                <CardHeader>
                  <CardTitle className="flex flex-wrap items-center gap-2">
                    <BotIcon className="size-4" /> Agent note · claude-fixer
                    <AgentBadge />
                    <ViaBadge via="mcp" />
                    <Badge variant="outline">confidence 0.82</Badge>
                  </CardTitle>
                </CardHeader>
                <CardContent className="flex flex-col gap-3 text-sm">
                  <div>
                    <div className="text-xs font-medium text-muted-foreground">
                      Root cause
                    </div>
                    Cart items without a product (removed from the catalogue)
                    reach CartSummary, which reads item.product.price without a
                    guard.
                  </div>
                  <div>
                    <div className="text-xs font-medium text-muted-foreground">
                      Suggested fix
                    </div>
                    Skip items with no product when summing, and show a
                    &ldquo;no longer available&rdquo; row.
                  </div>
                  <div>
                    <div className="text-xs font-medium text-muted-foreground">
                      Files touched
                    </div>
                    <div className="mt-1 flex flex-wrap gap-1">
                      <Badge variant="outline" className="font-mono">
                        src/cart/CartSummary.tsx
                      </Badge>
                      <Badge variant="outline" className="font-mono">
                        src/cart/useCart.ts
                      </Badge>
                    </div>
                  </div>
                  <div className="flex flex-wrap items-center gap-2">
                    <GitPullRequestIcon className="size-4" />
                    <a
                      href="https://github.com/example/web-shop/pull/381"
                      className="underline"
                    >
                      github.com/example/web-shop/pull/381
                    </a>
                    <Badge variant="secondary">fix proposed</Badge>
                  </div>
                  <div className="flex items-center gap-2">
                    <span className="text-xs text-muted-foreground">
                      Was this note useful?
                    </span>
                    <Button
                      variant="outline"
                      size="icon-sm"
                      aria-label="Useful"
                    >
                      <ThumbsUpIcon />
                    </Button>
                    <Button
                      variant="outline"
                      size="icon-sm"
                      aria-label="Not useful"
                    >
                      <ThumbsDownIcon />
                    </Button>
                  </div>
                </CardContent>
              </Card>
              {[
                [
                  "claude-fixer",
                  "proposed to resolve in next release",
                  "23 min ago",
                ],
                [
                  "claude-fixer",
                  "linked pull request #381 (fix proposed)",
                  "25 min ago",
                ],
                [
                  "claude-fixer",
                  "claimed this issue (30 min lease)",
                  "27 min ago",
                ],
                [
                  "claude-triage",
                  "commented: “Regression of WEB-SHOP-101, same code path.”",
                  "1 hour ago",
                ],
              ].map(([who, what, when]) => (
                <div key={what} className="flex items-start gap-3">
                  <div className="flex size-7 shrink-0 items-center justify-center bg-secondary">
                    <BotIcon className="size-4" />
                  </div>
                  <div className="text-sm">
                    <span className="flex flex-wrap items-center gap-2">
                      <span className="font-medium">{who}</span>
                      <AgentBadge />
                      <ViaBadge via="mcp" />
                    </span>
                    {what}
                    <div className="text-xs text-muted-foreground">{when}</div>
                  </div>
                </div>
              ))}
            </>
          ) : null}
          {activity.map((a, i) => (
            <div key={i} className="flex items-start gap-3">
              <Avatar className="size-7">
                <AvatarFallback className="text-[10px]">
                  {a.who === "Telltale" ? "TT" : a.who}
                </AvatarFallback>
              </Avatar>
              <div className="text-sm">
                <span className="font-medium">{a.who}</span> {a.what}
                <div className="text-xs text-muted-foreground">{a.when}</div>
              </div>
            </div>
          ))}
          <div className="flex flex-col gap-2">
            <Textarea placeholder="Add a comment… (Markdown supported)" />
            <div>
              <Button size="sm">Comment</Button>
            </div>
          </div>
        </TabsContent>

        <TabsContent value="json" className="pt-3">
          <CodeBlock size="sm">
            <CodeBlockHeader>
              <CodeBlockTitle>event 9c41e2…</CodeBlockTitle>
              <CodeBlockActions>
                <CodeBlockCopyButton value={rawJson} />
              </CodeBlockActions>
            </CodeBlockHeader>
            <CodeBlockContent lineNumbers>{rawJson}</CodeBlockContent>
          </CodeBlock>
        </TabsContent>
      </Tabs>
    </>
  )
}

const rawJsonFor = (release: string) =>
  JSON.stringify(
    {
      event_id: "9c41e2b07d5f4f2a8a0c1e6d3b2f7a10",
      platform: "javascript",
      release,
      environment: "production",
      exception: {
        values: [
          {
            type: "TypeError",
            value: "Cannot read properties of undefined (reading 'price')",
          },
        ],
      },
      contexts: {
        browser: { name: "Chrome", version: "131" },
        os: { name: "Windows" },
      },
      user: { id: "u_4821" },
    },
    null,
    2
  )

const agentMarkdown = (i: (typeof issues)[number]) =>
  `# ${i.id}: ${i.title}

- Project: ${i.project}
- Status: ${i.status} · Level: ${i.level}
- Release: ${i.release}
- Events: ${i.events} · Users: ${i.users}
- Culprit: ${i.culprit}

## Stack (in app)
${stackFrames
  .filter((f) => f.inApp)
  .map((f) => `- ${f.file}:${f.line} in ${f.fn}`)
  .join("\n")}
`

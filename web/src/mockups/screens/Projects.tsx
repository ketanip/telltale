import { KeyRoundIcon, PlusIcon, RotateCcwIcon, ZapIcon } from "lucide-react"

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
  Field,
  FieldContent,
  FieldDescription,
  FieldGroup,
  FieldLabel,
} from "@/components/ui/field"
import {
  InputGroup,
  InputGroupAddon,
  InputGroupButton,
  InputGroupInput,
} from "@/components/ui/input-group"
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
import { PageHeader } from "../bits"
import { projects } from "../data"

const dsn = "https://5f1c0d…a9e2@telltale.example.com/2"

const snippets = {
  "JavaScript (browser)": `import * as Sentry from "@sentry/browser"

Sentry.init({
  dsn: "${dsn}",
  release: "web-shop@2.14.0",
  environment: "production",
})`,
  "Node.js": `const Sentry = require("@sentry/node")

Sentry.init({ dsn: "${dsn}", environment: "production" })`,
  Python: `import sentry_sdk

sentry_sdk.init(dsn="${dsn}", environment="production")`,
}

const filters = [
  [
    "Browser extensions",
    "Errors thrown by extension scripts (chrome-extension://, moz-extension://)",
    true,
  ],
  ["Localhost", "Events from localhost / 127.0.0.1", true],
  ["Web crawlers", "Known bots by user agent", true],
  ["Legacy browsers", "IE 11 and browsers older than 3 years", false],
  ["Message patterns", "e.g. ResizeObserver loop*, Script error.", true],
] as const

export function ProjectsScreen() {
  return (
    <>
      <PageHeader
        title="Projects & DSN"
        description="Point an existing Sentry® SDK at Telltale by changing only the DSN."
      >
        <Button size="sm">
          <PlusIcon /> New project
        </Button>
      </PageHeader>

      <div className="border">
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>Project</TableHead>
              <TableHead>Platform</TableHead>
              <TableHead className="text-right">Open issues</TableHead>
              <TableHead className="text-right">Events (24 h)</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {projects.map((p) => (
              <TableRow key={p.slug}>
                <TableCell className="font-medium">{p.slug}</TableCell>
                <TableCell>
                  <Badge variant="outline">{p.platform}</Badge>
                </TableCell>
                <TableCell className="text-right tabular-nums">
                  {p.issues}
                </TableCell>
                <TableCell className="text-right tabular-nums">
                  {p.events24h.toLocaleString()}
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      </div>

      <div className="grid gap-6 lg:grid-cols-2">
        <Card size="sm">
          <CardHeader>
            <CardTitle>web-shop · client keys</CardTitle>
            <CardDescription>
              Rotate a key without downtime: add a new one, deploy, then turn
              off the old one.
            </CardDescription>
          </CardHeader>
          <CardContent className="flex flex-col gap-4">
            <InputGroup>
              <InputGroupAddon>
                <KeyRoundIcon />
              </InputGroupAddon>
              <InputGroupInput
                readOnly
                value={dsn}
                className="font-mono text-xs"
              />
              <InputGroupAddon align="inline-end">
                <InputGroupButton size="xs">Copy</InputGroupButton>
              </InputGroupAddon>
            </InputGroup>
            <div className="flex flex-wrap gap-2">
              <Badge variant="secondary">rate limit: 500 events/min</Badge>
              <Badge variant="secondary">daily cap: 200,000</Badge>
              <Button variant="outline" size="xs">
                <RotateCcwIcon /> Rotate
              </Button>
              <Button variant="outline" size="xs">
                <ZapIcon /> Send a test error
              </Button>
            </div>
            <Tabs defaultValue="JavaScript (browser)">
              <TabsList>
                {Object.keys(snippets).map((k) => (
                  <TabsTrigger key={k} value={k}>
                    {k}
                  </TabsTrigger>
                ))}
              </TabsList>
              {Object.entries(snippets).map(([k, code]) => (
                <TabsContent key={k} value={k} className="pt-2">
                  <CodeBlock size="sm">
                    <CodeBlockHeader>
                      <CodeBlockTitle>Setup</CodeBlockTitle>
                      <CodeBlockActions>
                        <CodeBlockCopyButton value={code} />
                      </CodeBlockActions>
                    </CodeBlockHeader>
                    <CodeBlockContent>{code}</CodeBlockContent>
                  </CodeBlock>
                </TabsContent>
              ))}
            </Tabs>
          </CardContent>
        </Card>

        <Card size="sm">
          <CardHeader>
            <CardTitle>web-shop · inbound filters</CardTitle>
            <CardDescription>
              Dropped before storage. 18,402 events filtered in the last 7 days.
            </CardDescription>
          </CardHeader>
          <CardContent>
            <FieldGroup>
              {filters.map(([title, desc, on]) => (
                <Field key={title} orientation="horizontal">
                  <FieldContent>
                    <FieldLabel>{title}</FieldLabel>
                    <FieldDescription>{desc}</FieldDescription>
                  </FieldContent>
                  <Switch defaultChecked={on} aria-label={title} />
                </Field>
              ))}
            </FieldGroup>
          </CardContent>
        </Card>
      </div>
    </>
  )
}

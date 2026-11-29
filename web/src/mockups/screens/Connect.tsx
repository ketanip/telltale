import {
  BotIcon,
  CopyIcon,
  ExternalLinkIcon,
  FileTextIcon,
  SparklesIcon,
} from "lucide-react"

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
  InputGroup,
  InputGroupAddon,
  InputGroupButton,
  InputGroupInput,
} from "@/components/ui/input-group"
import {
  Item,
  ItemActions,
  ItemContent,
  ItemDescription,
  ItemGroup,
  ItemTitle,
} from "@/components/ui/item"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { PageHeader } from "../bits"

const mcpUrl = "https://telltale.example.com/mcp"

const claudeCode = `claude mcp add --transport http telltale ${mcpUrl} \\
  --header "Authorization: Bearer tt_agent_…"`

const cursor = JSON.stringify(
  {
    mcpServers: {
      telltale: {
        url: mcpUrl,
        headers: { Authorization: "Bearer tt_agent_…" },
      },
    },
  },
  null,
  2
)

const restish = `restish api connect telltale https://telltale.example.com
restish telltale list-issues --query "is:unresolved"`

const prompts = [
  {
    name: "triage-new-issues",
    text: "Triage new issues",
    desc: "Look at issues first seen in the last 24 hours, group duplicates, add a note with the likely cause and priority.",
  },
  {
    name: "investigate-issue",
    text: "Investigate an issue",
    desc: "Read one issue (stack trace, breadcrumbs, tags), find the root cause and propose a fix with a confidence score.",
  },
  {
    name: "weekly-summary",
    text: "Weekly summary",
    desc: "Summarise the week: new, regressed and resolved issues, top releases by errors.",
  },
]

const ready = [
  "Triage the newest unresolved issues in web-shop. For each one add a note with root cause and confidence. Do not change status.",
  "Investigate WEB-SHOP-142. Claim it, find the cause in the repo, and propose resolve in the next release with a link to your PR.",
  "Write this week's summary for the team: what broke, what regressed, what got fixed.",
]

function Snippet({ title, value }: { title: string; value: string }) {
  return (
    <CodeBlock size="sm">
      <CodeBlockHeader>
        <CodeBlockTitle>{title}</CodeBlockTitle>
        <CodeBlockActions>
          <CodeBlockCopyButton value={value} />
        </CodeBlockActions>
      </CodeBlockHeader>
      <CodeBlockContent>{value}</CodeBlockContent>
    </CodeBlock>
  )
}

export function ConnectScreen() {
  return (
    <>
      <PageHeader
        title="Connect an agent"
        description="Give an AI agent access over MCP or the API. Create an agent token first, then paste it where it says tt_agent_…"
      >
        <Button variant="outline" size="sm" render={<a href="#/tokens" />}>
          <BotIcon /> Agent tokens
        </Button>
      </PageHeader>

      <Card size="sm">
        <CardHeader>
          <CardTitle>Remote MCP server</CardTitle>
          <CardDescription>
            Streamable HTTP. Authenticated with an agent token.
          </CardDescription>
        </CardHeader>
        <CardContent className="flex flex-col gap-3">
          <InputGroup className="max-w-xl">
            <InputGroupInput readOnly value={mcpUrl} className="font-mono" />
            <InputGroupAddon align="inline-end">
              <InputGroupButton aria-label="Copy URL">
                <CopyIcon />
              </InputGroupButton>
            </InputGroupAddon>
          </InputGroup>
          <div className="flex items-center gap-2 text-xs text-muted-foreground">
            <FileTextIcon className="size-3.5" />
            Machine-readable overview for agents:
            <a
              href="https://telltale.example.com/llms.txt"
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
          <Snippet title="Terminal" value={claudeCode} />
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
            <CardTitle>MCP prompts</CardTitle>
            <CardDescription>
              Built into the server; most clients list them as slash commands.
            </CardDescription>
          </CardHeader>
          <CardContent>
            <ItemGroup>
              {prompts.map((p) => (
                <Item key={p.name} variant="outline" size="sm">
                  <ItemContent>
                    <ItemTitle>
                      <Badge variant="secondary" className="font-mono">
                        {p.name}
                      </Badge>
                      {p.text}
                    </ItemTitle>
                    <ItemDescription>{p.desc}</ItemDescription>
                  </ItemContent>
                </Item>
              ))}
            </ItemGroup>
          </CardContent>
        </Card>

        <Card size="sm">
          <CardHeader>
            <CardTitle className="flex items-center gap-2">
              <SparklesIcon className="size-4" /> Ready-made prompts
            </CardTitle>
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
                    <Button variant="outline" size="xs">
                      <CopyIcon /> Copy
                    </Button>
                  </ItemActions>
                </Item>
              ))}
            </ItemGroup>
          </CardContent>
        </Card>
      </div>
    </>
  )
}

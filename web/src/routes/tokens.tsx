import * as React from "react"
import { useMutation, useQuery } from "@tanstack/react-query"
import { BotIcon, KeyRoundIcon, PlusIcon, ShieldAlertIcon } from "lucide-react"

import type { CreatedToken, Token } from "@/api"
import {
  createTokenMutation,
  listAgentBudgetsOptions,
  listTokensOptions,
  revokeTokenMutation,
} from "@/api/@tanstack/react-query.gen"
import {
  ago,
  Confirm,
  EmptyNote,
  ListSkeleton,
  ok,
  ShownOnce,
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
import { Checkbox } from "@/components/ui/checkbox"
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
  FieldTitle,
} from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { Progress } from "@/components/ui/progress"
import { RadioGroup, RadioGroupItem } from "@/components/ui/radio-group"
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs"

export const scopes: [string, string][] = [
  ["projects:read", "See projects, keys and settings"],
  ["projects:write", "Change projects"],
  ["issues:read", "Search and read issues"],
  ["issues:write", "Resolve, ignore, snooze, assign"],
  ["events:read", "Read events and stack traces"],
  ["comments:write", "Add comments"],
  ["notes:write", "Add agent notes"],
  ["releases:write", "Create releases and deploys"],
  ["sourcemaps:write", "Upload source maps"],
  ["monitors:read", "See monitors"],
  ["monitors:write", "Change monitors"],
  ["alerts:read", "See alert rules"],
  ["alerts:write", "Change alert rules"],
  ["members:read", "List members"],
  ["org:read", "Read organisation settings"],
  ["activity:read", "Read the activity log"],
  ["admin", "Everything (API tokens only)"],
]

const levels = [
  {
    value: "read_only",
    title: "Read-only",
    text: "Can read issues, events and releases. Cannot change anything.",
  },
  {
    value: "approval",
    title: "Approval required (default)",
    text: "State changes (resolve, ignore, assign) become proposals that a person approves or rejects. Comments and notes go through.",
  },
  {
    value: "full",
    title: "Full access",
    text: "Changes apply immediately. Still marked as agent in every log. For agents you fully trust.",
  },
] as const

export function TrustBadge({ trust }: { trust?: string }) {
  if (!trust) return null
  return (
    <Badge
      variant={
        trust === "full"
          ? "destructive"
          : trust === "approval"
            ? "secondary"
            : "outline"
      }
    >
      {trust.replace("_", " ")}
    </Badge>
  )
}

function NewTokenDialog({
  kind,
  onClose,
}: {
  kind: "api" | "agent"
  onClose: () => void
}) {
  const refresh = useRefresh()
  const agent = kind === "agent"
  const [name, setName] = React.useState("")
  const [trust, setTrust] = React.useState<"read_only" | "approval" | "full">(
    "approval"
  )
  const [picked, setPicked] = React.useState<string[]>(
    agent
      ? ["issues:read", "events:read", "projects:read", "comments:write"]
      : ["issues:read"]
  )
  const [budget, setBudget] = React.useState("200")
  const [rate, setRate] = React.useState(agent ? "120" : "")
  const [expires, setExpires] = React.useState("")
  const [created, setCreated] = React.useState<CreatedToken | null>(null)
  const m = useMutation({
    ...createTokenMutation(),
    onSuccess: (r) => {
      setCreated(r)
      refresh()
    },
  })
  const available = scopes.filter(([s]) => !(agent && s === "admin"))
  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="max-h-[90vh] overflow-y-auto sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>
            {created
              ? "Token created"
              : agent
                ? "New agent token"
                : "New API token"}
          </DialogTitle>
          <DialogDescription>
            {agent
              ? "The token (tt_agent_…) is shown once. Agents can never discard or delete issues, whatever the trust level."
              : "The token (tt_api_…) is shown once. It acts as you, limited to the scopes you pick."}
          </DialogDescription>
        </DialogHeader>
        {created ? (
          <ShownOnce
            title={created.token.name}
            value={created.secret}
            note="Copy it now. It cannot be shown again."
          />
        ) : (
          <FieldGroup>
            <Field>
              <FieldLabel htmlFor="tk-name">
                {agent ? "Agent name" : "Name"}
              </FieldLabel>
              <Input
                id="tk-name"
                value={name}
                onChange={(e) => setName(e.target.value)}
                placeholder={agent ? "claude-triage" : "ci-release"}
              />
              <FieldDescription>
                Shown in the activity log{agent ? " and on issues" : ""}.
              </FieldDescription>
            </Field>
            {agent ? (
              <Field>
                <FieldLabel>Trust level</FieldLabel>
                <RadioGroup
                  value={trust}
                  onValueChange={(v) => setTrust(v as typeof trust)}
                  className="gap-2"
                >
                  {levels.map((l) => (
                    <FieldLabel key={l.value} htmlFor={`trust-${l.value}`}>
                      <Field orientation="horizontal" className="border p-2.5">
                        <RadioGroupItem
                          id={`trust-${l.value}`}
                          value={l.value}
                        />
                        <FieldContent>
                          <FieldTitle>{l.title}</FieldTitle>
                          <FieldDescription>{l.text}</FieldDescription>
                        </FieldContent>
                      </Field>
                    </FieldLabel>
                  ))}
                </RadioGroup>
              </Field>
            ) : null}
            <Field>
              <FieldLabel>Scopes</FieldLabel>
              <div className="grid gap-1.5 sm:grid-cols-2">
                {available.map(([s, d]) => (
                  <label
                    key={s}
                    htmlFor={`sc-${s}`}
                    className="flex items-start gap-2 text-sm"
                  >
                    <Checkbox
                      id={`sc-${s}`}
                      checked={picked.includes(s)}
                      onCheckedChange={(v) =>
                        setPicked(
                          v ? [...picked, s] : picked.filter((x) => x !== s)
                        )
                      }
                    />
                    <span>
                      <span className="font-mono text-xs">{s}</span>
                      <span className="block text-xs text-muted-foreground">
                        {d}
                      </span>
                    </span>
                  </label>
                ))}
              </div>
            </Field>
            <div className="grid grid-cols-3 gap-3">
              {agent ? (
                <Field>
                  <FieldLabel htmlFor="tk-budget">
                    Daily action budget
                  </FieldLabel>
                  <Input
                    id="tk-budget"
                    value={budget}
                    onChange={(e) => setBudget(e.target.value)}
                  />
                </Field>
              ) : null}
              <Field>
                <FieldLabel htmlFor="tk-rate">Rate limit (req/min)</FieldLabel>
                <Input
                  id="tk-rate"
                  value={rate}
                  onChange={(e) => setRate(e.target.value)}
                  placeholder="default"
                />
              </Field>
              <Field>
                <FieldLabel htmlFor="tk-exp">Expires</FieldLabel>
                <Input
                  id="tk-exp"
                  type="date"
                  value={expires}
                  onChange={(e) => setExpires(e.target.value)}
                />
              </Field>
            </div>
          </FieldGroup>
        )}
        <DialogFooter>
          {created ? (
            <Button onClick={onClose}>Done</Button>
          ) : (
            <>
              <Button variant="outline" onClick={onClose}>
                Cancel
              </Button>
              <Button
                disabled={!name || picked.length === 0 || m.isPending}
                onClick={() =>
                  m.mutate({
                    body: {
                      kind,
                      name,
                      scopes: picked,
                      trust_level: agent ? trust : undefined,
                      daily_action_budget:
                        agent && budget ? Number(budget) : undefined,
                      rate_limit_per_minute: rate ? Number(rate) : undefined,
                      expires_at: expires
                        ? new Date(`${expires}T23:59:59`).toISOString()
                        : undefined,
                    },
                  })
                }
              >
                Create token
              </Button>
            </>
          )}
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

export function TokensPage() {
  const refresh = useRefresh()
  const [tab, setTab] = React.useState("agent")
  const [creating, setCreating] = React.useState<"api" | "agent" | null>(null)
  const [revoking, setRevoking] = React.useState<Token | null>(null)
  const list = useQuery(listTokensOptions())
  const budgets = useQuery({
    ...listAgentBudgetsOptions(),
    meta: { silent: true },
  })
  const revoke = useMutation({
    ...revokeTokenMutation(),
    onSuccess: () => {
      ok("Token revoked")
      refresh()
    },
  })
  const all = (list.data?.tokens ?? []).filter((t) => !t.revoked_at)
  const api = all.filter((t) => t.kind === "api")
  const agents = all.filter((t) => t.kind === "agent")
  const budgetOf = (id: number) =>
    budgets.data?.agents?.find((a) => a.token_id === id)
  return (
    <>
      <PageHeader
        title="Tokens"
        description="API tokens are for scripts and CI. Agent tokens are for AI agents and are tracked, limited and logged separately."
      />
      <Tabs value={tab} onValueChange={(v) => setTab(String(v))}>
        <TabsList>
          <TabsTrigger value="api">
            <KeyRoundIcon /> API tokens
          </TabsTrigger>
          <TabsTrigger value="agent">
            <BotIcon /> Agent tokens
          </TabsTrigger>
        </TabsList>

        <TabsContent value="api" className="pt-3">
          <Card size="sm">
            <CardHeader className="flex flex-row items-center justify-between">
              <div>
                <CardTitle>API tokens</CardTitle>
                <CardDescription>
                  Prefix tt_api_. Used by Restish, CI (sentry-cli) and scripts.
                  Scoped and revocable.
                </CardDescription>
              </div>
              <Button size="sm" onClick={() => setCreating("api")}>
                <PlusIcon /> New API token
              </Button>
            </CardHeader>
            <CardContent>
              {list.isLoading ? (
                <ListSkeleton rows={2} />
              ) : api.length === 0 ? (
                <EmptyNote title="No API tokens" />
              ) : (
                <Table>
                  <TableHeader>
                    <TableRow>
                      <TableHead>Name</TableHead>
                      <TableHead>Token</TableHead>
                      <TableHead>Scopes</TableHead>
                      <TableHead>Last used</TableHead>
                      <TableHead>Expires</TableHead>
                      <TableHead>Created by</TableHead>
                      <TableHead />
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {api.map((t) => (
                      <TableRow key={t.id}>
                        <TableCell className="font-medium">
                          <KeyRoundIcon className="mr-1 inline size-3.5" />
                          {t.name}
                        </TableCell>
                        <TableCell className="font-mono text-xs">
                          {t.prefix}…
                        </TableCell>
                        <TableCell>
                          <div className="flex max-w-64 flex-wrap gap-1">
                            {(t.scopes ?? []).map((s) => (
                              <Badge key={s} variant="outline">
                                {s}
                              </Badge>
                            ))}
                          </div>
                        </TableCell>
                        <TableCell className="text-xs text-muted-foreground">
                          {ago(t.last_used_at)}
                        </TableCell>
                        <TableCell className="text-xs text-muted-foreground">
                          {t.expires_at ? when(t.expires_at) : "never"}
                        </TableCell>
                        <TableCell>{t.created_by_name}</TableCell>
                        <TableCell className="text-right">
                          <Button
                            variant="ghost"
                            size="xs"
                            onClick={() => setRevoking(t)}
                          >
                            Revoke
                          </Button>
                        </TableCell>
                      </TableRow>
                    ))}
                  </TableBody>
                </Table>
              )}
            </CardContent>
          </Card>
        </TabsContent>

        <TabsContent value="agent" className="pt-3">
          <Card size="sm">
            <CardHeader className="flex flex-row items-center justify-between">
              <div>
                <CardTitle className="flex items-center gap-2">
                  <BotIcon className="size-4" /> Agent tokens
                </CardTitle>
                <CardDescription>
                  Prefix tt_agent_. Every action by an agent is logged as
                  &ldquo;agent&rdquo; with this token&apos;s name. Agents can
                  never discard or delete.
                </CardDescription>
              </div>
              <Button size="sm" onClick={() => setCreating("agent")}>
                <PlusIcon /> New agent token
              </Button>
            </CardHeader>
            <CardContent>
              {list.isLoading ? (
                <ListSkeleton rows={2} />
              ) : agents.length === 0 ? (
                <EmptyNote title="No agent tokens" />
              ) : (
                <Table>
                  <TableHeader>
                    <TableRow>
                      <TableHead>Agent</TableHead>
                      <TableHead>Trust level</TableHead>
                      <TableHead>Scopes</TableHead>
                      <TableHead>Today&apos;s budget</TableHead>
                      <TableHead>Rate limit</TableHead>
                      <TableHead>Last used</TableHead>
                      <TableHead>Created by</TableHead>
                      <TableHead />
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {agents.map((t) => {
                      const b = budgetOf(t.id)
                      const budget =
                        b?.daily_budget ?? t.daily_action_budget ?? 0
                      return (
                        <TableRow key={t.id}>
                          <TableCell>
                            <div className="flex items-center gap-1 font-medium">
                              <BotIcon className="size-3.5" /> {t.name}
                            </div>
                            <div className="font-mono text-xs text-muted-foreground">
                              {t.prefix}…
                            </div>
                          </TableCell>
                          <TableCell>
                            <TrustBadge trust={t.trust_level} />
                          </TableCell>
                          <TableCell>
                            <div className="flex max-w-48 flex-wrap gap-1">
                              {(t.scopes ?? []).map((s) => (
                                <Badge key={s} variant="outline">
                                  {s}
                                </Badge>
                              ))}
                            </div>
                          </TableCell>
                          <TableCell className="min-w-36">
                            <div className="mb-1 text-xs tabular-nums">
                              {b?.used_today ?? 0}/{budget} actions
                            </div>
                            <Progress
                              value={
                                budget
                                  ? ((b?.used_today ?? 0) / budget) * 100
                                  : 0
                              }
                            />
                          </TableCell>
                          <TableCell className="text-xs">
                            {t.rate_limit_per_minute}/min
                          </TableCell>
                          <TableCell className="text-xs text-muted-foreground">
                            {ago(t.last_used_at)}
                          </TableCell>
                          <TableCell>{t.created_by_name}</TableCell>
                          <TableCell className="text-right">
                            <Button
                              variant="ghost"
                              size="xs"
                              onClick={() => setRevoking(t)}
                            >
                              Revoke
                            </Button>
                          </TableCell>
                        </TableRow>
                      )
                    })}
                  </TableBody>
                </Table>
              )}
              <p className="mt-3 flex items-center gap-1 text-xs text-muted-foreground">
                <ShieldAlertIcon className="size-3.5" /> Full access agents
                still appear as agent everywhere.
              </p>
            </CardContent>
          </Card>
        </TabsContent>
      </Tabs>
      {creating ? (
        <NewTokenDialog kind={creating} onClose={() => setCreating(null)} />
      ) : null}
      <Confirm
        open={revoking !== null}
        onOpenChange={(o) => !o && setRevoking(null)}
        title={`Revoke "${revoking?.name}"?`}
        description="Anything using this token stops working at once. This cannot be undone."
        destructive
        confirmLabel="Revoke"
        onConfirm={() =>
          revoking && revoke.mutate({ path: { token_id: revoking.id } })
        }
      />
    </>
  )
}

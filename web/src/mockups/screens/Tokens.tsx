import * as React from "react"
import { BotIcon, KeyRoundIcon, PlusIcon, ShieldAlertIcon } from "lucide-react"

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
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  DialogTrigger,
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
import { PageHeader, TrustBadge } from "../bits"
import { ReauthButton } from "../Reauth"
import { agentTokens, apiTokens } from "../data"

const levels = [
  {
    value: "read-only",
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
]

function NewAgentTokenDialog() {
  const [level, setLevel] = React.useState("approval")
  return (
    <Dialog>
      <DialogTrigger render={<Button size="sm" />}>
        <PlusIcon /> New agent token
      </DialogTrigger>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>New agent token</DialogTitle>
          <DialogDescription>
            The token (tt_agent_…) is shown once. Agents can never discard or
            delete issues, whatever the trust level.
          </DialogDescription>
        </DialogHeader>
        <FieldGroup>
          <Field>
            <FieldLabel htmlFor="agent-name">Agent name</FieldLabel>
            <Input id="agent-name" defaultValue="claude-fixer" />
            <FieldDescription>
              Shown in the activity log and on issues.
            </FieldDescription>
          </Field>
          <Field>
            <FieldLabel>Trust level</FieldLabel>
            <RadioGroup
              value={level}
              onValueChange={(v) => setLevel(String(v))}
              className="gap-2"
            >
              {levels.map((l) => (
                <FieldLabel key={l.value} htmlFor={`trust-${l.value}`}>
                  <Field orientation="horizontal" className="border p-2.5">
                    <RadioGroupItem id={`trust-${l.value}`} value={l.value} />
                    <FieldContent>
                      <FieldTitle>{l.title}</FieldTitle>
                      <FieldDescription>{l.text}</FieldDescription>
                    </FieldContent>
                  </Field>
                </FieldLabel>
              ))}
            </RadioGroup>
          </Field>
          <div className="grid grid-cols-2 gap-3">
            <Field>
              <FieldLabel htmlFor="agent-budget">
                Daily action budget
              </FieldLabel>
              <Input id="agent-budget" defaultValue="500" />
            </Field>
            <Field>
              <FieldLabel htmlFor="agent-rate">Rate limit (req/min)</FieldLabel>
              <Input id="agent-rate" defaultValue="60" />
            </Field>
          </div>
        </FieldGroup>
        <DialogFooter>
          <Button variant="outline">Cancel</Button>
          <Button>Create token</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

export function TokensScreen() {
  return (
    <>
      <PageHeader
        title="Tokens"
        description="API tokens are for scripts and CI. Agent tokens are for AI agents and are tracked, limited and logged separately."
      />
      <Tabs defaultValue="agent">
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
              <Button size="sm">
                <PlusIcon /> New API token
              </Button>
            </CardHeader>
            <CardContent>
              <Table>
                <TableHeader>
                  <TableRow>
                    <TableHead>Name</TableHead>
                    <TableHead>Token</TableHead>
                    <TableHead>Scopes</TableHead>
                    <TableHead>Last used</TableHead>
                    <TableHead>Created by</TableHead>
                    <TableHead />
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {apiTokens.map((t) => (
                    <TableRow key={t.name}>
                      <TableCell className="font-medium">
                        <KeyRoundIcon className="mr-1 inline size-3.5" />
                        {t.name}
                      </TableCell>
                      <TableCell className="font-mono text-xs">
                        {t.prefix}
                      </TableCell>
                      <TableCell>
                        <div className="flex flex-wrap gap-1">
                          {t.scopes.map((s) => (
                            <Badge key={s} variant="outline">
                              {s}
                            </Badge>
                          ))}
                        </div>
                      </TableCell>
                      <TableCell className="text-xs text-muted-foreground">
                        {t.used}
                      </TableCell>
                      <TableCell>{t.by}</TableCell>
                      <TableCell className="text-right">
                        <ReauthButton
                          variant="ghost"
                          size="xs"
                          action="revoke this token"
                        >
                          Revoke
                        </ReauthButton>
                      </TableCell>
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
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
              <NewAgentTokenDialog />
            </CardHeader>
            <CardContent>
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
                  {agentTokens.map((t) => (
                    <TableRow key={t.name}>
                      <TableCell>
                        <div className="flex items-center gap-1 font-medium">
                          <BotIcon className="size-3.5" /> {t.name}
                        </div>
                        <div className="font-mono text-xs text-muted-foreground">
                          {t.prefix}
                        </div>
                      </TableCell>
                      <TableCell>
                        <TrustBadge trust={t.trust} />
                      </TableCell>
                      <TableCell>
                        <div className="flex max-w-48 flex-wrap gap-1">
                          {t.scopes.map((s) => (
                            <Badge key={s} variant="outline">
                              {s}
                            </Badge>
                          ))}
                        </div>
                      </TableCell>
                      <TableCell className="min-w-36">
                        <div className="mb-1 text-xs tabular-nums">
                          {t.used}/{t.budget} actions
                        </div>
                        <Progress value={(t.used / t.budget) * 100} />
                      </TableCell>
                      <TableCell className="text-xs">{t.rate}</TableCell>
                      <TableCell className="text-xs text-muted-foreground">
                        {t.lastUsed}
                      </TableCell>
                      <TableCell>{t.by}</TableCell>
                      <TableCell className="text-right">
                        <ReauthButton
                          variant="ghost"
                          size="xs"
                          action="revoke this token"
                        >
                          Revoke
                        </ReauthButton>
                      </TableCell>
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
              <p className="mt-3 flex items-center gap-1 text-xs text-muted-foreground">
                <ShieldAlertIcon className="size-3.5" /> Full access agents
                still appear as agent everywhere (D18).
              </p>
            </CardContent>
          </Card>
        </TabsContent>
      </Tabs>
    </>
  )
}

import * as React from "react"
import { useMutation, useQuery } from "@tanstack/react-query"
import { CheckIcon, DownloadIcon, Trash2Icon } from "lucide-react"

import type {
  DataMode,
  EffectiveSettings,
  EraseResult,
  ModeDefaults,
} from "@/api"
import {
  eraseEndUserMutation,
  exportEndUserMutation,
  getDataModeOptions,
} from "@/api/@tanstack/react-query.gen"
import { Confirm, fail, ListSkeleton, ok } from "@/components/app/bits"
import { PageHeader } from "@/components/app/page-header"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/components/ui/card"
import { Field, FieldDescription, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table"
import { useIsAdmin } from "@/lib/auth"

type ModeId = ModeDefaults["mode"]
type RowKey =
  | "scrubbing"
  | "ruleSets"
  | "ip"
  | "fields"
  | "backups"
  | "twofa"
  | "idle"
  | "session"
  | "password"
  | "retention"
  | "vars"

const taglines: Record<ModeId, string> = {
  none: "Store everything (default)",
  gdpr: "Personal data of EU residents",
  hipaa: "Health information",
  strict: "Tightest settings",
}

const rows: { key: RowKey; label: string; path: string }[] = [
  { key: "scrubbing", label: "Scrubbing", path: "privacy.scrubbing.enabled" },
  { key: "ruleSets", label: "Rule sets", path: "privacy.scrubbing.rule_sets" },
  { key: "ip", label: "IP handling", path: "privacy.scrubbing.ip" },
  { key: "fields", label: "Fields removed", path: "privacy.remove_fields" },
  { key: "backups", label: "Encrypted backups", path: "backup.encryption" },
  { key: "twofa", label: "2FA for everyone", path: "auth.require_2fa" },
  { key: "idle", label: "Idle sign-out", path: "auth.idle_timeout" },
  { key: "session", label: "Session lifetime", path: "auth.session_lifetime" },
  {
    key: "password",
    label: "Min password length",
    path: "auth.min_password_length",
  },
  {
    key: "retention",
    label: "Event retention",
    path: "retention.max_event_retention",
  },
  { key: "vars", label: "Frame local variables", path: "privacy.frame_vars" },
]

function dur(s: number) {
  if (!s) return "—"
  if (s % 86400 === 0) return `${s / 86400} days`
  if (s % 3600 === 0) return `${s / 3600} h`
  return `${Math.round(s / 60)} min`
}

function sets(l: string[] | null | undefined) {
  return l && l.length ? `${l.length}: ${l.join(", ")}` : "—"
}

function defaultsOf(m: ModeDefaults): Record<RowKey, string> {
  const none = m.mode === "none"
  return {
    scrubbing: m.scrubbing_required ? "On" : "Off",
    ruleSets: sets(m.rule_sets),
    ip: m.ip,
    fields: m.removals?.length ? m.removals.join(", ") : "—",
    backups: m.backup_encryption_required ? "✓" : "—",
    twofa: m.two_factor_required ? "✓" : "—",
    idle: dur(m.max_idle_sign_out_seconds),
    session: dur(m.max_session_lifetime_seconds),
    password: m.min_password_length ? String(m.min_password_length) : "—",
    retention: dur(m.max_event_retention_seconds),
    vars: none ? "kept as sent" : "kept, scrubbed",
  }
}

// What the running install uses, where the API reports it.
function effectiveOf(e: EffectiveSettings): Partial<Record<RowKey, string>> {
  return {
    scrubbing: e.scrubbing_enabled ? "On" : "Off",
    ruleSets: sets(e.rule_sets),
    ip: e.ip,
    twofa: e.require_2fa ? "✓" : "—",
    idle: dur(e.idle_timeout_seconds),
    session: dur(e.session_lifetime_seconds),
    password: String(e.min_password_length),
  }
}

function Value({ v }: { v: string }) {
  if (v === "✓")
    return (
      <span className="flex items-center gap-1">
        <CheckIcon className="size-4" /> required
      </span>
    )
  if (v === "—") return <span className="text-muted-foreground">—</span>
  return <>{v}</>
}

function ModeCard({
  def,
  active,
  changes,
  customised,
}: {
  def: ModeDefaults
  active: boolean
  changes: Partial<Record<RowKey, string>>
  customised: boolean
}) {
  const d = defaultsOf(def)
  return (
    <Card
      size="sm"
      className={active ? "ring-2 ring-primary" : undefined}
      data-active={active}
    >
      <CardHeader>
        <div className="flex h-5 items-center gap-1">
          {active ? <Badge>Active</Badge> : null}
          {active && customised ? (
            <Badge variant="outline">Customised</Badge>
          ) : null}
        </div>
        <CardTitle>
          {active && customised ? `Custom — based on ${def.mode}` : def.mode}
        </CardTitle>
        <CardDescription>{taglines[def.mode]}</CardDescription>
      </CardHeader>
      <CardContent className="grid gap-0">
        {rows.map((r) => {
          const changed = active ? changes[r.key] : undefined
          return (
            <div
              key={r.key}
              className={`flex flex-col justify-center gap-0.5 border-t py-1.5 first:border-t-0 ${r.key === "fields" || r.key === "ruleSets" ? "min-h-[4.5rem]" : "min-h-12"}`}
            >
              <span className="text-xs text-muted-foreground">{r.label}</span>
              <span className="flex flex-wrap items-center gap-1 text-sm font-medium">
                {changed !== undefined ? (
                  <>
                    <Value v={changed} />
                    <Badge variant="outline" className="h-4 px-1 text-[10px]">
                      changed
                    </Badge>
                    <span className="text-xs font-normal text-muted-foreground line-through">
                      {d[r.key]}
                    </span>
                  </>
                ) : (
                  <Value v={d[r.key]} />
                )}
              </span>
            </div>
          )
        })}
      </CardContent>
    </Card>
  )
}

function PrivacyCard() {
  const [id, setId] = React.useState("")
  const [confirm, setConfirm] = React.useState(false)
  const [done, setDone] = React.useState<string | null>(null)
  const exp = useMutation({
    ...exportEndUserMutation(),
    onSuccess: (data) => {
      const text =
        typeof data === "string" ? data : JSON.stringify(data, null, 2)
      const url = URL.createObjectURL(
        new Blob([text], { type: "application/json" })
      )
      const a = document.createElement("a")
      a.href = url
      a.download = "end-user-export.json"
      a.click()
      URL.revokeObjectURL(url)
      setDone("Export downloaded (logged).")
    },
    onError: (e) => fail(e, "Export failed"),
    meta: { silent: true },
  })
  const erase = useMutation({
    ...eraseEndUserMutation(),
    onSuccess: (r: EraseResult) => {
      setDone(
        `Erased ${r.events_deleted} events and ${r.issue_users_deleted} user links; ${r.issues_adjusted} issues adjusted (logged).`
      )
      ok("Erased")
    },
  })
  const body = { identifiers: [id.trim()] }
  return (
    <Card size="sm">
      <CardHeader>
        <CardTitle>Erase or export an end-user&apos;s data</CardTitle>
        <CardDescription>
          Finds events and user contexts for one end-user id across all
          projects. Both actions are logged and need re-authentication.
        </CardDescription>
      </CardHeader>
      <CardContent className="grid gap-3">
        <Field>
          <FieldLabel htmlFor="eu-id">End-user id</FieldLabel>
          <Input
            id="eu-id"
            value={id}
            onChange={(e) => setId(e.target.value)}
            placeholder="user_8f3a21"
          />
          <FieldDescription>
            The id, email or username your SDK sets on events.
          </FieldDescription>
        </Field>
        <div className="flex gap-2">
          <Button
            variant="outline"
            size="sm"
            disabled={!id.trim() || exp.isPending}
            onClick={() => exp.mutate({ body })}
          >
            <DownloadIcon /> Export JSON
          </Button>
          <Button
            variant="destructive"
            size="sm"
            disabled={!id.trim()}
            onClick={() => setConfirm(true)}
          >
            <Trash2Icon /> Erase
          </Button>
        </div>
        {done ? (
          <Alert>
            <AlertTitle>{done}</AlertTitle>
          </Alert>
        ) : null}
      </CardContent>
      <Confirm
        open={confirm}
        onOpenChange={setConfirm}
        destructive
        title={`Erase all data for ${id.trim()}?`}
        description="Permanently deletes matching events. Issues stay but lose this user from their counts. This cannot be undone."
        confirmLabel="Erase"
        onConfirm={() => erase.mutate({ body })}
      />
    </Card>
  )
}

export function DataModePage() {
  const isAdmin = useIsAdmin()
  const q = useQuery(getDataModeOptions())
  const d: DataMode | undefined = q.data
  const active = d?.modes?.find((m) => m.mode === d.mode)
  const custom = (d?.customised ?? []).length > 0
  const changes: Partial<Record<RowKey, string>> = {}
  if (d && active) {
    const def = defaultsOf(active)
    const eff = effectiveOf(d.effective)
    for (const [k, v] of Object.entries(eff) as [RowKey, string][]) {
      if (v !== def[k]) changes[k] = v
    }
  }
  return (
    <>
      <PageHeader
        title="Data mode"
        description="Set in telltale.yml (compliance.mode); values can be overridden per setting. This screen is read-only."
      >
        {d ? (
          <Badge>
            {d.mode} ·{" "}
            {custom
              ? `customised (${d.customised?.length} changes)`
              : "exact defaults"}
          </Badge>
        ) : null}
      </PageHeader>
      <Alert className="max-w-3xl">
        <AlertTitle>No warranty: you are responsible</AlertTitle>
        <AlertDescription>
          Telltale is provided as is, with no warranty. It is not certified and
          does not make you compliant with HIPAA, GDPR or any other rule. You
          alone are responsible for your deployment, your data and your
          compliance. To change the mode, edit{" "}
          <code>compliance.mode</code> in{" "}
          <code>{d?.config_file ?? "telltale.yml"}</code> and restart.
        </AlertDescription>
      </Alert>
      {q.isLoading ? <ListSkeleton /> : null}
      {d ? (
        <>
          <div className="grid gap-4 md:grid-cols-2 xl:grid-cols-4">
            {(d.modes ?? []).map((m) => (
              <ModeCard
                key={m.mode}
                def={m}
                active={m.mode === d.mode}
                changes={changes}
                customised={custom}
              />
            ))}
          </div>
          {custom ? (
            <Card size="sm" className="max-w-3xl">
              <CardHeader>
                <CardTitle>Customised settings</CardTitle>
                <CardDescription>
                  These differ from the {d.mode} defaults. They are logged at
                  startup.
                </CardDescription>
              </CardHeader>
              <CardContent>
                <Table>
                  <TableHeader>
                    <TableRow>
                      <TableHead>Setting</TableHead>
                      <TableHead>Set in</TableHead>
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {(d.customised ?? []).map((c) => (
                      <TableRow key={c}>
                        <TableCell className="font-mono text-xs">{c}</TableCell>
                        <TableCell>
                          <Badge variant="outline">
                            {d.config_file || "telltale.yml"}
                          </Badge>
                        </TableCell>
                      </TableRow>
                    ))}
                  </TableBody>
                </Table>
              </CardContent>
            </Card>
          ) : null}
        </>
      ) : null}
      {isAdmin ? (
        <div className="max-w-3xl">
          <PrivacyCard />
        </div>
      ) : null}
    </>
  )
}

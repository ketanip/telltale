import * as React from "react"
import { CheckIcon, DownloadIcon, Trash2Icon } from "lucide-react"

import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@/components/ui/alert-dialog"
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
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group"
import { PageHeader } from "../bits"
import { ReauthDialog } from "../Reauth"

type ModeId = "none" | "gdpr" | "hipaa" | "strict"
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

const modes: { id: ModeId; tagline: string }[] = [
  { id: "none", tagline: "Store everything (default)" },
  { id: "gdpr", tagline: "Personal data of EU residents" },
  { id: "hipaa", tagline: "Health information" },
  { id: "strict", tagline: "Tightest settings" },
]

const rows: { key: RowKey; label: string; path: string }[] = [
  { key: "scrubbing", label: "Scrubbing", path: "privacy.scrubbing.enabled" },
  {
    key: "ruleSets",
    label: "Rule sets",
    path: "privacy.scrubbing.rule_sets",
  },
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

// Mode defaults from D29 / D30 (none = store everything as sent).
const defaults: Record<ModeId, Record<RowKey, string>> = {
  none: {
    scrubbing: "Off",
    ruleSets: "—",
    ip: "keep",
    fields: "—",
    backups: "—",
    twofa: "—",
    idle: "—",
    session: "—",
    password: "—",
    retention: "—",
    vars: "kept as sent",
  },
  gdpr: {
    scrubbing: "On",
    ruleSets: "5 of 6 (no national IDs)",
    ip: "anonymize",
    fields: "—",
    backups: "✓",
    twofa: "—",
    idle: "60 min",
    session: "7 days",
    password: "12",
    retention: "365 days",
    vars: "kept, scrubbed",
  },
  hipaa: {
    scrubbing: "On",
    ruleSets: "all 6",
    ip: "drop",
    fields: "request data, cookies, query values, user name/geo",
    backups: "✓",
    twofa: "✓",
    idle: "15 min",
    session: "12 h",
    password: "12",
    retention: "90 days",
    vars: "kept, scrubbed",
  },
  strict: {
    scrubbing: "On",
    ruleSets: "all 6",
    ip: "drop",
    fields: "hipaa + extra, breadcrumb data, user email",
    backups: "✓",
    twofa: "✓",
    idle: "15 min",
    session: "8 h",
    password: "14",
    retention: "30 days",
    vars: "kept, scrubbed",
  },
}

// Overrides present in the mocked telltale.yml for the "hipaa customised" state.
const overrides: Partial<Record<RowKey, string>> = {
  ip: "keep",
  retention: "180 days",
}

type MockState = "none" | "gdpr" | "hipaa-custom" | "strict"

const states: { id: MockState; label: string }[] = [
  { id: "none", label: "none active" },
  { id: "gdpr", label: "gdpr exact" },
  { id: "hipaa-custom", label: "hipaa customised" },
  { id: "strict", label: "strict exact" },
]

function ModeCard({
  mode,
  tagline,
  active,
  custom,
}: {
  mode: ModeId
  tagline: string
  active: boolean
  custom: boolean
}) {
  const changes = active && custom ? overrides : {}
  return (
    <Card
      size="sm"
      className={active ? "ring-2 ring-primary" : undefined}
      data-active={active}
    >
      <CardHeader>
        <div className="flex h-5 items-center gap-1">
          {active ? <Badge>Active</Badge> : null}
          {active && custom ? (
            <Badge variant="outline">Customised</Badge>
          ) : null}
        </div>
        <CardTitle>
          {active && custom ? `Custom — based on ${mode}` : mode}
        </CardTitle>
        <CardDescription>{tagline}</CardDescription>
      </CardHeader>
      <CardContent className="grid gap-0">
        {rows.map((r) => {
          const def = defaults[mode][r.key]
          const changed = changes[r.key]
          return (
            <div
              key={r.key}
              className={`flex flex-col justify-center gap-0.5 border-t py-1.5 first:border-t-0 ${r.key === "fields" ? "min-h-[4.5rem]" : "min-h-12"}`}
            >
              <span className="text-xs text-muted-foreground">{r.label}</span>
              <span className="flex flex-wrap items-center gap-1 text-sm font-medium">
                {changed ? (
                  <>
                    {changed}
                    <Badge variant="outline" className="h-4 px-1 text-[10px]">
                      changed
                    </Badge>
                    <span className="text-xs font-normal text-muted-foreground line-through">
                      {def}
                    </span>
                  </>
                ) : def === "✓" ? (
                  <span className="flex items-center gap-1">
                    <CheckIcon className="size-4" /> required
                  </span>
                ) : def === "—" ? (
                  <span className="text-muted-foreground">—</span>
                ) : (
                  def
                )}
              </span>
            </div>
          )
        })}
      </CardContent>
    </Card>
  )
}

const ruleSets = [
  ["passwords", "password, passwd, secret fields", "built-in"],
  ["auth headers", "Authorization, X-Api-Key", "built-in"],
  ["cookies", "Cookie, Set-Cookie values", "built-in"],
  ["card numbers", "13-19 digit numbers passing Luhn", "built-in"],
  ["national IDs", "SSN, Aadhaar, NHS number patterns", "built-in"],
  ["emails", "name@domain patterns in values", "built-in"],
  ["mrn", "MRN-\\d{6,}", "custom (telltale.yml)"],
  ["patient_ref", "field name: patient_ref", "custom (telltale.yml)"],
  ["checkout-web: coupon", "COUPON-[A-Z0-9]{8}", "project rule (can only add)"],
]

export function ComplianceScreen() {
  const [reauth, setReauth] = React.useState<"export" | "erase" | null>(null)
  const [confirm, setConfirm] = React.useState(false)
  const [done, setDone] = React.useState<string | null>(null)
  const [state, setState] = React.useState<MockState>("hipaa-custom")
  const activeMode: ModeId = state === "hipaa-custom" ? "hipaa" : state
  const custom = state === "hipaa-custom"
  const changeCount = Object.keys(overrides).length
  const none = activeMode === "none"
  return (
    <>
      <PageHeader
        title="Data mode"
        description="Set in telltale.yml (compliance.mode); values can be overridden per setting."
      >
        <Badge>
          {activeMode} ·{" "}
          {custom ? `customised (${changeCount} changes)` : "exact defaults"}
        </Badge>
      </PageHeader>

      <Alert className="max-w-3xl">
        <AlertTitle>No warranty: you are responsible</AlertTitle>
        <AlertDescription>
          Telltale is provided as is, with no warranty. It is not certified and
          does not make you compliant with HIPAA, GDPR or any other rule. You
          alone are responsible for your deployment, your data and your
          compliance.
        </AlertDescription>
      </Alert>

      <div className="grid gap-4 md:grid-cols-2 xl:grid-cols-4">
        {modes.map((m) => (
          <ModeCard
            key={m.id}
            mode={m.id}
            tagline={m.tagline}
            active={m.id === activeMode}
            custom={custom}
          />
        ))}
      </div>

      <div className="flex flex-wrap items-center gap-2">
        <span className="text-xs text-muted-foreground">Mockup state</span>
        <ToggleGroup
          variant="outline"
          size="sm"
          value={[state]}
          onValueChange={(v) => {
            if (v[0]) setState(v[0] as MockState)
          }}
        >
          {states.map((s) => (
            <ToggleGroupItem key={s.id} value={s.id}>
              {s.label}
            </ToggleGroupItem>
          ))}
        </ToggleGroup>
      </div>

      {custom ? (
        <Card size="sm" className="max-w-3xl">
          <CardHeader>
            <CardTitle>Customised settings</CardTitle>
            <CardDescription>
              These differ from the {activeMode} defaults. They are logged at
              startup.
            </CardDescription>
          </CardHeader>
          <CardContent>
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>Setting</TableHead>
                  <TableHead>Effective</TableHead>
                  <TableHead>Mode default</TableHead>
                  <TableHead>Set in</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {rows
                  .filter((r) => overrides[r.key])
                  .map((r) => (
                    <TableRow key={r.key}>
                      <TableCell className="font-mono text-xs">
                        {r.path}
                      </TableCell>
                      <TableCell className="font-medium">
                        {overrides[r.key]}
                      </TableCell>
                      <TableCell className="text-muted-foreground">
                        {defaults[activeMode][r.key]}
                      </TableCell>
                      <TableCell>
                        <Badge variant="outline">telltale.yml</Badge>
                      </TableCell>
                    </TableRow>
                  ))}
              </TableBody>
            </Table>
          </CardContent>
        </Card>
      ) : null}

      <div className="grid max-w-3xl gap-4">
        <Card size="sm">
          <CardHeader>
            <CardTitle>Scrubbing rules</CardTitle>
            <CardDescription>
              {none
                ? "Nothing is scrubbed in mode none: events are stored exactly as sent. The rules below apply once scrubbing is switched on."
                : "Applied to every event before it is stored. Projects can add stricter rules but cannot turn these off."}
            </CardDescription>
          </CardHeader>
          <CardContent>
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>Rule</TableHead>
                  <TableHead>Matches</TableHead>
                  <TableHead>Source</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {ruleSets.map(([n, m, s]) => (
                  <TableRow key={n}>
                    <TableCell className="font-medium">{n}</TableCell>
                    <TableCell className="font-mono text-xs text-muted-foreground">
                      {m}
                    </TableCell>
                    <TableCell>
                      <Badge
                        variant={s === "built-in" ? "secondary" : "outline"}
                      >
                        {s}
                      </Badge>
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          </CardContent>
        </Card>

        <Card size="sm">
          <CardHeader>
            <CardTitle>Erase or export an end-user&apos;s data</CardTitle>
            <CardDescription>
              Finds events, user contexts and breadcrumbs for one end-user id
              across all projects. Both actions are logged.{" "}
              {none
                ? "Nothing is scrubbed, so exports contain data as sent."
                : ""}
            </CardDescription>
          </CardHeader>
          <CardContent className="grid gap-3">
            <Field>
              <FieldLabel htmlFor="eu-id">End-user id</FieldLabel>
              <Input id="eu-id" defaultValue="user_8f3a21" />
              <FieldDescription>
                Found 42 events in 2 projects (checkout-web, api-gateway).
              </FieldDescription>
            </Field>
            <div className="flex gap-2">
              <Button
                variant="outline"
                size="sm"
                onClick={() => setReauth("export")}
              >
                <DownloadIcon /> Export JSON
              </Button>
              <Button
                variant="destructive"
                size="sm"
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
        </Card>
      </div>

      <AlertDialog open={confirm} onOpenChange={setConfirm}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>Erase all data for user_8f3a21?</AlertDialogTitle>
            <AlertDialogDescription>
              Permanently deletes 42 events and related breadcrumbs. Issues stay
              but lose this user from their counts. This cannot be undone.
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>Cancel</AlertDialogCancel>
            <AlertDialogAction
              variant="destructive"
              onClick={() => setReauth("erase")}
            >
              Continue
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
      <ReauthDialog
        open={reauth !== null}
        onOpenChange={(o) => {
          if (!o) setReauth(null)
        }}
        action={
          reauth === "erase"
            ? "erase an end-user's data"
            : "export an end-user's data"
        }
        onConfirm={() =>
          setDone(
            reauth === "erase"
              ? "Erased 42 events for user_8f3a21 (logged)."
              : "Export ready: user_8f3a21.json (42 events)."
          )
        }
      />
    </>
  )
}

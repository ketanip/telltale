import * as React from "react"
import { useMutation, useQuery } from "@tanstack/react-query"
import { Link, useNavigate } from "@tanstack/react-router"
import {
  ChevronLeftIcon,
  PlusIcon,
  RotateCcwIcon,
  Trash2Icon,
} from "lucide-react"

import type { CreatedProject, Key, OwnershipRule, Project } from "@/api"
import {
  addOwnershipRuleMutation,
  createKeyMutation,
  createProjectMutation,
  deleteOwnershipRuleMutation,
  getProjectOptions,
  listKeysOptions,
  listMembersOptions,
  listOwnershipRulesOptions,
  revokeKeyMutation,
  rotateKeyMutation,
  updateOwnershipRuleMutation,
  updateProjectMutation,
} from "@/api/@tanstack/react-query.gen"
import {
  ago,
  Confirm,
  CopyField,
  EmptyNote,
  fail,
  ListSkeleton,
  ok,
  Snippet,
  useRefresh,
} from "@/components/app/bits"
import { PageHeader } from "@/components/app/page-header"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import {
  Card,
  CardContent,
  CardDescription,
  CardFooter,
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
} from "@/components/ui/dialog"
import {
  Field,
  FieldContent,
  FieldDescription,
  FieldGroup,
  FieldLabel,
} from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { NativeSelect, NativeSelectOption } from "@/components/ui/native-select"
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
import { Textarea } from "@/components/ui/textarea"
import { useIsAdmin } from "@/lib/auth"
import { useProjects } from "@/components/app/bits"

const platforms = [
  "javascript",
  "javascript-react",
  "node",
  "python",
  "python-django",
  "python-fastapi",
  "go",
  "java",
  "ruby",
  "php",
  "dotnet",
  "other",
]

export function snippets(dsn: string) {
  return {
    "JavaScript (browser)": `import * as Sentry from "@sentry/browser"

Sentry.init({
  dsn: "${dsn}",
  release: "my-app@1.0.0",
  environment: "production",
})`,
    "Node.js": `const Sentry = require("@sentry/node")

Sentry.init({ dsn: "${dsn}", environment: "production" })`,
    Python: `import sentry_sdk

sentry_sdk.init(dsn="${dsn}", environment="production")`,
    Go: `sentry.Init(sentry.ClientOptions{
    Dsn:         "${dsn}",
    Environment: "production",
})`,
    Java: `Sentry.init(options -> {
    options.setDsn("${dsn}");
    options.setEnvironment("production");
});`,
  } as Record<string, string>
}

export function SdkSnippets({ dsn }: { dsn: string }) {
  const s = snippets(dsn)
  const first = Object.keys(s)[0]
  return (
    <Tabs defaultValue={first}>
      <TabsList className="flex-wrap">
        {Object.keys(s).map((k) => (
          <TabsTrigger key={k} value={k}>
            {k}
          </TabsTrigger>
        ))}
      </TabsList>
      {Object.entries(s).map(([k, code]) => (
        <TabsContent key={k} value={k} className="pt-2">
          <Snippet title="Setup" value={code} />
        </TabsContent>
      ))}
    </Tabs>
  )
}

function slugify(s: string) {
  return s
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, "-")
    .replace(/^-+|-+$/g, "")
}

function NewProjectDialog({
  open,
  onOpenChange,
}: {
  open: boolean
  onOpenChange: (o: boolean) => void
}) {
  const refresh = useRefresh()
  const [name, setName] = React.useState("")
  const [slug, setSlug] = React.useState("")
  const [platform, setPlatform] = React.useState("javascript")
  const [created, setCreated] = React.useState<CreatedProject | null>(null)
  const m = useMutation({
    ...createProjectMutation(),
    meta: { silent: true },
    onSuccess: (r) => {
      if ("project" in r) setCreated(r)
      refresh()
    },
    onError: (e) => fail(e, "Could not create the project"),
  })
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-xl">
        <DialogHeader>
          <DialogTitle>
            {created ? `${created.project.name} is ready` : "New project"}
          </DialogTitle>
          <DialogDescription>
            {created
              ? "Point your Sentry® SDK at this DSN. Nothing else changes."
              : "A project collects the errors of one app."}
          </DialogDescription>
        </DialogHeader>
        {created ? (
          <div className="grid gap-3">
            <CopyField value={created.key.dsn} />
            <SdkSnippets dsn={created.key.dsn} />
          </div>
        ) : (
          <FieldGroup>
            <Field>
              <FieldLabel htmlFor="np-name">Name</FieldLabel>
              <Input
                id="np-name"
                value={name}
                onChange={(e) => {
                  setName(e.target.value)
                  setSlug(slugify(e.target.value))
                }}
                placeholder="Web shop"
              />
            </Field>
            <Field>
              <FieldLabel htmlFor="np-slug">Slug</FieldLabel>
              <Input
                id="np-slug"
                value={slug}
                onChange={(e) => setSlug(slugify(e.target.value))}
                placeholder="web-shop"
              />
              <FieldDescription>
                Used in URLs, short issue ids and sentry-cli.
              </FieldDescription>
            </Field>
            <Field>
              <FieldLabel htmlFor="np-platform">Platform</FieldLabel>
              <NativeSelect
                id="np-platform"
                value={platform}
                onChange={(e) => setPlatform(e.target.value)}
              >
                {platforms.map((p) => (
                  <NativeSelectOption key={p} value={p}>
                    {p}
                  </NativeSelectOption>
                ))}
              </NativeSelect>
            </Field>
          </FieldGroup>
        )}
        <DialogFooter>
          {created ? (
            <Button onClick={() => onOpenChange(false)}>Done</Button>
          ) : (
            <>
              <Button variant="outline" onClick={() => onOpenChange(false)}>
                Cancel
              </Button>
              <Button
                disabled={!name || !slug || m.isPending}
                onClick={() => m.mutate({ body: { name, slug, platform } })}
              >
                Create project
              </Button>
            </>
          )}
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

export function ProjectsPage() {
  const { projects, isLoading } = useProjects()
  const isAdmin = useIsAdmin()
  const [open, setOpen] = React.useState(false)
  return (
    <>
      <PageHeader
        title="Projects & DSN"
        description="Point an existing Sentry® SDK at Telltale by changing only the DSN."
      >
        {isAdmin ? (
          <Button size="sm" onClick={() => setOpen(true)}>
            <PlusIcon /> New project
          </Button>
        ) : null}
      </PageHeader>
      {isLoading ? (
        <ListSkeleton />
      ) : projects.length === 0 ? (
        <EmptyNote
          title="No projects yet"
          description="Create one to get a DSN for your app."
        />
      ) : (
        <div className="border">
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>Project</TableHead>
                <TableHead>Platform</TableHead>
                <TableHead className="text-right">Open issues</TableHead>
                <TableHead>Last event</TableHead>
                <TableHead>Daily cap</TableHead>
                <TableHead />
              </TableRow>
            </TableHeader>
            <TableBody>
              {projects.map((p) => (
                <TableRow key={p.id}>
                  <TableCell className="font-medium">
                    <Link
                      to="/projects/$project"
                      params={{ project: p.slug }}
                      className="hover:underline"
                    >
                      {p.name}
                    </Link>
                    <div className="text-xs text-muted-foreground">
                      {p.slug}
                    </div>
                  </TableCell>
                  <TableCell>
                    <Badge variant="outline">{p.platform || "—"}</Badge>
                    {p.disabled ? (
                      <Badge variant="destructive" className="ml-1">
                        disabled
                      </Badge>
                    ) : null}
                  </TableCell>
                  <TableCell className="text-right tabular-nums">
                    {p.unresolved_issues}
                  </TableCell>
                  <TableCell className="text-xs text-muted-foreground">
                    {ago(p.last_seen)}
                  </TableCell>
                  <TableCell className="text-xs">
                    {p.daily_cap ? p.daily_cap.toLocaleString() : "none"}
                  </TableCell>
                  <TableCell className="text-right">
                    <Button
                      variant="ghost"
                      size="xs"
                      render={
                        <Link
                          to="/projects/$project"
                          params={{ project: p.slug }}
                        />
                      }
                    >
                      Settings
                    </Button>
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </div>
      )}
      {open ? <NewProjectDialog open onOpenChange={setOpen} /> : null}
    </>
  )
}

// ---------------------------------------------------------------- project detail

function KeysCard({ project }: { project: Project }) {
  const refresh = useRefresh()
  const keys = useQuery(listKeysOptions({ path: { project: project.slug } }))
  const [label, setLabel] = React.useState("")
  const [ask, setAsk] = React.useState<{
    key: Key
    what: "revoke" | "rotate"
  } | null>(null)
  const done = (title: string) => () => {
    ok(title)
    refresh()
  }
  const create = useMutation({
    ...createKeyMutation(),
    onSuccess: () => {
      setLabel("")
      done("Key created")()
    },
  })
  const revoke = useMutation({
    ...revokeKeyMutation(),
    onSuccess: done("Key turned off"),
  })
  const rotate = useMutation({
    ...rotateKeyMutation(),
    onSuccess: done("Key rotated"),
  })
  const rows = keys.data?.keys ?? []
  const first = rows.find((k) => k.enabled) ?? rows[0]
  return (
    <Card size="sm">
      <CardHeader>
        <CardTitle>Client keys</CardTitle>
        <CardDescription>
          Rotate a key without downtime: add a new one, deploy, then turn off
          the old one.
        </CardDescription>
      </CardHeader>
      <CardContent className="flex flex-col gap-4">
        {keys.isLoading ? <ListSkeleton rows={2} /> : null}
        {rows.map((k) => (
          <div key={k.id} className="grid gap-2 border p-3">
            <div className="flex flex-wrap items-center gap-2">
              <span className="text-sm font-medium">
                {k.label || `Key ${k.id}`}
              </span>
              <Badge variant={k.enabled ? "secondary" : "outline"}>
                {k.enabled ? "active" : "off"}
              </Badge>
              {k.rate_limit_count ? (
                <Badge variant="outline">
                  {k.rate_limit_count}/{k.rate_limit_window_seconds}s
                </Badge>
              ) : null}
              <span className="ml-auto flex gap-1">
                <Button
                  variant="outline"
                  size="xs"
                  disabled={!k.enabled}
                  onClick={() => setAsk({ key: k, what: "rotate" })}
                >
                  <RotateCcwIcon /> Rotate
                </Button>
                <Button
                  variant="outline"
                  size="xs"
                  disabled={!k.enabled}
                  onClick={() => setAsk({ key: k, what: "revoke" })}
                >
                  Turn off
                </Button>
              </span>
            </div>
            <CopyField value={k.dsn} />
          </div>
        ))}
        <form
          className="flex gap-2"
          onSubmit={(e) => {
            e.preventDefault()
            create.mutate({
              path: { project: project.slug },
              body: { label },
            })
          }}
        >
          <Input
            aria-label="Label for a new key"
            placeholder="Label for a new key (e.g. staging)"
            value={label}
            onChange={(e) => setLabel(e.target.value)}
          />
          <Button type="submit" variant="outline" disabled={create.isPending}>
            <PlusIcon /> Add key
          </Button>
        </form>
        {first ? <SdkSnippets dsn={first.dsn} /> : null}
      </CardContent>
      <Confirm
        open={ask !== null}
        onOpenChange={(o) => !o && setAsk(null)}
        title={
          ask?.what === "rotate" ? "Rotate this key?" : "Turn this key off?"
        }
        description={
          ask?.what === "rotate"
            ? "The key gets a new secret. SDKs using the old DSN stop being accepted."
            : "SDKs using this key stop being accepted."
        }
        destructive
        confirmLabel={ask?.what === "rotate" ? "Rotate" : "Turn off"}
        onConfirm={() => {
          if (!ask) return
          const path = { project: project.slug, key_id: ask.key.id }
          if (ask.what === "rotate") rotate.mutate({ path })
          else revoke.mutate({ path })
        }}
      />
    </Card>
  )
}

const filterDefs: [string, string, string][] = [
  [
    "browser_extensions",
    "Browser extensions",
    "Errors thrown by extension scripts (chrome-extension://, moz-extension://)",
  ],
  ["localhost", "Localhost", "Events from localhost / 127.0.0.1"],
  ["web_crawlers", "Web crawlers", "Known bots by user agent"],
  [
    "legacy_browsers",
    "Legacy browsers",
    "IE 10 and older, old Edge, Opera, Android and Safari",
  ],
]

type Filters = Record<string, unknown> & {
  error_messages?: string[]
  releases?: string[]
}

function FiltersCard({ project }: { project: Project }) {
  const refresh = useRefresh()
  const f = (project.inbound_filters ?? {}) as Filters
  const [msgs, setMsgs] = React.useState((f.error_messages ?? []).join("\n"))
  const [rels, setRels] = React.useState((f.releases ?? []).join("\n"))
  const save = useMutation({
    ...updateProjectMutation(),
    onSuccess: () => {
      ok("Filters saved")
      refresh()
    },
  })
  const put = (patch: Filters) =>
    save.mutate({
      path: { project: project.slug },
      body: { inbound_filters: { ...f, ...patch } },
    })
  const lines = (s: string) =>
    s
      .split("\n")
      .map((x) => x.trim())
      .filter(Boolean)
  return (
    <Card size="sm">
      <CardHeader>
        <CardTitle>Inbound filters</CardTitle>
        <CardDescription>
          Dropped before storage. Unknown events are never rejected, so SDKs
          keep working.
        </CardDescription>
      </CardHeader>
      <CardContent>
        <FieldGroup>
          {filterDefs.map(([key, title, desc]) => (
            <Field key={key} orientation="horizontal">
              <FieldContent>
                <FieldLabel>{title}</FieldLabel>
                <FieldDescription>{desc}</FieldDescription>
              </FieldContent>
              <Switch
                aria-label={title}
                checked={f[key] === true}
                disabled={save.isPending}
                onCheckedChange={(v) => put({ [key]: v })}
              />
            </Field>
          ))}
          <Field>
            <FieldLabel htmlFor="f-msgs">Message patterns</FieldLabel>
            <Textarea
              id="f-msgs"
              rows={3}
              value={msgs}
              onChange={(e) => setMsgs(e.target.value)}
              placeholder={"ResizeObserver loop*\nScript error."}
            />
            <FieldDescription>
              One per line. * matches any run of characters.
            </FieldDescription>
          </Field>
          <Field>
            <FieldLabel htmlFor="f-rels">Release patterns</FieldLabel>
            <Textarea
              id="f-rels"
              rows={2}
              value={rels}
              onChange={(e) => setRels(e.target.value)}
              placeholder="my-app@0.*"
            />
          </Field>
        </FieldGroup>
      </CardContent>
      <CardFooter className="justify-end">
        <Button
          size="sm"
          disabled={save.isPending}
          onClick={() =>
            put({ error_messages: lines(msgs), releases: lines(rels) })
          }
        >
          Save patterns
        </Button>
      </CardFooter>
    </Card>
  )
}

function SettingsCard({ project }: { project: Project }) {
  const refresh = useRefresh()
  const [name, setName] = React.useState(project.name)
  const [platform, setPlatform] = React.useState(project.platform)
  const [cap, setCap] = React.useState(
    project.daily_cap ? String(project.daily_cap) : ""
  )
  const [origins, setOrigins] = React.useState(
    (project.allowed_origins ?? []).join("\n")
  )
  const save = useMutation({
    ...updateProjectMutation(),
    onSuccess: () => {
      ok("Project saved")
      refresh()
    },
  })
  return (
    <Card size="sm">
      <CardHeader>
        <CardTitle>Settings</CardTitle>
        <CardDescription>
          Name, platform and the daily event cap (events over the cap are
          dropped until midnight).
        </CardDescription>
      </CardHeader>
      <CardContent>
        <FieldGroup>
          <Field>
            <FieldLabel htmlFor="ps-name">Name</FieldLabel>
            <Input
              id="ps-name"
              value={name}
              onChange={(e) => setName(e.target.value)}
            />
          </Field>
          <Field>
            <FieldLabel htmlFor="ps-platform">Platform</FieldLabel>
            <NativeSelect
              id="ps-platform"
              value={platform}
              onChange={(e) => setPlatform(e.target.value)}
            >
              {[...new Set([project.platform, ...platforms])]
                .filter(Boolean)
                .map((p) => (
                  <NativeSelectOption key={p} value={p}>
                    {p}
                  </NativeSelectOption>
                ))}
            </NativeSelect>
          </Field>
          <Field>
            <FieldLabel htmlFor="ps-cap">Daily event cap</FieldLabel>
            <Input
              id="ps-cap"
              inputMode="numeric"
              value={cap}
              onChange={(e) => setCap(e.target.value.replace(/\D/g, ""))}
              placeholder="No cap"
            />
          </Field>
          <Field>
            <FieldLabel htmlFor="ps-origins">Allowed origins</FieldLabel>
            <Textarea
              id="ps-origins"
              rows={2}
              value={origins}
              onChange={(e) => setOrigins(e.target.value)}
              placeholder="https://shop.example.com"
            />
            <FieldDescription>
              One per line. Browser SDKs from other origins are refused. Empty
              allows any.
            </FieldDescription>
          </Field>
          <Field orientation="horizontal">
            <FieldContent>
              <FieldLabel>Disable project</FieldLabel>
              <FieldDescription>
                A disabled project drops everything it receives.
              </FieldDescription>
            </FieldContent>
            <Switch
              aria-label="Disable project"
              checked={project.disabled}
              onCheckedChange={(v) =>
                save.mutate({
                  path: { project: project.slug },
                  body: { disabled: v },
                })
              }
            />
          </Field>
        </FieldGroup>
      </CardContent>
      <CardFooter className="justify-end">
        <Button
          size="sm"
          disabled={!name || save.isPending}
          onClick={() =>
            save.mutate({
              path: { project: project.slug },
              body: {
                name,
                platform,
                allowed_origins: origins
                  .split("\n")
                  .map((x) => x.trim())
                  .filter(Boolean),
                ...(cap
                  ? { daily_cap: Number(cap) }
                  : { clear_daily_cap: true }),
              },
            })
          }
        >
          Save
        </Button>
      </CardFooter>
    </Card>
  )
}

function OwnershipCard({ project }: { project: Project }) {
  const refresh = useRefresh()
  const rules = useQuery(
    listOwnershipRulesOptions({ path: { project: project.slug } })
  )
  const members = useQuery({ ...listMembersOptions(), meta: { silent: true } })
  const people = members.data?.members ?? []
  const nameOf = (id: number) =>
    people.find((u) => u.id === id)?.display_name || `user ${id}`
  const [edit, setEdit] = React.useState<OwnershipRule | "new" | null>(null)
  const [del, setDel] = React.useState<OwnershipRule | null>(null)
  const remove = useMutation({
    ...deleteOwnershipRuleMutation(),
    onSuccess: () => {
      ok("Rule removed")
      refresh()
    },
  })
  const list = rules.data?.rules ?? []
  return (
    <Card size="sm">
      <CardHeader>
        <CardTitle>Ownership rules</CardTitle>
        <CardDescription>
          New issues whose file path or URL matches a pattern are assigned to
          its owner. First match wins.
        </CardDescription>
      </CardHeader>
      <CardContent className="grid gap-3">
        {rules.isLoading ? <ListSkeleton rows={2} /> : null}
        {list.length ? (
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>Type</TableHead>
                <TableHead>Pattern</TableHead>
                <TableHead>Owner</TableHead>
                <TableHead />
              </TableRow>
            </TableHeader>
            <TableBody>
              {list.map((r) => (
                <TableRow key={r.id}>
                  <TableCell>
                    <Badge variant="outline">{r.kind}</Badge>
                  </TableCell>
                  <TableCell className="font-mono text-xs">
                    {r.pattern}
                  </TableCell>
                  <TableCell>{nameOf(r.assignee_user_id)}</TableCell>
                  <TableCell className="text-right">
                    <Button
                      variant="ghost"
                      size="xs"
                      onClick={() => setEdit(r)}
                    >
                      Edit
                    </Button>
                    <Button
                      variant="ghost"
                      size="icon-xs"
                      aria-label="Delete rule"
                      onClick={() => setDel(r)}
                    >
                      <Trash2Icon />
                    </Button>
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        ) : !rules.isLoading ? (
          <p className="text-sm text-muted-foreground">No rules yet.</p>
        ) : null}
        <div>
          <Button variant="outline" size="sm" onClick={() => setEdit("new")}>
            <PlusIcon /> Add rule
          </Button>
        </div>
      </CardContent>
      {edit ? (
        <RuleDialog
          project={project}
          rule={edit === "new" ? null : edit}
          people={people}
          onClose={() => setEdit(null)}
        />
      ) : null}
      <Confirm
        open={del !== null}
        onOpenChange={(o) => !o && setDel(null)}
        title="Delete this rule?"
        description={del?.pattern}
        destructive
        confirmLabel="Delete"
        onConfirm={() =>
          del &&
          remove.mutate({ path: { project: project.slug, rule_id: del.id } })
        }
      />
    </Card>
  )
}

function RuleDialog({
  project,
  rule,
  people,
  onClose,
}: {
  project: Project
  rule: OwnershipRule | null
  people: { id: number; display_name: string; username: string }[]
  onClose: () => void
}) {
  const refresh = useRefresh()
  const [kind, setKind] = React.useState<"path" | "url">(rule?.kind ?? "path")
  const [pattern, setPattern] = React.useState(rule?.pattern ?? "")
  const [owner, setOwner] = React.useState(
    String(rule?.assignee_user_id ?? people[0]?.id ?? "")
  )
  const after = () => {
    ok("Rule saved")
    refresh()
    onClose()
  }
  const add = useMutation({ ...addOwnershipRuleMutation(), onSuccess: after })
  const upd = useMutation({
    ...updateOwnershipRuleMutation(),
    onSuccess: after,
  })
  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent className="sm:max-w-md">
        <DialogHeader>
          <DialogTitle>{rule ? "Edit rule" : "Add ownership rule"}</DialogTitle>
        </DialogHeader>
        <FieldGroup>
          <Field>
            <FieldLabel htmlFor="or-kind">Matches</FieldLabel>
            <NativeSelect
              id="or-kind"
              value={kind}
              disabled={rule !== null}
              onChange={(e) => setKind(e.target.value as "path" | "url")}
            >
              <NativeSelectOption value="path">File path</NativeSelectOption>
              <NativeSelectOption value="url">URL</NativeSelectOption>
            </NativeSelect>
          </Field>
          <Field>
            <FieldLabel htmlFor="or-pattern">Pattern</FieldLabel>
            <Input
              id="or-pattern"
              value={pattern}
              onChange={(e) => setPattern(e.target.value)}
              placeholder="src/cart/**"
              className="font-mono"
            />
          </Field>
          <Field>
            <FieldLabel htmlFor="or-owner">Owner</FieldLabel>
            <NativeSelect
              id="or-owner"
              value={owner}
              onChange={(e) => setOwner(e.target.value)}
            >
              {people.map((u) => (
                <NativeSelectOption key={u.id} value={String(u.id)}>
                  {u.display_name || u.username}
                </NativeSelectOption>
              ))}
            </NativeSelect>
          </Field>
        </FieldGroup>
        <DialogFooter>
          <Button variant="outline" onClick={onClose}>
            Cancel
          </Button>
          <Button
            disabled={!pattern || !owner}
            onClick={() =>
              rule
                ? upd.mutate({
                    path: { project: project.slug, rule_id: rule.id },
                    body: { pattern, assignee_user_id: Number(owner) },
                  })
                : add.mutate({
                    path: { project: project.slug },
                    body: { kind, pattern, assignee_user_id: Number(owner) },
                  })
            }
          >
            Save rule
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

export function ProjectDetailPage({ slug }: { slug: string }) {
  const navigate = useNavigate()
  const q = useQuery(getProjectOptions({ path: { project: slug } }))
  const p = q.data
  return (
    <>
      <PageHeader
        title={p ? p.name : slug}
        description={p ? `${p.slug} · ${p.platform || "no platform"}` : ""}
      >
        <Button
          variant="outline"
          size="sm"
          onClick={() => void navigate({ to: "/projects" })}
        >
          <ChevronLeftIcon /> All projects
        </Button>
      </PageHeader>
      {q.isLoading ? <ListSkeleton /> : null}
      {p ? (
        <Tabs defaultValue="keys">
          <TabsList>
            <TabsTrigger value="keys">Client keys</TabsTrigger>
            <TabsTrigger value="filters">Inbound filters</TabsTrigger>
            <TabsTrigger value="ownership">Ownership</TabsTrigger>
            <TabsTrigger value="settings">Settings</TabsTrigger>
          </TabsList>
          <TabsContent value="keys" className="pt-3">
            <KeysCard project={p} />
          </TabsContent>
          <TabsContent value="filters" className="pt-3">
            <FiltersCard key={p.updated_at} project={p} />
          </TabsContent>
          <TabsContent value="ownership" className="pt-3">
            <OwnershipCard project={p} />
          </TabsContent>
          <TabsContent value="settings" className="pt-3">
            <SettingsCard key={p.updated_at} project={p} />
          </TabsContent>
        </Tabs>
      ) : null}
    </>
  )
}

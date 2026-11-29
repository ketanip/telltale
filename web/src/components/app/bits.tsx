import * as React from "react"
import { useQuery, useQueryClient } from "@tanstack/react-query"
import { format, formatDistanceToNow } from "date-fns"
import { BotIcon, CopyIcon, TriangleAlertIcon } from "lucide-react"

import type { Project } from "@/api"
import { listProjectsOptions } from "@/api/@tanstack/react-query.gen"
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
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { Badge } from "@/components/ui/badge"
import {
  CodeBlock,
  CodeBlockActions,
  CodeBlockContent,
  CodeBlockCopyButton,
  CodeBlockHeader,
  CodeBlockTitle,
} from "@/components/ui/code-block"
import {
  Empty,
  EmptyDescription,
  EmptyHeader,
  EmptyTitle,
} from "@/components/ui/empty"
import {
  InputGroup,
  InputGroupAddon,
  InputGroupButton,
  InputGroupInput,
} from "@/components/ui/input-group"
import { NativeSelect, NativeSelectOption } from "@/components/ui/native-select"
import { Skeleton } from "@/components/ui/skeleton"
import { toast } from "@/components/ui/toast"
import { problemMessage } from "@/lib/problem"

export function when(iso?: string | null) {
  return iso ? format(new Date(iso), "d MMM yyyy, HH:mm") : "—"
}

export function ago(iso?: string | null) {
  return iso ? formatDistanceToNow(new Date(iso), { addSuffix: true }) : "never"
}

export function useProjects() {
  const q = useQuery({ ...listProjectsOptions(), meta: { silent: true } })
  return { ...q, projects: (q.data?.projects ?? []) as Project[] }
}

/** Invalidate every cached query after a change (the lists are small). */
export function useRefresh() {
  const qc = useQueryClient()
  return () => void qc.invalidateQueries()
}

export function ok(title: string, description?: string) {
  toast.add({ type: "success", title, description })
}

export function fail(err: unknown, title = "Could not save") {
  toast.add({ type: "error", title, description: problemMessage(err) })
}

export function copyText(value: string) {
  void navigator.clipboard?.writeText(value)
  toast.add({ type: "success", title: "Copied" })
}

export function CopyField({
  value,
  className,
}: {
  value: string
  className?: string
}) {
  return (
    <InputGroup className={className}>
      <InputGroupInput readOnly value={value} className="font-mono text-xs" />
      <InputGroupAddon align="inline-end">
        <InputGroupButton
          size="xs"
          aria-label="Copy"
          onClick={() => copyText(value)}
        >
          <CopyIcon /> Copy
        </InputGroupButton>
      </InputGroupAddon>
    </InputGroup>
  )
}

export function Snippet({ title, value }: { title: string; value: string }) {
  return (
    <CodeBlock size="sm">
      <CodeBlockHeader>
        <CodeBlockTitle>{title}</CodeBlockTitle>
        <CodeBlockActions>
          <CodeBlockCopyButton value={value} />
        </CodeBlockActions>
      </CodeBlockHeader>
      <CodeBlockContent className="break-all whitespace-pre-wrap">
        {value}
      </CodeBlockContent>
    </CodeBlock>
  )
}

/** A secret the server shows only once (token, temporary password). */
export function ShownOnce({
  title,
  value,
  note,
}: {
  title: string
  value: string
  note: string
}) {
  return (
    <div className="grid gap-2">
      <Snippet title={title} value={value} />
      <Alert>
        <TriangleAlertIcon />
        <AlertTitle>Shown once</AlertTitle>
        <AlertDescription>{note}</AlertDescription>
      </Alert>
    </div>
  )
}

export function Confirm({
  open,
  onOpenChange,
  title,
  description,
  confirmLabel = "Confirm",
  destructive,
  onConfirm,
}: {
  open: boolean
  onOpenChange: (o: boolean) => void
  title: string
  description?: string
  confirmLabel?: string
  destructive?: boolean
  onConfirm: () => void
}) {
  return (
    <AlertDialog open={open} onOpenChange={onOpenChange}>
      <AlertDialogContent>
        <AlertDialogHeader>
          <AlertDialogTitle>{title}</AlertDialogTitle>
          {description ? (
            <AlertDialogDescription>{description}</AlertDialogDescription>
          ) : null}
        </AlertDialogHeader>
        <AlertDialogFooter>
          <AlertDialogCancel>Cancel</AlertDialogCancel>
          <AlertDialogAction
            variant={destructive ? "destructive" : "default"}
            onClick={onConfirm}
          >
            {confirmLabel}
          </AlertDialogAction>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  )
}

export function ProjectSelect({
  value,
  onChange,
  all,
  id,
}: {
  value: string
  onChange: (slug: string) => void
  all?: string
  id?: string
}) {
  const { projects } = useProjects()
  return (
    <NativeSelect
      id={id}
      value={value}
      onChange={(e) => onChange(e.target.value)}
    >
      {all ? <NativeSelectOption value="">{all}</NativeSelectOption> : null}
      {projects.map((p) => (
        <NativeSelectOption key={p.id} value={p.slug}>
          {p.slug}
        </NativeSelectOption>
      ))}
    </NativeSelect>
  )
}

export function ListSkeleton({ rows = 4 }: { rows?: number }) {
  return (
    <div className="grid gap-2">
      {Array.from({ length: rows }, (_, i) => (
        <Skeleton key={i} className="h-10 w-full" />
      ))}
    </div>
  )
}

export function EmptyNote({
  title,
  description,
}: {
  title: string
  description?: string
}) {
  return (
    <Empty className="border">
      <EmptyHeader>
        <EmptyTitle>{title}</EmptyTitle>
        {description ? (
          <EmptyDescription>{description}</EmptyDescription>
        ) : null}
      </EmptyHeader>
    </Empty>
  )
}

export function AgentBadge() {
  return (
    <Badge variant="secondary" className="gap-1">
      <BotIcon /> agent
    </Badge>
  )
}

export function NeedsProject() {
  return (
    <EmptyNote
      title="No projects yet"
      description="Create a project first (Projects & DSN)."
    />
  )
}

/** Keep a slug choice that exists; default to the first project. */
export function useProjectChoice(preferred?: string) {
  const { projects, isLoading } = useProjects()
  const [picked, setPicked] = React.useState(preferred ?? "")
  const slug = projects.some((p) => p.slug === picked)
    ? picked
    : (projects[0]?.slug ?? "")
  return { slug, setSlug: setPicked, projects, isLoading }
}

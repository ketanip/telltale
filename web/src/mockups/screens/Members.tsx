import * as React from "react"
import { MoreHorizontalIcon, PlusIcon, TriangleAlertIcon } from "lucide-react"

import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { Avatar, AvatarFallback } from "@/components/ui/avatar"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import {
  CodeBlock,
  CodeBlockActions,
  CodeBlockContent,
  CodeBlockCopyButton,
  CodeBlockHeader,
  CodeBlockTitle,
} from "@/components/ui/code-block"
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { Field, FieldGroup, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { NativeSelect, NativeSelectOption } from "@/components/ui/native-select"
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table"
import { PageHeader } from "../bits"
import { ReauthDialog } from "../Reauth"

type Member = {
  username: string
  name: string
  role: "admin" | "member"
  tfa: boolean
  last: string
  status: "active" | "must change password"
}

const members: Member[] = [
  {
    username: "alex.kim",
    name: "Alex Kim",
    role: "admin",
    tfa: true,
    last: "today, 09:12",
    status: "active",
  },
  {
    username: "riya.shah",
    name: "Riya Shah",
    role: "admin",
    tfa: true,
    last: "yesterday, 17:40",
    status: "active",
  },
  {
    username: "sam.park",
    name: "Sam Park",
    role: "member",
    tfa: false,
    last: "28 Nov, 11:03",
    status: "active",
  },
  {
    username: "jo.lee",
    name: "Jo Lee",
    role: "member",
    tfa: true,
    last: "26 Nov, 08:55",
    status: "active",
  },
  {
    username: "dev.rao",
    name: "Dev Rao",
    role: "member",
    tfa: false,
    last: "never",
    status: "must change password",
  },
]

const initials = (n: string) =>
  n
    .split(" ")
    .map((w) => w[0])
    .join("")

function TempPassword({ value, title }: { value: string; title: string }) {
  return (
    <div className="grid gap-2">
      <CodeBlock size="sm">
        <CodeBlockHeader>
          <CodeBlockTitle>{title}</CodeBlockTitle>
          <CodeBlockActions>
            <CodeBlockCopyButton value={value} />
          </CodeBlockActions>
        </CodeBlockHeader>
        <CodeBlockContent>{value}</CodeBlockContent>
      </CodeBlock>
      <Alert>
        <TriangleAlertIcon />
        <AlertTitle>Shown once</AlertTitle>
        <AlertDescription>
          Give it to them privately. They must change it at first sign-in.
        </AlertDescription>
      </Alert>
    </div>
  )
}

function AddMemberDialog({
  open,
  onOpenChange,
}: {
  open: boolean
  onOpenChange: (o: boolean) => void
}) {
  const [created, setCreated] = React.useState(false)
  return (
    <Dialog
      open={open}
      onOpenChange={(o) => {
        if (o) setCreated(false)
        onOpenChange(o)
      }}
    >
      <DialogContent className="sm:max-w-md">
        <DialogHeader>
          <DialogTitle>Add member</DialogTitle>
          <DialogDescription>
            Creates an account with a temporary password.
          </DialogDescription>
        </DialogHeader>
        <FieldGroup>
          <Field>
            <FieldLabel htmlFor="m-user">Username</FieldLabel>
            <Input id="m-user" defaultValue="mia.chen" disabled={created} />
          </Field>
          <Field>
            <FieldLabel htmlFor="m-name">Display name</FieldLabel>
            <Input id="m-name" defaultValue="Mia Chen" disabled={created} />
          </Field>
          <Field>
            <FieldLabel htmlFor="m-role">Role</FieldLabel>
            <NativeSelect id="m-role" defaultValue="member" disabled={created}>
              <NativeSelectOption value="member">
                member (triage and fix issues)
              </NativeSelectOption>
              <NativeSelectOption value="admin">
                admin (manage members, tokens, settings)
              </NativeSelectOption>
            </NativeSelect>
          </Field>
        </FieldGroup>
        {created ? (
          <TempPassword
            value="mango-frost-piano-83"
            title="Temporary password"
          />
        ) : null}
        <DialogFooter>
          {created ? (
            <Button onClick={() => onOpenChange(false)}>Done</Button>
          ) : (
            <>
              <Button variant="outline" onClick={() => onOpenChange(false)}>
                Cancel
              </Button>
              <Button onClick={() => setCreated(true)}>Create member</Button>
            </>
          )}
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

type RowAction = "reset-pw" | "reset-2fa" | "role" | "deactivate"

const actionText: Record<RowAction, string> = {
  "reset-pw": "reset a password",
  "reset-2fa": "reset two-factor authentication",
  role: "change a role",
  deactivate: "deactivate a member",
}

export function MembersScreen() {
  const [add, setAdd] = React.useState(false)
  const [pending, setPending] = React.useState<{
    action: RowAction
    m: Member
  } | null>(null)
  const [result, setResult] = React.useState<{
    action: RowAction
    m: Member
  } | null>(null)

  const items: [RowAction, string][] = [
    ["reset-pw", "Reset password"],
    ["reset-2fa", "Reset 2FA"],
    ["role", "Change role"],
    ["deactivate", "Deactivate"],
  ]

  return (
    <>
      <PageHeader
        title="Members"
        description="Who can sign in to this install. Admins only."
      >
        <Badge variant="outline">2FA required for everyone (hipaa)</Badge>
        <Button size="sm" onClick={() => setAdd(true)}>
          <PlusIcon /> Add member
        </Button>
      </PageHeader>

      <Table>
        <TableHeader>
          <TableRow>
            <TableHead>Member</TableHead>
            <TableHead>Role</TableHead>
            <TableHead>2FA</TableHead>
            <TableHead>Last sign-in</TableHead>
            <TableHead>Status</TableHead>
            <TableHead className="w-10" />
          </TableRow>
        </TableHeader>
        <TableBody>
          {members.map((m) => (
            <TableRow key={m.username}>
              <TableCell>
                <div className="flex items-center gap-2">
                  <Avatar className="size-6">
                    <AvatarFallback className="text-[10px]">
                      {initials(m.name)}
                    </AvatarFallback>
                  </Avatar>
                  <div className="leading-tight">
                    <div className="font-medium">{m.name}</div>
                    <div className="text-xs text-muted-foreground">
                      {m.username}
                    </div>
                  </div>
                </div>
              </TableCell>
              <TableCell>
                <Badge variant={m.role === "admin" ? "default" : "secondary"}>
                  {m.role}
                </Badge>
              </TableCell>
              <TableCell>
                <Badge variant={m.tfa ? "secondary" : "destructive"}>
                  {m.tfa ? "2FA on" : "2FA off"}
                </Badge>
              </TableCell>
              <TableCell className="text-muted-foreground">{m.last}</TableCell>
              <TableCell>
                <Badge
                  variant={m.status === "active" ? "outline" : "secondary"}
                >
                  {m.status}
                </Badge>
              </TableCell>
              <TableCell>
                <DropdownMenu>
                  <DropdownMenuTrigger
                    render={
                      <Button
                        variant="ghost"
                        size="icon-sm"
                        aria-label={`Actions for ${m.name}`}
                      />
                    }
                  >
                    <MoreHorizontalIcon />
                  </DropdownMenuTrigger>
                  <DropdownMenuContent align="end" className="w-56">
                    <DropdownMenuGroup>
                      <DropdownMenuLabel>
                        Needs re-authentication
                      </DropdownMenuLabel>
                      <DropdownMenuSeparator />
                      {items.map(([a, label]) => (
                        <DropdownMenuItem
                          key={a}
                          variant={
                            a === "deactivate" ? "destructive" : "default"
                          }
                          onClick={() => setPending({ action: a, m })}
                        >
                          {label}
                        </DropdownMenuItem>
                      ))}
                    </DropdownMenuGroup>
                  </DropdownMenuContent>
                </DropdownMenu>
              </TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>

      {add ? <AddMemberDialog open onOpenChange={setAdd} /> : null}
      <ReauthDialog
        open={pending !== null}
        onOpenChange={(o) => {
          if (!o) setPending(null)
        }}
        action={
          pending ? `${actionText[pending.action]} for ${pending.m.name}` : ""
        }
        onConfirm={() => setResult(pending)}
      />
      <Dialog
        open={result !== null}
        onOpenChange={(o) => {
          if (!o) setResult(null)
        }}
      >
        <DialogContent className="sm:max-w-md">
          <DialogHeader>
            <DialogTitle>
              {result?.action === "reset-pw"
                ? `New temporary password for ${result.m.name}`
                : result?.action === "reset-2fa"
                  ? "Two-factor authentication reset"
                  : result?.action === "role"
                    ? "Role changed"
                    : "Member deactivated"}
            </DialogTitle>
            <DialogDescription>
              Logged in the activity log with your name.
            </DialogDescription>
          </DialogHeader>
          {result?.action === "reset-pw" ? (
            <TempPassword
              value="plum-river-ladder-29"
              title="Temporary password"
            />
          ) : (
            <p className="text-sm">
              {result?.action === "reset-2fa"
                ? `${result.m.name} must set up 2FA again at next sign-in.`
                : result?.action === "role"
                  ? `${result.m.name} is now ${result.m.role === "admin" ? "member" : "admin"}.`
                  : `${result?.m.name} can no longer sign in. Their history stays.`}
            </p>
          )}
          <DialogFooter>
            <Button onClick={() => setResult(null)}>Done</Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </>
  )
}

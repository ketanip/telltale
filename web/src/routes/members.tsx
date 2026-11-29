import * as React from "react"
import { useMutation, useQuery } from "@tanstack/react-query"
import { MoreHorizontalIcon, PlusIcon } from "lucide-react"

import type { User } from "@/api"
import {
  createMemberMutation,
  deactivateMemberMutation,
  getOrgOptions,
  listMembersOptions,
  reactivateMemberMutation,
  resetMember2FaMutation,
  resetMemberPasswordMutation,
  updateMemberMutation,
} from "@/api/@tanstack/react-query.gen"
import {
  ago,
  Confirm,
  EmptyNote,
  ListSkeleton,
  ok,
  ShownOnce,
  useRefresh,
} from "@/components/app/bits"
import { PageHeader } from "@/components/app/page-header"
import { Avatar, AvatarFallback } from "@/components/ui/avatar"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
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
import { initials, useIsAdmin, useWhoami } from "@/lib/auth"

function AddMemberDialog({ onClose }: { onClose: () => void }) {
  const refresh = useRefresh()
  const [username, setUsername] = React.useState("")
  const [display, setDisplay] = React.useState("")
  const [email, setEmail] = React.useState("")
  const [role, setRole] = React.useState<"admin" | "member">("member")
  const [temp, setTemp] = React.useState<string | null>(null)
  const m = useMutation({
    ...createMemberMutation(),
    onSuccess: (r) => {
      setTemp(r.temporary_password)
      refresh()
    },
  })
  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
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
            <Input
              id="m-user"
              value={username}
              disabled={temp !== null}
              onChange={(e) => setUsername(e.target.value)}
              placeholder="mia.chen"
            />
          </Field>
          <Field>
            <FieldLabel htmlFor="m-name">Display name</FieldLabel>
            <Input
              id="m-name"
              value={display}
              disabled={temp !== null}
              onChange={(e) => setDisplay(e.target.value)}
              placeholder="Mia Chen"
            />
          </Field>
          <Field>
            <FieldLabel htmlFor="m-email">Email (optional)</FieldLabel>
            <Input
              id="m-email"
              type="email"
              value={email}
              disabled={temp !== null}
              onChange={(e) => setEmail(e.target.value)}
            />
          </Field>
          <Field>
            <FieldLabel htmlFor="m-role">Role</FieldLabel>
            <NativeSelect
              id="m-role"
              value={role}
              disabled={temp !== null}
              onChange={(e) => setRole(e.target.value as "admin" | "member")}
            >
              <NativeSelectOption value="member">
                member (triage and fix issues)
              </NativeSelectOption>
              <NativeSelectOption value="admin">
                admin (manage members, tokens, settings)
              </NativeSelectOption>
            </NativeSelect>
          </Field>
        </FieldGroup>
        {temp ? (
          <ShownOnce
            title="Temporary password"
            value={temp}
            note="Give it to them privately. They must change it at first sign-in."
          />
        ) : null}
        <DialogFooter>
          {temp ? (
            <Button onClick={onClose}>Done</Button>
          ) : (
            <>
              <Button variant="outline" onClick={onClose}>
                Cancel
              </Button>
              <Button
                disabled={!username || m.isPending}
                onClick={() =>
                  m.mutate({
                    body: {
                      username,
                      display_name: display || undefined,
                      email: email || undefined,
                      role,
                    },
                  })
                }
              >
                Create member
              </Button>
            </>
          )}
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

type RowAction = "reset-pw" | "reset-2fa" | "role" | "deactivate" | "reactivate"

const confirmText: Record<RowAction, [string, string]> = {
  "reset-pw": [
    "Reset password?",
    "A new temporary password is created and all their sessions end.",
  ],
  "reset-2fa": [
    "Reset two-factor authentication?",
    "They must set up 2FA again at next sign-in.",
  ],
  role: ["Change role?", ""],
  deactivate: [
    "Deactivate this member?",
    "They can no longer sign in and their tokens stop working. Their history stays.",
  ],
  reactivate: ["Reactivate this member?", "They can sign in again."],
}

export function MembersPage() {
  const refresh = useRefresh()
  const isAdmin = useIsAdmin()
  const me = useWhoami()?.user
  const org = useQuery({
    ...getOrgOptions(),
    meta: { silent: true },
    enabled: isAdmin,
  })
  const list = useQuery(listMembersOptions())
  const [add, setAdd] = React.useState(false)
  const [pending, setPending] = React.useState<{
    action: RowAction
    u: User
  } | null>(null)
  const [temp, setTemp] = React.useState<{ u: User; pw: string } | null>(null)
  const done = (t: string) => () => {
    ok(t)
    refresh()
  }
  const resetPw = useMutation({
    ...resetMemberPasswordMutation(),
    onSuccess: (r, v) => {
      refresh()
      const u = list.data?.members?.find((x) => x.id === v.path.user_id)
      if (u) setTemp({ u, pw: r.temporary_password })
    },
  })
  const reset2fa = useMutation({
    ...resetMember2FaMutation(),
    onSuccess: done("2FA reset"),
  })
  const update = useMutation({
    ...updateMemberMutation(),
    onSuccess: done("Role changed"),
  })
  const deactivate = useMutation({
    ...deactivateMemberMutation(),
    onSuccess: done("Member deactivated"),
  })
  const reactivate = useMutation({
    ...reactivateMemberMutation(),
    onSuccess: done("Member reactivated"),
  })

  if (!isAdmin)
    return (
      <>
        <PageHeader
          title="Members"
          description="Who can sign in to this install."
        />
        <EmptyNote
          title="Admins only"
          description="Ask an admin to manage members."
        />
      </>
    )

  const run = () => {
    if (!pending) return
    const path = { user_id: pending.u.id }
    switch (pending.action) {
      case "reset-pw":
        return resetPw.mutate({ path })
      case "reset-2fa":
        return reset2fa.mutate({ path })
      case "role":
        return update.mutate({
          path,
          body: { role: pending.u.role === "admin" ? "member" : "admin" },
        })
      case "deactivate":
        return deactivate.mutate({ path })
      case "reactivate":
        return reactivate.mutate({ path })
    }
  }
  const items = (u: User): [RowAction, string][] => [
    ["reset-pw", "Reset password"],
    ["reset-2fa", "Reset 2FA"],
    ["role", u.role === "admin" ? "Make member" : "Make admin"],
    u.active ? ["deactivate", "Deactivate"] : ["reactivate", "Reactivate"],
  ]
  return (
    <>
      <PageHeader
        title="Members"
        description="Who can sign in to this install. Admins only."
      >
        {org.data?.require_2fa ? (
          <Badge variant="outline">2FA required for everyone</Badge>
        ) : null}
        <Button size="sm" onClick={() => setAdd(true)}>
          <PlusIcon /> Add member
        </Button>
      </PageHeader>
      {list.isLoading ? (
        <ListSkeleton />
      ) : (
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
            {(list.data?.members ?? []).map((u) => (
              <TableRow key={u.id}>
                <TableCell>
                  <div className="flex items-center gap-2">
                    <Avatar className="size-6">
                      <AvatarFallback className="text-[10px]">
                        {initials(u.display_name || u.username)}
                      </AvatarFallback>
                    </Avatar>
                    <div className="leading-tight">
                      <div className="font-medium">
                        {u.display_name || u.username}
                        {u.id === me?.id ? " (you)" : ""}
                      </div>
                      <div className="text-xs text-muted-foreground">
                        {u.username}
                      </div>
                    </div>
                  </div>
                </TableCell>
                <TableCell>
                  <Badge variant={u.role === "admin" ? "default" : "secondary"}>
                    {u.role}
                  </Badge>
                </TableCell>
                <TableCell>
                  <Badge variant={u.totp_enabled ? "secondary" : "destructive"}>
                    {u.totp_enabled ? "2FA on" : "2FA off"}
                  </Badge>
                </TableCell>
                <TableCell className="text-muted-foreground">
                  {ago(u.last_sign_in_at)}
                </TableCell>
                <TableCell>
                  <Badge variant="outline">
                    {!u.active
                      ? "deactivated"
                      : u.must_change_password
                        ? "must change password"
                        : "active"}
                  </Badge>
                </TableCell>
                <TableCell>
                  <DropdownMenu>
                    <DropdownMenuTrigger
                      render={
                        <Button
                          variant="ghost"
                          size="icon-sm"
                          aria-label={`Actions for ${u.username}`}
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
                        {items(u).map(([a, label]) => (
                          <DropdownMenuItem
                            key={a}
                            variant={
                              a === "deactivate" ? "destructive" : "default"
                            }
                            onClick={() => setPending({ action: a, u })}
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
      )}
      {add ? <AddMemberDialog onClose={() => setAdd(false)} /> : null}
      <Confirm
        open={pending !== null}
        onOpenChange={(o) => !o && setPending(null)}
        title={
          pending
            ? `${confirmText[pending.action][0].replace("?", "")} for ${pending.u.display_name || pending.u.username}?`
            : ""
        }
        description={
          pending?.action === "role"
            ? `${pending.u.display_name || pending.u.username} becomes ${pending.u.role === "admin" ? "a member" : "an admin"}.`
            : pending
              ? confirmText[pending.action][1]
              : ""
        }
        destructive={pending?.action === "deactivate"}
        onConfirm={run}
      />
      <Dialog open={temp !== null} onOpenChange={(o) => !o && setTemp(null)}>
        <DialogContent className="sm:max-w-md">
          <DialogHeader>
            <DialogTitle>
              New temporary password for{" "}
              {temp?.u.display_name || temp?.u.username}
            </DialogTitle>
            <DialogDescription>
              Logged in the activity log with your name.
            </DialogDescription>
          </DialogHeader>
          {temp ? (
            <ShownOnce
              title="Temporary password"
              value={temp.pw}
              note="Give it to them privately. They must change it at first sign-in."
            />
          ) : null}
          <DialogFooter>
            <Button onClick={() => setTemp(null)}>Done</Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </>
  )
}

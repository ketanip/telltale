import {
  DatabaseBackupIcon,
  HistoryIcon,
  PlusIcon,
  ShieldCheckIcon,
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
import { Table, TableBody, TableCell, TableRow } from "@/components/ui/table"
import { PageHeader } from "../bits"

const members = [
  { name: "Alex Kim", email: "alex@example.com", role: "admin" },
  { name: "Riya Shah", email: "riya@example.com", role: "member" },
  { name: "Sam Park", email: "sam@example.com", role: "member" },
]

export function SettingsScreen() {
  return (
    <>
      <PageHeader
        title="Settings"
        description="Members, backups and retention. Tokens now live under Tokens."
      />

      <div className="grid gap-4 md:grid-cols-4">
        <Card size="sm">
          <CardHeader>
            <CardDescription className="flex items-center gap-2">
              <DatabaseBackupIcon className="size-4" /> Backups (Litestream →
              S3)
            </CardDescription>
            <CardTitle>Replicating · 2 s behind</CardTitle>
          </CardHeader>
          <CardContent className="text-xs text-muted-foreground">
            Last daily snapshot 02:00 · restore to any second in the last 7 days
          </CardContent>
        </Card>
        <Card size="sm">
          <CardHeader>
            <CardDescription className="flex items-center gap-2">
              <ShieldCheckIcon className="size-4" /> Backup verification
            </CardDescription>
            <CardTitle>Last check 03:10 · integrity ok</CardTitle>
          </CardHeader>
          <CardContent className="text-xs text-muted-foreground">
            Restore test runs nightly against a scratch copy
          </CardContent>
        </Card>
        <Card size="sm">
          <CardHeader>
            <CardDescription>Database</CardDescription>
            <CardTitle>1.8 GB · 4.1 M events</CardTitle>
          </CardHeader>
          <CardContent className="text-xs text-muted-foreground">
            Retention: 30 days of events, issues kept forever
          </CardContent>
        </Card>
        <Card size="sm">
          <CardHeader>
            <CardDescription>Ingest</CardDescription>
            <CardTitle>12 events/s · 0 dropped</CardTitle>
          </CardHeader>
          <CardContent className="text-xs text-muted-foreground">
            Queue 3% full · 18,402 filtered this week
          </CardContent>
        </Card>
      </div>

      <Card size="sm">
        <CardHeader className="flex flex-row items-center justify-between">
          <div>
            <CardTitle>Activity log</CardTitle>
            <CardDescription>
              Every change by people, agents and the system is recorded and kept
              for the retention set in Organisation.
            </CardDescription>
          </div>
          <Button size="sm" variant="outline" render={<a href="#/activity" />}>
            <HistoryIcon /> Open activity log
          </Button>
        </CardHeader>
      </Card>

      <Card size="sm">
        <CardHeader className="flex flex-row items-center justify-between">
          <div>
            <CardTitle>Members</CardTitle>
            <CardDescription>
              One organisation; admins manage projects, keys and channels.
            </CardDescription>
          </div>
          <Button size="sm" variant="outline">
            <PlusIcon /> Invite
          </Button>
        </CardHeader>
        <CardContent>
          <Table>
            <TableBody>
              {members.map((m) => (
                <TableRow key={m.email}>
                  <TableCell className="font-medium">{m.name}</TableCell>
                  <TableCell className="text-muted-foreground">
                    {m.email}
                  </TableCell>
                  <TableCell>
                    <Badge
                      variant={m.role === "admin" ? "default" : "secondary"}
                    >
                      {m.role}
                    </Badge>
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </CardContent>
      </Card>
    </>
  )
}

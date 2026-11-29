import { Link } from "@tanstack/react-router"
import {
  Building2Icon,
  DatabaseBackupIcon,
  HistoryIcon,
  ScaleIcon,
  UsersIcon,
} from "lucide-react"

import { PageHeader } from "@/components/app/page-header"
import { Button } from "@/components/ui/button"
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/components/ui/card"
import { Org } from "@/routes/settings-org"

const links = [
  {
    to: "/org",
    icon: Building2Icon,
    title: "Organisation",
    text: "Name, retention, throttle, 2FA and branding.",
  },
  {
    to: "/members",
    icon: UsersIcon,
    title: "Members",
    text: "Add people, change roles, reset passwords.",
  },
  {
    to: "/data-mode",
    icon: ScaleIcon,
    title: "Data mode",
    text: "Scrubbing and compliance defaults (read-only).",
  },
  {
    to: "/activity",
    icon: HistoryIcon,
    title: "Activity log",
    text: "Every change by people, agents and the system.",
  },
] as const

export function SettingsPage() {
  return (
    <>
      <PageHeader
        title="Settings"
        description="Members, retention and where to find each setting."
      />
      <div className="grid gap-4 md:grid-cols-2">
        {links.map((l) => (
          <Card size="sm" key={l.to}>
            <CardHeader>
              <CardTitle className="flex items-center gap-2">
                <l.icon className="size-4" /> {l.title}
              </CardTitle>
              <CardDescription>{l.text}</CardDescription>
            </CardHeader>
            <CardContent>
              <Button variant="outline" size="sm" render={<Link to={l.to} />}>
                Open
              </Button>
            </CardContent>
          </Card>
        ))}
        <Card size="sm" className="md:col-span-2">
          <CardHeader>
            <CardTitle className="flex items-center gap-2">
              <DatabaseBackupIcon className="size-4" /> Backups and storage
            </CardTitle>
            <CardDescription>
              Backup status, database size and ingest rate are not in the
              management API yet. Use <code>telltale doctor</code> on the server
              for now.
            </CardDescription>
          </CardHeader>
          <CardContent>
            <Org />
          </CardContent>
        </Card>
      </div>
    </>
  )
}

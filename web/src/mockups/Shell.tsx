import * as React from "react"
import {
  ActivityIcon,
  BellIcon,
  BotIcon,
  BugIcon,
  Building2Icon,
  LogOutIcon,
  ScaleIcon,
  UserIcon,
  UsersIcon,
  HistoryIcon,
  KeyRoundIcon,
  FolderIcon,
  MegaphoneIcon,
  MoonIcon,
  RocketIcon,
  SearchIcon,
  SettingsIcon,
  SunIcon,
  TimerIcon,
} from "lucide-react"

import { useTheme } from "@/components/theme-provider"
import { Avatar, AvatarFallback } from "@/components/ui/avatar"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import {
  CommandDialog,
  CommandEmpty,
  CommandGroup,
  CommandInput,
  CommandItem,
  CommandList,
  CommandShortcut,
} from "@/components/ui/command"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { Kbd } from "@/components/ui/kbd"
import { Separator } from "@/components/ui/separator"
import {
  Sidebar,
  SidebarContent,
  SidebarFooter,
  SidebarGroup,
  SidebarGroupContent,
  SidebarGroupLabel,
  SidebarHeader,
  SidebarInset,
  SidebarMenu,
  SidebarMenuBadge,
  SidebarMenuButton,
  SidebarMenuItem,
  SidebarProvider,
  SidebarTrigger,
} from "@/components/ui/sidebar"
import { TooltipProvider } from "@/components/ui/tooltip"
import { issues, projects } from "./data"

export type Route = { screen: string; param?: string }

export function parseRoute(hash: string): Route {
  const [, screen = "issues", param] = hash.replace(/^#/, "").split("/")
  return { screen, param }
}

export function go(path: string) {
  window.location.hash = path
}

const nav = [
  {
    screen: "issues",
    label: "Issues",
    icon: BugIcon,
    badge: issues.filter(
      (i) => i.status !== "resolved" && i.status !== "ignored"
    ).length,
  },
  { screen: "releases", label: "Releases", icon: RocketIcon },
  { screen: "monitors", label: "Monitors", icon: TimerIcon, badge: 3 },
  { screen: "alerts", label: "Alerts", icon: BellIcon },
  { screen: "channels", label: "Notification channels", icon: MegaphoneIcon },
]

const settings = [
  { screen: "projects", label: "Projects & DSN", icon: FolderIcon },
  { screen: "org", label: "Organisation", icon: Building2Icon },
  { screen: "members", label: "Members", icon: UsersIcon },
  { screen: "compliance", label: "Data mode", icon: ScaleIcon },
  { screen: "tokens", label: "Tokens", icon: KeyRoundIcon },
  { screen: "agents", label: "Connect an agent", icon: BotIcon },
  { screen: "activity", label: "Activity log", icon: HistoryIcon },
  { screen: "settings", label: "Settings", icon: SettingsIcon },
]

export function Shell({
  route,
  children,
}: {
  route: Route
  children: React.ReactNode
}) {
  const [open, setOpen] = React.useState(false)
  const { theme, setTheme } = useTheme()

  React.useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "k" && (e.metaKey || e.ctrlKey)) {
        e.preventDefault()
        setOpen((o) => !o)
      }
    }
    window.addEventListener("keydown", onKey)
    return () => window.removeEventListener("keydown", onKey)
  }, [])

  const run = (path: string) => {
    setOpen(false)
    go(path)
  }

  return (
    <TooltipProvider>
      <SidebarProvider>
        <Sidebar collapsible="icon">
          <SidebarHeader>
            <SidebarMenu>
              <SidebarMenuItem>
                <SidebarMenuButton size="lg" render={<a href="#/issues" />}>
                  <div className="flex size-8 items-center justify-center bg-primary text-primary-foreground">
                    <ActivityIcon className="size-4" />
                  </div>
                  <div className="grid flex-1 text-left leading-tight">
                    <span className="font-semibold">Telltale</span>
                    <span className="text-xs text-muted-foreground">
                      Example Org
                    </span>
                  </div>
                </SidebarMenuButton>
              </SidebarMenuItem>
            </SidebarMenu>
          </SidebarHeader>
          <SidebarContent>
            <SidebarGroup>
              <SidebarGroupLabel>Monitor</SidebarGroupLabel>
              <SidebarGroupContent>
                <SidebarMenu>
                  {nav.map((n) => (
                    <SidebarMenuItem key={n.screen}>
                      <SidebarMenuButton
                        isActive={route.screen === n.screen}
                        tooltip={n.label}
                        render={<a href={`#/${n.screen}`} />}
                      >
                        <n.icon />
                        <span>{n.label}</span>
                      </SidebarMenuButton>
                      {n.badge ? (
                        <SidebarMenuBadge>{n.badge}</SidebarMenuBadge>
                      ) : null}
                    </SidebarMenuItem>
                  ))}
                </SidebarMenu>
              </SidebarGroupContent>
            </SidebarGroup>
            <SidebarGroup>
              <SidebarGroupLabel>Configure</SidebarGroupLabel>
              <SidebarGroupContent>
                <SidebarMenu>
                  {settings.map((n) => (
                    <SidebarMenuItem key={n.screen}>
                      <SidebarMenuButton
                        isActive={route.screen === n.screen}
                        tooltip={n.label}
                        render={
                          <a
                            href={`#/${n.screen === "agents" ? "agents/connect" : n.screen}`}
                          />
                        }
                      >
                        <n.icon />
                        <span>{n.label}</span>
                      </SidebarMenuButton>
                    </SidebarMenuItem>
                  ))}
                </SidebarMenu>
              </SidebarGroupContent>
            </SidebarGroup>
          </SidebarContent>
          <SidebarFooter>
            <SidebarMenu>
              <SidebarMenuItem>
                <DropdownMenu>
                  <DropdownMenuTrigger render={<SidebarMenuButton size="lg" />}>
                    <Avatar className="size-8">
                      <AvatarFallback>AK</AvatarFallback>
                    </Avatar>
                    <div className="grid flex-1 text-left leading-tight">
                      <span className="text-sm font-medium">Alex Kim</span>
                      <span className="text-xs text-muted-foreground">
                        admin
                      </span>
                    </div>
                  </DropdownMenuTrigger>
                  <DropdownMenuContent
                    side="top"
                    align="start"
                    className="w-56"
                  >
                    <DropdownMenuItem onClick={() => go("/account")}>
                      <UserIcon /> My account
                    </DropdownMenuItem>
                    <DropdownMenuSeparator />
                    <DropdownMenuItem onClick={() => go("/signin")}>
                      <LogOutIcon /> Sign out
                    </DropdownMenuItem>
                  </DropdownMenuContent>
                </DropdownMenu>
              </SidebarMenuItem>
            </SidebarMenu>
          </SidebarFooter>
        </Sidebar>

        <SidebarInset>
          <header className="sticky top-0 z-10 flex h-12 items-center gap-2 border-b bg-background px-3">
            <SidebarTrigger />
            <Separator orientation="vertical" className="h-5" />
            <Badge variant="outline">production</Badge>
            <div className="flex-1" />
            <Button
              variant="outline"
              size="sm"
              onClick={() => setOpen(true)}
              className="w-80 justify-start text-muted-foreground"
            >
              <SearchIcon />
              Search issues, projects, commands…
              <Kbd className="ml-auto">⌘K</Kbd>
            </Button>
            <Button
              variant="ghost"
              size="icon"
              aria-label="Toggle theme"
              onClick={() => setTheme(theme === "dark" ? "light" : "dark")}
            >
              {theme === "dark" ? <SunIcon /> : <MoonIcon />}
            </Button>
          </header>
          <div className="flex flex-col gap-6 p-6">{children}</div>
        </SidebarInset>

        <CommandDialog open={open} onOpenChange={setOpen}>
          <CommandInput placeholder="Type a command or search…" />
          <CommandList>
            <CommandEmpty>No results.</CommandEmpty>
            <CommandGroup heading="Issues">
              {issues.slice(0, 4).map((i) => (
                <CommandItem key={i.id} onSelect={() => run(`/issue/${i.id}`)}>
                  <BugIcon />
                  <span className="truncate">{i.title}</span>
                  <CommandShortcut>{i.id}</CommandShortcut>
                </CommandItem>
              ))}
            </CommandGroup>
            <CommandGroup heading="Go to">
              {[...nav, ...settings].map((n) => (
                <CommandItem
                  key={n.screen}
                  onSelect={() =>
                    run(
                      `/${n.screen === "agents" ? "agents/connect" : n.screen}`
                    )
                  }
                >
                  <n.icon />
                  {n.label}
                </CommandItem>
              ))}
            </CommandGroup>
            <CommandGroup heading="Projects">
              {projects.map((p) => (
                <CommandItem key={p.slug} onSelect={() => run(`/issues`)}>
                  <FolderIcon />
                  {p.slug}
                </CommandItem>
              ))}
            </CommandGroup>
            <CommandGroup heading="Actions">
              <CommandItem onSelect={() => run("/channels")}>
                <MegaphoneIcon />
                Add a notification channel
              </CommandItem>
              <CommandItem onSelect={() => run("/monitors")}>
                <TimerIcon />
                Create a cron monitor
              </CommandItem>
              <CommandItem onSelect={() => run("/account")}>
                <UserIcon />
                My account
              </CommandItem>
              <CommandItem onSelect={() => run("/projects")}>
                <FolderIcon />
                Show DSN for a project
              </CommandItem>
            </CommandGroup>
          </CommandList>
        </CommandDialog>
      </SidebarProvider>
    </TooltipProvider>
  )
}

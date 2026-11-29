import * as React from "react"
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query"
import { Link, Outlet, useLocation, useNavigate } from "@tanstack/react-router"
import {
  BellIcon,
  BotIcon,
  BugIcon,
  Building2Icon,
  FolderIcon,
  HistoryIcon,
  KeyRoundIcon,
  LogOutIcon,
  MegaphoneIcon,
  MoonIcon,
  RocketIcon,
  ScaleIcon,
  SearchIcon,
  SettingsIcon,
  SunIcon,
  TimerIcon,
  UserIcon,
  UsersIcon,
} from "lucide-react"

import {
  countIssuesOptions,
  listProjectsOptions,
  signOutMutation,
} from "@/api/@tanstack/react-query.gen"
import { BrandLogo } from "@/components/app/auth-frame"
import { useTheme } from "@/components/theme-provider"
import { Avatar, AvatarFallback } from "@/components/ui/avatar"
import { Button } from "@/components/ui/button"
import {
  CommandDialog,
  CommandEmpty,
  CommandGroup,
  CommandInput,
  CommandItem,
  CommandList,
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
import { initials, useWhoami } from "@/lib/auth"
import { useBranding } from "@/lib/branding"

type NavItem = {
  to: string
  label: string
  icon: React.ComponentType<React.ComponentProps<"svg">>
}

const monitor: NavItem[] = [
  { to: "/issues", label: "Issues", icon: BugIcon },
  { to: "/releases", label: "Releases", icon: RocketIcon },
  { to: "/monitors", label: "Monitors", icon: TimerIcon },
  { to: "/alerts", label: "Alerts", icon: BellIcon },
  { to: "/channels", label: "Notification channels", icon: MegaphoneIcon },
]

const configure: NavItem[] = [
  { to: "/projects", label: "Projects & DSN", icon: FolderIcon },
  { to: "/org", label: "Organisation", icon: Building2Icon },
  { to: "/members", label: "Members", icon: UsersIcon },
  { to: "/data-mode", label: "Data mode", icon: ScaleIcon },
  { to: "/tokens", label: "Tokens", icon: KeyRoundIcon },
  { to: "/agents", label: "Agents", icon: BotIcon },
  { to: "/activity", label: "Activity log", icon: HistoryIcon },
  { to: "/settings", label: "Settings", icon: SettingsIcon },
]

export function AppShell() {
  const b = useBranding()
  const who = useWhoami()
  const { theme, setTheme } = useTheme()
  const { pathname } = useLocation()
  const navigate = useNavigate()
  const qc = useQueryClient()
  const [open, setOpen] = React.useState(false)

  const counts = useQuery({
    ...countIssuesOptions({ query: { query: "" } }),
    meta: { silent: true },
    refetchInterval: 30_000,
  })
  const projects = useQuery({
    ...listProjectsOptions(),
    meta: { silent: true },
  })

  const signOut = useMutation({
    ...signOutMutation(),
    onSettled: async () => {
      qc.clear()
      await navigate({ to: "/sign-in" })
    },
  })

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

  const go = (to: string, search?: Record<string, string>) => {
    setOpen(false)
    void navigate({ to, search })
  }
  const active = (to: string) =>
    pathname === to || pathname.startsWith(to + "/")
  const user = who?.user
  const badge = (to: string) =>
    to === "/issues" && counts.data?.unresolved ? counts.data.unresolved : 0

  return (
    <TooltipProvider>
      <SidebarProvider>
        <Sidebar collapsible="icon">
          <SidebarHeader>
            <SidebarMenu>
              <SidebarMenuItem>
                <SidebarMenuButton size="lg" render={<Link to="/issues" />}>
                  <BrandLogo className="size-8 shrink-0" />
                  <div className="grid flex-1 text-left leading-tight">
                    <span className="font-semibold">{b.app_name}</span>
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
                  {monitor.map((n) => (
                    <SidebarMenuItem key={n.to}>
                      <SidebarMenuButton
                        isActive={active(n.to)}
                        tooltip={n.label}
                        render={<Link to={n.to} />}
                      >
                        <n.icon />
                        <span>{n.label}</span>
                      </SidebarMenuButton>
                      {badge(n.to) ? (
                        <SidebarMenuBadge>{badge(n.to)}</SidebarMenuBadge>
                      ) : null}
                    </SidebarMenuItem>
                  ))}
                </SidebarMenu>
              </SidebarGroupContent>
            </SidebarGroup>
            {projects.data?.projects?.length ? (
              <SidebarGroup>
                <SidebarGroupLabel>Projects</SidebarGroupLabel>
                <SidebarGroupContent>
                  <SidebarMenu>
                    {projects.data.projects.map((p) => (
                      <SidebarMenuItem key={p.id}>
                        <SidebarMenuButton
                          tooltip={p.name}
                          render={
                            <Link to="/issues" search={{ project: p.slug }} />
                          }
                        >
                          <FolderIcon />
                          <span>{p.slug}</span>
                        </SidebarMenuButton>
                        {p.unresolved_issues ? (
                          <SidebarMenuBadge>
                            {p.unresolved_issues}
                          </SidebarMenuBadge>
                        ) : null}
                      </SidebarMenuItem>
                    ))}
                  </SidebarMenu>
                </SidebarGroupContent>
              </SidebarGroup>
            ) : null}
            <SidebarGroup>
              <SidebarGroupLabel>Configure</SidebarGroupLabel>
              <SidebarGroupContent>
                <SidebarMenu>
                  {configure.map((n) => (
                    <SidebarMenuItem key={n.to}>
                      <SidebarMenuButton
                        isActive={active(n.to)}
                        tooltip={n.label}
                        render={<Link to={n.to} />}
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
                      <AvatarFallback>
                        {initials(user?.display_name ?? user?.username ?? "")}
                      </AvatarFallback>
                    </Avatar>
                    <div className="grid flex-1 text-left leading-tight">
                      <span className="text-sm font-medium">
                        {user?.display_name || user?.username}
                      </span>
                      <span className="text-xs text-muted-foreground">
                        {user?.role}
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
                    <DropdownMenuItem onClick={() => signOut.mutate({})}>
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
            <div className="flex-1" />
            <Button
              variant="outline"
              size="sm"
              onClick={() => setOpen(true)}
              className="w-80 justify-start text-muted-foreground"
            >
              <SearchIcon />
              Go to a screen or project…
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
          <div className="flex flex-col gap-6 p-6">
            <Outlet />
          </div>
        </SidebarInset>

        <CommandDialog open={open} onOpenChange={setOpen}>
          <CommandInput placeholder="Type a command or search…" />
          <CommandList>
            <CommandEmpty>No results.</CommandEmpty>
            <CommandGroup heading="Go to">
              {[...monitor, ...configure].map((n) => (
                <CommandItem key={n.to} onSelect={() => go(n.to)}>
                  <n.icon />
                  {n.label}
                </CommandItem>
              ))}
            </CommandGroup>
            {projects.data?.projects?.length ? (
              <CommandGroup heading="Projects">
                {projects.data.projects.map((p) => (
                  <CommandItem
                    key={p.id}
                    onSelect={() => go("/issues", { project: p.slug })}
                  >
                    <FolderIcon />
                    {p.slug}
                  </CommandItem>
                ))}
              </CommandGroup>
            ) : null}
          </CommandList>
        </CommandDialog>
      </SidebarProvider>
    </TooltipProvider>
  )
}

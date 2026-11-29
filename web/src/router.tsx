import * as React from "react"
import { QueryClient } from "@tanstack/react-query"
import {
  createRootRouteWithContext,
  createRoute,
  createRouter,
  Outlet,
  redirect,
} from "@tanstack/react-router"

import type { WhoAmI } from "@/api"
import { AppShell } from "@/components/app/app-shell"
import { basePath } from "@/lib/api-client"
import { asProblem } from "@/lib/problem"
import { whoamiQuery } from "@/lib/auth"
import { MockupApp } from "@/mockups/MockupApp"
import { IssueDetailPage } from "@/routes/issue-detail"
import { IssuesPage, sorts, tabs, type IssuesSearch } from "@/routes/issues"
import { ChangePasswordPage, TwoFactorSetupPage } from "@/routes/restricted"
import { SignInPage } from "@/routes/sign-in"
import { StubPage } from "@/routes/stub"
import { AccountPage } from "@/routes/account"
import { ActivityPage } from "@/routes/activity"
import { AgentsPage } from "@/routes/agents"
import { AlertsPage } from "@/routes/alerts"
import { ChannelsPage } from "@/routes/channels"
import { DataModePage } from "@/routes/data-mode"
import { MembersPage } from "@/routes/members"
import { MonitorDetailPage, MonitorsPage } from "@/routes/monitors"
import { OrgPage } from "@/routes/org"
import { ProjectDetailPage, ProjectsPage } from "@/routes/projects"
import { ReleaseDetailPage, ReleasesPage } from "@/routes/releases"
import { SettingsPage } from "@/routes/settings"
import { TokensPage } from "@/routes/tokens"

type Ctx = { queryClient: QueryClient }

const root = createRootRouteWithContext<Ctx>()({ component: Outlet })

// Returns who is signed in, or null when nobody is (401).
async function session(qc: QueryClient): Promise<WhoAmI | null> {
  try {
    return await qc.ensureQueryData(whoamiQuery())
  } catch (err) {
    if (asProblem(err)?.status === 401) return null
    throw err
  }
}

const signIn = createRoute({
  getParentRoute: () => root,
  path: "/sign-in",
  validateSearch: (s: Record<string, unknown>): { redirect?: string } => ({
    redirect: typeof s.redirect === "string" ? s.redirect : undefined,
  }),
  beforeLoad: async ({ context }) => {
    const who = await session(context.queryClient)
    if (who) throw redirect({ to: "/issues" })
  },
  component: function SignIn() {
    return <SignInPage redirect={signIn.useSearch().redirect} />
  },
})

// Restricted sessions (docs/guides/api.md): only these two screens (and sign-out) are open to them.
const changePassword = createRoute({
  getParentRoute: () => root,
  path: "/change-password",
  beforeLoad: async ({ context }) => {
    const who = await session(context.queryClient)
    if (!who) throw redirect({ to: "/sign-in" })
    if (who.restriction === "2fa_setup") throw redirect({ to: "/2fa-setup" })
    if (!who.restriction) throw redirect({ to: "/issues" })
  },
  component: ChangePasswordPage,
})

const twoFactorSetup = createRoute({
  getParentRoute: () => root,
  path: "/2fa-setup",
  beforeLoad: async ({ context }) => {
    const who = await session(context.queryClient)
    if (!who) throw redirect({ to: "/sign-in" })
    if (who.restriction === "password_change")
      throw redirect({ to: "/change-password" })
    if (!who.restriction) throw redirect({ to: "/issues" })
  },
  component: TwoFactorSetupPage,
})

const mockups = createRoute({
  getParentRoute: () => root,
  path: "/mockups",
  component: MockupApp,
})

// Everything below needs a full (unrestricted) session.
const app = createRoute({
  getParentRoute: () => root,
  id: "app",
  beforeLoad: async ({ context, location }) => {
    const who = await session(context.queryClient)
    if (!who) {
      throw redirect({ to: "/sign-in", search: { redirect: location.href } })
    }
    if (who.restriction === "password_change")
      throw redirect({ to: "/change-password" })
    if (who.restriction === "2fa_setup") throw redirect({ to: "/2fa-setup" })
  },
  component: AppShell,
})

const index = createRoute({
  getParentRoute: () => app,
  path: "/",
  beforeLoad: () => {
    throw redirect({ to: "/issues" })
  },
})

const issues = createRoute({
  getParentRoute: () => app,
  path: "/issues",
  validateSearch: (s: Record<string, unknown>): IssuesSearch => ({
    q: typeof s.q === "string" && s.q ? s.q : undefined,
    project: typeof s.project === "string" && s.project ? s.project : undefined,
    sort: sorts.find((x) => x === s.sort),
    tab: tabs.find((x) => x === s.tab),
  }),
  component: function Issues() {
    return <IssuesPage search={issues.useSearch()} />
  },
})

const issueDetail = createRoute({
  getParentRoute: () => app,
  path: "/issues/$issueId",
  validateSearch: (s: Record<string, unknown>): { event?: string } => ({
    event: typeof s.event === "string" && s.event ? s.event : undefined,
  }),
  component: function IssueDetail() {
    const { issueId } = issueDetail.useParams()
    const { event } = issueDetail.useSearch()
    return <IssueDetailPage key={issueId} issueId={issueId} eventId={event} />
  },
})

const page = <P extends string>(path: P, component: () => React.ReactElement) =>
  createRoute({ getParentRoute: () => app, path, component })

const releaseDetail = createRoute({
  getParentRoute: () => app,
  path: "/releases/$project/$version",
  component: function ReleaseDetail() {
    const { project, version } = releaseDetail.useParams()
    return (
      <ReleaseDetailPage
        key={`${project}/${version}`}
        project={project}
        version={version}
      />
    )
  },
})

const monitorDetail = createRoute({
  getParentRoute: () => app,
  path: "/monitors/$project/$monitor",
  component: function MonitorDetail() {
    const { project, monitor } = monitorDetail.useParams()
    return (
      <MonitorDetailPage
        key={`${project}/${monitor}`}
        project={project}
        monitor={monitor}
      />
    )
  },
})

const projectDetail = createRoute({
  getParentRoute: () => app,
  path: "/projects/$project",
  component: function ProjectDetail() {
    const { project } = projectDetail.useParams()
    return <ProjectDetailPage key={project} slug={project} />
  },
})

const screenRoutes = [
  page("/releases", ReleasesPage),
  page("/monitors", MonitorsPage),
  page("/alerts", AlertsPage),
  page("/channels", ChannelsPage),
  page("/projects", ProjectsPage),
  page("/org", OrgPage),
  page("/members", MembersPage),
  page("/data-mode", DataModePage),
  page("/tokens", TokensPage),
  page("/agents", AgentsPage),
  page("/activity", ActivityPage),
  page("/settings", SettingsPage),
  page("/account", AccountPage),
  releaseDetail,
  monitorDetail,
  projectDetail,
]

const routeTree = root.addChildren([
  signIn,
  changePassword,
  twoFactorSetup,
  mockups,
  app.addChildren([index, issues, issueDetail, ...screenRoutes]),
])

export const makeRouter = (queryClient: QueryClient) =>
  createRouter({
    routeTree,
    basepath: basePath || "/",
    context: { queryClient },
    defaultPreload: "intent",
    defaultNotFoundComponent: () =>
      React.createElement(StubPage, { title: "Not found", mockup: "issues" }),
  })

declare module "@tanstack/react-router" {
  interface Register {
    router: ReturnType<typeof makeRouter>
  }
}
